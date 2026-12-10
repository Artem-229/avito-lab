package push

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pushv1 "github.com/Artem-229/avito-lab/internal/generated/push/v1"
)

type Client struct {
	conn     *grpc.ClientConn
	push     pushv1.PushServiceClient
	timeout  time.Duration
	tracer   trace.Tracer
	duration metric.Float64Histogram
}

func New(addr string, timeout time.Duration, tracer trace.Tracer, meter metric.Meter) (*Client, error) {
	duration, err := meter.Float64Histogram("rpc.client.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create push RPC duration metric: %w", err)
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC client: %w", err)
	}
	return &Client{
		conn:     conn,
		push:     pushv1.NewPushServiceClient(conn),
		timeout:  timeout,
		tracer:   tracer,
		duration: duration,
	}, nil
}

func (c *Client) RequestPosition(ctx context.Context, driverID, tripID uuid.UUID) error {
	method := attribute.String("rpc.method", "SendPush")
	ctx, span := c.tracer.Start(ctx, "push.request_position", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("rpc.system", "grpc"), method))
	defer span.End()

	headers := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, headers)
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	for key, value := range headers {
		md.Set(key, value)
	}
	callCtx, cancel := context.WithTimeout(metadata.NewOutgoingContext(ctx, md), c.timeout)
	defer cancel()

	started := time.Now()
	_, err := c.push.SendPush(callCtx, &pushv1.SendPushRequest{
		RequestId:   uuid.NewString(),
		RecipientId: driverID.String(),
		Kind:        pushv1.PushKind_PUSH_KIND_REQUEST_POSITION,
		Data: map[string]string{
			"trip_id": tripID.String(),
		},
	})
	code := status.Code(err)
	statusAttr := attribute.Int("rpc.grpc.status_code", int(code))
	span.SetAttributes(statusAttr)
	c.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(method, statusAttr))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, code.String())
		return fmt.Errorf("push SendPush (%s): %w", code, err)
	}
	return nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
