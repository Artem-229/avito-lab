package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
)

type Server struct {
	grpc   *grpc.Server
	logger *slog.Logger
	health *health.Server
	addr   string
}

type streamContext struct {
	grpc.ServerStream
	ctx context.Context
}

func (s streamContext) Context() context.Context { return s.ctx }

func New(addr string, queryTimeout time.Duration, handler tripv1.TripServiceServer, logger *slog.Logger, tracer trace.Tracer, meter metric.Meter) (*Server, error) {
	duration, err := meter.Float64Histogram("rpc.server.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create gRPC duration histogram: %w", err)
	}

	intercept := func(ctx context.Context, method string, invoke func(context.Context) error) (err error) {
		incoming, _ := metadata.FromIncomingContext(ctx)
		carrier := propagation.MapCarrier{}
		for _, key := range (propagation.TraceContext{}).Fields() {
			if values := incoming.Get(key); len(values) > 0 {
				carrier.Set(key, values[0])
			}
		}

		ctx = (propagation.TraceContext{}).Extract(ctx, carrier)
		ctx, span := tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer))

		started := time.Now()
		defer func() {
			if p := recover(); p != nil {
				logger.ErrorContext(ctx, "gRPC request panic", "method", method, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}

			code := status.Code(err)
			name := method[strings.LastIndexByte(method, '/')+1:]
			attrs := []attribute.KeyValue{attribute.String("rpc.method", name), attribute.Int("rpc.grpc.status_code", int(code))}
			duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attrs...))
			span.SetAttributes(attrs...)
			if code == codes.Internal {
				span.SetStatus(otelcodes.Error, code.String())
			}

			span.End()
			logger.Log(ctx, gRPCLogLevel(code), "gRPC request handled", "method", method, "status", code.String())
		}()
		return invoke(ctx)
	}

	srv := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (result any, err error) {
			err = intercept(ctx, info.FullMethod, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, queryTimeout)
				defer cancel()
				result, err = handler(ctx, req)
				return err
			})
			return result, err
		}),
		grpc.StreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			return intercept(stream.Context(), info.FullMethod, func(ctx context.Context) error {
				return handler(srv, streamContext{ServerStream: stream, ctx: ctx})
			})
		}),
	)

	tripv1.RegisterTripServiceServer(srv, handler)
	h := health.NewServer()
	h.SetServingStatus(tripv1.TripService_ServiceDesc.ServiceName, healthv1.HealthCheckResponse_SERVING)
	healthv1.RegisterHealthServer(srv, h)
	reflection.Register(srv)

	return &Server{grpc: srv, logger: logger, health: h, addr: addr}, nil
}

func gRPCLogLevel(code codes.Code) slog.Level {
	if code == codes.Internal {
		return slog.LevelError
	}
	return slog.LevelInfo
}

func (s *Server) Run(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen gRPC: %w", err)
	}
	defer func() { _ = listener.Close() }()

	s.logger.InfoContext(ctx, "gRPC server listening", "addr", s.addr)
	if err := s.grpc.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve gRPC: %w", err)
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.health.Shutdown()
	done := make(chan struct{})
	go func() { s.grpc.GracefulStop(); close(done) }()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.logger.ErrorContext(ctx, "gRPC shutdown timeout", "err", ctx.Err())
		s.grpc.Stop()
		return ctx.Err()
	}
}
