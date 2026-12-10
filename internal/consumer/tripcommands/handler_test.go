package tripcommands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestHandleCommand(t *testing.T) {
	cmdID, user, driver := uuid.New(), uuid.New(), uuid.New()
	body := fmt.Sprintf(`{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"latitude":1,"longitude":2},"end_point":{"latitude":3,"longitude":4},"price":15,"issued_at":"2026-01-02T03:04:05Z","future_field":true}`, cmdID, user, driver)
	trip := &domain.Trip{
		UserID: user, DriverID: driver, Price: 15,
		Start: domain.Point{Latitude: 1, Longitude: 2}, End: domain.Point{Latitude: 3, Longitude: 4},
	}
	writeErr := errors.New("DLQ unavailable")
	for _, tt := range []struct {
		name      string
		body      string
		create    bool
		created   bool
		createErr error
		dlqReason string
		dlqErr    error
		wantErr   error
	}{
		{
			name:    "valid",
			body:    body,
			create:  true,
			created: true,
		},
		{
			name:   "duplicate",
			body:   body,
			create: true,
		},
		{
			name:      invalidJSON,
			body:      "{",
			dlqReason: invalidJSON,
		},
		{
			name:      "driver_busy",
			body:      body,
			create:    true,
			createErr: domain.ErrDriverBusy,
			dlqReason: "driver_busy",
		},
		{
			name:      "dlq_write_failure",
			body:      "{",
			dlqReason: invalidJSON,
			dlqErr:    writeErr,
			wantErr:   writeErr,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			c, w := NewMockcreator(ctrl), NewMockwriter(ctrl)
			rec := &kgo.Record{
				Topic: "trip.commands.v1", Partition: 3, Offset: 8, Key: []byte(driver.String()), Value: []byte(tt.body),
				Headers: []kgo.RecordHeader{{Key: "traceparent", Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")}},
			}
			spans := tracetest.NewSpanRecorder()
			tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			if tt.create {
				c.EXPECT().CreateFromCommand(gomock.Any(), cmdID, trip).Return(tt.created, tt.createErr)
			}
			if tt.dlqReason != "" {
				w.EXPECT().Write(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, got *kgo.Record) error {
					if got.Topic != "trip.commands.v1.dlq" || !reflect.DeepEqual(got.Key, rec.Key) || !reflect.DeepEqual(got.Value, rec.Value) {
						t.Errorf("DLQ record = %+v", got)
					}
					headers := map[string]string{}
					for _, h := range got.Headers {
						headers[h.Key] = string(h.Value)
					}
					if headers["dlq.reason"] != tt.dlqReason || headers["dlq.original_topic"] != rec.Topic ||
						headers["dlq.original_partition"] != "3" || headers["dlq.original_offset"] != "8" || headers["dlq.error"] == "" ||
						headers["traceparent"] != string(rec.Headers[0].Value) {
						t.Errorf("DLQ headers = %v", headers)
					}
					if _, err := time.Parse(time.RFC3339Nano, headers["dlq.occurred_at"]); err != nil {
						t.Error(err)
					}
					return tt.dlqErr
				})
			}
			h, err := New(c, w, "trip.commands.v1.dlq", time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)), tracer.Tracer("test"), noop.NewMeterProvider().Meter("test"))
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Handle(t.Context(), rec); !errors.Is(err, tt.wantErr) {
				t.Fatalf("Handle error = %v, want %v", err, tt.wantErr)
			}
			ended := spans.Ended()
			parent, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
			if len(ended) != 1 || ended[0].Name() != "consume" || ended[0].Parent().SpanID() != parent {
				t.Errorf("consume spans = %v", ended)
			}
		})
	}
}
