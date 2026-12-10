package tripcommands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

const invalidJSON = "invalid_json"

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=tripcommands
type creator interface {
	CreateFromCommand(context.Context, uuid.UUID, *domain.Trip) (bool, error)
}

type writer interface {
	Write(context.Context, *kgo.Record) error
}

type Handler struct {
	creator  creator
	writer   writer
	dlq      string
	timeout  time.Duration
	logger   *slog.Logger
	tracer   trace.Tracer
	consumed metric.Int64Counter
}

func New(c creator, w writer, dlq string, timeout time.Duration, logger *slog.Logger, tracer trace.Tracer, meter metric.Meter) (*Handler, error) {
	consumed, err := meter.Int64Counter("tripgo.commands.consumed")
	if err != nil {
		return nil, err
	}
	return &Handler{creator: c, writer: w, dlq: dlq, timeout: timeout, logger: logger, tracer: tracer, consumed: consumed}, nil
}

type coordinates struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type command struct {
	ID       uuid.UUID   `json:"command_id"`
	UserID   uuid.UUID   `json:"user_id"`
	DriverID uuid.UUID   `json:"driver_id"`
	Start    coordinates `json:"start_point"`
	End      coordinates `json:"end_point"`
	Price    *int64      `json:"price"`
	IssuedAt time.Time   `json:"issued_at"`
}

func (c command) trip() (*domain.Trip, error) {
	if c.ID == uuid.Nil || c.IssuedAt.IsZero() || c.Price == nil ||
		c.Start.Latitude == nil || c.Start.Longitude == nil || c.End.Latitude == nil || c.End.Longitude == nil {
		return nil, errors.New("command_id, issued_at, price and both coordinates are required")
	}
	return &domain.Trip{
		UserID: c.UserID, DriverID: c.DriverID, Price: *c.Price,
		Start: domain.Point{Latitude: *c.Start.Latitude, Longitude: *c.Start.Longitude},
		End:   domain.Point{Latitude: *c.End.Latitude, Longitude: *c.End.Longitude},
	}, nil
}

func (h *Handler) Handle(ctx context.Context, rec *kgo.Record) error {
	carrier := propagation.MapCarrier{}
	for _, header := range rec.Headers {
		carrier.Set(header.Key, string(header.Value))
	}
	ctx = (propagation.TraceContext{}).Extract(ctx, carrier)
	ctx, span := h.tracer.Start(ctx, "consume", trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.destination.name", rec.Topic)))
	defer span.End()

	result, reason, err := h.process(ctx, rec.Value)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "command failed")

		dead := deadLetter(rec, h.dlq, reason, err, time.Now())
		if writeErr := h.writer.Write(ctx, dead); writeErr != nil {
			return fmt.Errorf("publish command to DLQ: %w", writeErr)
		}

		h.logger.ErrorContext(ctx, "command sent to DLQ", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "reason", reason, "err", err)
		result = "dlq"
	}

	h.consumed.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	return nil
}

func (h *Handler) process(ctx context.Context, body []byte) (string, string, error) {
	var c command
	if err := json.Unmarshal(body, &c); err != nil {
		return "", invalidJSON, fmt.Errorf("decode trip command: %w", err)
	}

	trip, err := c.trip()
	if err != nil {
		return "", "invalid_command", err
	}

	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	created, err := h.creator.CreateFromCommand(ctx, c.ID, trip)

	var invalid *domain.ValidationError
	switch {
	case errors.As(err, &invalid):
		return "", "invalid_command", err
	case errors.Is(err, domain.ErrDriverBusy):
		return "", "driver_busy", err
	case err != nil:
		return "", "processing_error", err
	case !created:
		return "duplicate", "", nil
	default:
		return "ok", "", nil
	}
}

func deadLetter(rec *kgo.Record, topic, reason string, err error, now time.Time) *kgo.Record {
	headers := append([]kgo.RecordHeader(nil), rec.Headers...)
	headers = append(headers,
		kgo.RecordHeader{Key: "dlq.reason", Value: []byte(reason)},
		kgo.RecordHeader{Key: "dlq.error", Value: []byte(err.Error())},
		kgo.RecordHeader{Key: "dlq.original_topic", Value: []byte(rec.Topic)},
		kgo.RecordHeader{Key: "dlq.original_partition", Value: []byte(strconv.FormatInt(int64(rec.Partition), 10))},
		kgo.RecordHeader{Key: "dlq.original_offset", Value: []byte(strconv.FormatInt(rec.Offset, 10))},
		kgo.RecordHeader{Key: "dlq.occurred_at", Value: []byte(now.UTC().Format(time.RFC3339Nano))},
	)
	return &kgo.Record{Topic: topic, Key: rec.Key, Value: rec.Value, Headers: headers}
}
