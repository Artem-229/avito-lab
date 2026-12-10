package push

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pushv1 "github.com/Artem-229/avito-lab/internal/generated/push/v1"
)

type pushStub struct {
	pushv1.UnimplementedPushServiceServer
	send func(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error)
}

type receivedPush struct {
	req         *pushv1.SendPushRequest
	peer        string
	trace       trace.SpanContext
	deadline    bool
	extraHeader string
}

func (s pushStub) SendPush(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
	return s.send(ctx, req)
}

func TestRequestPosition(t *testing.T) {
	for _, tt := range []struct {
		name         string
		serverStatus codes.Code
		waitDeadline bool
		wantStatus   codes.Code
		calls        uint64
	}{
		{
			name:  "Accepted",
			calls: 2,
		},
		{
			name:         "Unavailable",
			serverStatus: codes.Unavailable,
			wantStatus:   codes.Unavailable,
			calls:        1,
		},
		{
			name:         "Deadline Exceeded",
			wantStatus:   codes.DeadlineExceeded,
			waitDeadline: true,
			calls:        1,
		},
		{
			name:         "Resource Exhausted",
			serverStatus: codes.ResourceExhausted,
			wantStatus:   codes.ResourceExhausted,
			calls:        1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			reader := sdkmetric.NewManualReader()
			meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() {
				if err := meters.Shutdown(context.WithoutCancel(ctx)); err != nil {
					t.Error(err)
				}
			})
			traces := sdktrace.NewTracerProvider()
			t.Cleanup(func() {
				if err := traces.Shutdown(context.WithoutCancel(ctx)); err != nil {
					t.Error(err)
				}
			})
			tracer := traces.Tracer("test")
			traceState, err := trace.ParseTraceState("example=value")
			if err != nil {
				t.Fatal(err)
			}
			parent := trace.NewSpanContext(trace.SpanContextConfig{
				TraceID:    trace.TraceID{1},
				SpanID:     trace.SpanID{2},
				TraceFlags: trace.FlagsSampled,
				TraceState: traceState,
			})
			ctx = trace.ContextWithSpanContext(ctx, parent)

			received := make(chan receivedPush, tt.calls+1)
			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := grpc.NewServer()
			pushv1.RegisterPushServiceServer(server, pushStub{
				send: func(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
					md, _ := metadata.FromIncomingContext(ctx)
					carrier := propagation.MapCarrier{}
					for k, values := range md {
						if len(values) > 0 {
							carrier.Set(k, values[0])
						}
					}
					extracted := trace.SpanContextFromContext((propagation.TraceContext{}).Extract(context.Background(), carrier))
					address, _ := peer.FromContext(ctx)
					_, deadline := ctx.Deadline()
					select {
					case received <- receivedPush{
						req:         req,
						peer:        address.Addr.String(),
						trace:       extracted,
						deadline:    deadline,
						extraHeader: carrier.Get("x-test"),
					}:
					default:
						return nil, status.Error(codes.Internal, "unexpected extra RPC")
					}
					if tt.waitDeadline {
						<-ctx.Done()
						return nil, status.FromContextError(ctx.Err()).Err()
					}
					if tt.serverStatus != codes.OK {
						return nil, status.Error(tt.serverStatus, "push rejected")
					}
					return &pushv1.SendPushResponse{}, nil
				},
			})
			serverDone := make(chan error, 1)
			go func() { serverDone <- server.Serve(listener) }()
			t.Cleanup(func() {
				server.Stop()
				if err := <-serverDone; err != nil {
					t.Error(err)
				}
			})

			client, err := New(listener.Addr().String(), time.Second, tracer, meters.Meter("test"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			driver, trip := uuid.New(), uuid.New()
			var firstPeer string
			var firstID uuid.UUID
			for i := range tt.calls {
				err = client.RequestPosition(metadata.AppendToOutgoingContext(ctx, "x-test", "kept"), driver, trip)
				if got := status.Code(err); got != tt.wantStatus {
					t.Fatalf("RequestPosition status = %v, want %v", err, tt.wantStatus)
				}
				if err != nil && !strings.Contains(err.Error(), fmt.Sprintf("SendPush (%s)", tt.wantStatus)) {
					t.Fatalf("RequestPosition error lacks Push status: %v", err)
				}
				if len(received) != 1 {
					t.Fatalf("received %d RPCs for call %d, want one", len(received), i+1)
				}
				got := <-received
				id := checkPushRequest(t, got, driver, trip, parent)
				if i == 0 {
					firstPeer, firstID = got.peer, id
				} else if got.peer != firstPeer || id == firstID {
					t.Errorf("second RPC peer = %q, want %q; request IDs = %v and %v", got.peer, firstPeer, firstID, id)
				}
			}
			checkPushMetric(t, ctx, reader, tt.wantStatus, tt.calls)
		})
	}
}

func checkPushRequest(t *testing.T, got receivedPush, driver, trip uuid.UUID, parent trace.SpanContext) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(got.req.GetRequestId())
	if err != nil || id == uuid.Nil || got.req.GetRecipientId() != driver.String() ||
		got.req.GetKind() != pushv1.PushKind_PUSH_KIND_REQUEST_POSITION || got.req.GetData()["trip_id"] != trip.String() {
		t.Errorf("unexpected Push request: %v", got.req)
	}
	if !got.deadline || got.extraHeader != "kept" {
		t.Errorf("RPC deadline = %v, preserved header = %q", got.deadline, got.extraHeader)
	}
	if !got.trace.IsRemote() || got.trace.TraceID() != parent.TraceID() || got.trace.SpanID() == parent.SpanID() ||
		got.trace.TraceState().String() != parent.TraceState().String() || !got.trace.IsSampled() {
		t.Errorf("propagated span context = %v", got.trace)
	}
	return id
}

func checkPushMetric(t *testing.T, ctx context.Context, reader *sdkmetric.ManualReader, wantStatus codes.Code, wantCount uint64) {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			if measurement.Name != "rpc.client.duration" {
				continue
			}
			histogram, ok := measurement.Data.(metricdata.Histogram[float64])
			if !ok || measurement.Unit != "s" || len(histogram.DataPoints) != 1 {
				t.Fatalf("unexpected Push duration metric: %+v", measurement)
			}
			point := histogram.DataPoints[0]
			method, _ := point.Attributes.Value("rpc.method")
			code, _ := point.Attributes.Value("rpc.grpc.status_code")
			if method.AsString() != "SendPush" || code.AsInt64() != int64(wantStatus) || point.Count != wantCount {
				t.Errorf("Push metric = %+v, want %d observations with status %v", point, wantCount, wantStatus)
			}
			return
		}
	}
	t.Fatal("missing rpc.client.duration metric")
}
