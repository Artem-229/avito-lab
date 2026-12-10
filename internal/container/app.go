package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/Artem-229/avito-lab/internal/config"
	"github.com/Artem-229/avito-lab/internal/consumer/tripcommands"
	"github.com/Artem-229/avito-lab/internal/gateway/push"
	grpcserver "github.com/Artem-229/avito-lab/internal/grpc"
	grpctrip "github.com/Artem-229/avito-lab/internal/grpc/trip"
	"github.com/Artem-229/avito-lab/internal/http/rest"
	"github.com/Artem-229/avito-lab/internal/infra/kafka"
	"github.com/Artem-229/avito-lab/internal/infra/telemetry"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/positionfeed"
	positionworker "github.com/Artem-229/avito-lab/internal/worker/positions"
)

type App struct {
	logger           *slog.Logger
	repos            *Repositories
	server           *rest.Server
	grpc             *grpcserver.Server
	consumer         kafka.Consumer
	publisher        *kafka.Publisher
	feed             *positionfeed.Feed
	telemetry        *telemetry.Providers
	shutdownTimeout  time.Duration
	positionPool     *positionworker.Pool
	positionInterval time.Duration
	push             *push.Client
}

func New(ctx context.Context, cfg *config.Configuration) (*App, error) {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(cfg.Log.Level)); err != nil {
		return nil, fmt.Errorf("parse log level %q: %w", cfg.Log.Level, err)
	}

	logger := telemetry.NewLogger(lvl)
	providers, err := telemetry.New(ctx)
	if err != nil {
		return nil, err
	}

	ready := false
	defer func() {
		if !ready {
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.HTTP.ShutdownTimeout)
			defer cancel()
			if err := providers.Shutdown(shutdownCtx); err != nil {
				logger.Error("shutdown telemetry", "err", err)
			}
		}
	}()

	repos, err := NewRepo(ctx, cfg, providers)
	if err != nil {
		return nil, fmt.Errorf("create repositories: %w", err)
	}

	meter := providers.Meter.Meter("trip-service/business")
	created, err := meter.Int64Counter("tripgo.trips.created")
	if err != nil {
		repos.Close()
		return nil, err
	}

	completed, err := meter.Int64Counter("tripgo.trips.completed")
	if err != nil {
		repos.Close()
		return nil, err
	}

	active, err := meter.Int64ObservableGauge("tripgo.trips.active")
	if err != nil {
		repos.Close()
		return nil, err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		queryCtx, cancel := context.WithTimeout(ctx, cfg.Postgres.QueryTimeout)
		defer cancel()
		count, err := repos.Trips.CountActive(queryCtx)
		if err != nil {
			return err
		}
		observer.ObserveInt64(active, count)
		return nil
	}, active)
	if err != nil {
		repos.Close()
		return nil, err
	}

	saved, err := meter.Int64Counter("tripgo.positions.saved")
	if err != nil {
		repos.Close()
		return nil, err
	}

	pushClient, err := push.New(cfg.Push.GRPCAddr, cfg.Push.RequestTimeout, providers.Tracer.Tracer("trip-service/push"), providers.Meter.Meter("trip-service/push"))
	if err != nil {
		repos.Close()
		return nil, err
	}
	defer func() {
		if !ready {
			_ = pushClient.Close()
		}
	}()

	positionPool, err := positionworker.New(positionworker.Config{
		StaleAfter:    cfg.Positions.StaleAfter,
		ScanTimeout:   cfg.Postgres.QueryTimeout,
		PushTimeout:   cfg.Push.RequestTimeout,
		Workers:       cfg.Positions.Workers,
		QueueSize:     cfg.Positions.QueueSize,
		ScanBatchSize: cfg.Positions.ScanBatchSize,
	}, repos.Trips, pushClient, logger, providers.Tracer.Tracer("trip-service/positions"), meter)
	if err != nil {
		repos.Close()
		return nil, err
	}

	kafkaTracer := providers.Tracer.Tracer("trip-service/kafka")
	kafkaMeter := providers.Meter.Meter("trip-service/kafka")
	publisher, err := kafka.NewPublisher(cfg.Kafka.Brokers, cfg.Kafka.EventsTopic, cfg.Kafka.CommandsTopic, cfg.Kafka.Group, cfg.Kafka.RequestTimeout, logger, kafkaTracer, kafkaMeter)
	if err != nil {
		repos.Close()
		return nil, err
	}
	defer func() {
		if !ready {
			publisher.Close()
		}
	}()

	feed := positionfeed.New(cfg.PositionStreamBuffer)
	usecases := NewUsecases(repos, cfg, logger, created, completed, saved, positionPool, feed, publisher)
	commands, err := tripcommands.New(usecases.CreateTrip, publisher, cfg.Kafka.DLQTopic, cfg.Postgres.QueryTimeout, logger, kafkaTracer, kafkaMeter)
	if err != nil {
		repos.Close()
		return nil, err
	}
	consumer := kafka.Consumer{
		Brokers: cfg.Kafka.Brokers, Topic: cfg.Kafka.CommandsTopic, Group: cfg.Kafka.Group,
		Workers: cfg.Kafka.Workers, Timeout: cfg.Kafka.RequestTimeout, Logger: logger, Handle: commands.Handle,
	}

	grpcHandler := grpctrip.New(usecases.CreateTrip, usecases.GetTrip, usecases.FinishTrip, usecases.Positions, feed, cfg.Postgres.QueryTimeout)
	grpcServer, err := grpcserver.New(cfg.GRPCAddr, cfg.Postgres.QueryTimeout, grpcHandler, logger, providers.Tracer.Tracer("trip-service/grpc"), providers.Meter.Meter("trip-service/grpc"))
	if err != nil {
		repos.Close()
		return nil, err
	}

	server, err := rest.NewServer(
		rest.Config{
			Addr:              cfg.HTTP.Addr,
			ReadTimeout:       cfg.HTTP.ReadTimeout,
			ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
			WriteTimeout:      cfg.HTTP.WriteTimeout,
			IdleTimeout:       cfg.HTTP.IdleTimeout,
			QueryTimeout:      cfg.Postgres.QueryTimeout,
		},
		newHandlers(repos, cfg.Postgres.QueryTimeout, usecases),
		logger, providers.Tracer, providers.Meter,
	)
	if err != nil {
		repos.Close()
		return nil, fmt.Errorf("create http server: %w", err)
	}

	ready = true
	return &App{
		logger:           logger,
		telemetry:        providers,
		shutdownTimeout:  cfg.HTTP.ShutdownTimeout,
		repos:            repos,
		server:           server,
		grpc:             grpcServer,
		consumer:         consumer,
		publisher:        publisher,
		feed:             feed,
		positionPool:     positionPool,
		positionInterval: cfg.Positions.CheckInterval,
		push:             pushClient,
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	a.logger.InfoContext(ctx, "container started")

	ticks := time.NewTicker(a.positionInterval)
	stopPool := a.positionPool.Start(context.WithoutCancel(ctx), ticks.C)

	serverErrors := make(chan error, 3)
	consumeCtx, stopConsumer := context.WithCancel(context.WithoutCancel(ctx))
	defer stopConsumer()
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()

	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		serverErrors <- a.consumer.Run(consumeCtx, workCtx)
	}()

	go func() { serverErrors <- a.server.Run(ctx) }()
	go func() { serverErrors <- a.grpc.Run(ctx) }()

	var runErr error
	select {
	case runErr = <-serverErrors:
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout)
	defer cancel()

	a.feed.Close()
	var httpErr, grpcErr error
	var servers sync.WaitGroup
	servers.Go(func() { httpErr = a.server.Shutdown(shutdownCtx) })
	servers.Go(func() { grpcErr = a.grpc.Shutdown(shutdownCtx) })
	servers.Wait()

	stopConsumer()
	ticks.Stop()
	poolErr := stopPool(shutdownCtx)
	pushErr := a.push.Close()

	var consumerErr error
	select {
	case <-consumerDone:
	case <-shutdownCtx.Done():
		consumerErr = shutdownCtx.Err()
		cancelWork()
	}

	a.publisher.Close()
	telemetryErr := a.telemetry.Shutdown(shutdownCtx)

	closed := make(chan struct{})
	go func() { a.repos.Close(); close(closed) }()
	select {
	case <-closed:
	case <-shutdownCtx.Done():
		a.logger.ErrorContext(shutdownCtx, "shutdown timeout exceeded", "err", shutdownCtx.Err())
		return errors.Join(runErr, httpErr, grpcErr, poolErr, pushErr, consumerErr, telemetryErr, shutdownCtx.Err())
	}

	a.logger.InfoContext(shutdownCtx, "container stopped")
	return errors.Join(runErr, httpErr, grpcErr, poolErr, pushErr, consumerErr, telemetryErr)
}
