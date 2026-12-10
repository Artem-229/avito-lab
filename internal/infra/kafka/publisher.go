package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

const completedType = "trip.completed"

type Publisher struct {
	client   *kgo.Client
	topic    string
	timeout  time.Duration
	logger   *slog.Logger
	tracer   trace.Tracer
	duration metric.Float64Histogram
	events   metric.Int64Counter
}

func NewPublisher(brokers []string, eventsTopic, commandsTopic, group string, timeout time.Duration, logger *slog.Logger, tracer trace.Tracer, meter metric.Meter) (*Publisher, error) {
	duration, err := meter.Float64Histogram("messaging.publish.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	events, err := meter.Int64Counter("tripgo.events.published")
	if err != nil {
		return nil, err
	}

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.DialTimeout(timeout),
		kgo.RequestTimeoutOverhead(timeout), kgo.ProduceRequestTimeout(timeout), kgo.RecordDeliveryTimeout(timeout), kgo.ProducerLinger(0))
	if err != nil {
		return nil, fmt.Errorf("create Kafka publisher: %w", err)
	}

	admin := kadm.NewClient(client)
	if _, err := meter.Int64ObservableGauge("tripgo.consumer.lag", metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		groups, err := admin.Lag(ctx, group)
		if err != nil {
			return err
		}

		lag, exists := groups[group]
		if !exists {
			return nil
		}
		if err := lag.Error(); err != nil {
			return err
		}

		if topic, exists := lag.Lag[commandsTopic]; exists {
			var total int64
			for _, member := range topic {
				if member.Err != nil {
					return member.Err
				}
				total += max(0, member.Lag)
			}
			o.Observe(total)
		}
		return nil
	})); err != nil {
		client.Close()
		return nil, err
	}
	return &Publisher{client: client, topic: eventsTopic, timeout: timeout, logger: logger, tracer: tracer, duration: duration, events: events}, nil
}

type tripCompletedEvent struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

func completedRecord(topic string, trip *domain.Trip, now time.Time) (*kgo.Record, error) {
	if trip.FinishedAt == nil {
		return nil, fmt.Errorf("completed trip %s has no finish time", trip.ID)
	}

	e := tripCompletedEvent{
		EventID: uuid.New(), EventType: completedType, TripID: trip.ID, UserID: trip.UserID, DriverID: trip.DriverID, Price: trip.Price,
		StartedAt: trip.StartedAt.UTC(), FinishedAt: trip.FinishedAt.UTC(), OccurredAt: now.UTC(),
	}
	body, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("encode trip completed event: %w", err)
	}
	return &kgo.Record{Topic: topic, Key: []byte(trip.ID.String()), Value: body, Headers: []kgo.RecordHeader{
		{Key: "event_type", Value: []byte(e.EventType)},
		{Key: "event_id", Value: []byte(e.EventID.String())},
		{Key: "content-type", Value: []byte("application/json")},
	}}, nil
}

func (p *Publisher) PublishTripCompleted(ctx context.Context, trip *domain.Trip) {
	rec, err := completedRecord(p.topic, trip, time.Now())
	if err == nil {
		err = p.Write(context.WithoutCancel(ctx), rec)
	}

	result := "ok"
	if err != nil {
		result = "error"
		p.logger.ErrorContext(ctx, "publish trip completed event", "trip_id", trip.ID, "err", err)
	}
	p.events.Add(ctx, 1, metric.WithAttributes(attribute.String("event_type", completedType), attribute.String("result", result)))
}

func (p *Publisher) Write(ctx context.Context, rec *kgo.Record) error {
	dest := attribute.String("messaging.destination.name", rec.Topic)
	ctx, span := p.tracer.Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(dest))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	// Keep the command's original trace headers in the DLQ and append the current publish context.
	carrier := propagation.MapCarrier{}
	(propagation.TraceContext{}).Inject(ctx, carrier)
	for key, value := range carrier {
		rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
	}

	started := time.Now()
	err := p.client.ProduceSync(ctx, rec).FirstErr()
	p.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(dest))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish failed")
	}
	return err
}

func (p *Publisher) Close() { p.client.Close() }
