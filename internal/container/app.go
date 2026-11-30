package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/Artem-229/avito-lab/internal/config"
	"github.com/Artem-229/avito-lab/internal/gateway/push"
	"github.com/Artem-229/avito-lab/internal/http/rest"
	"github.com/Artem-229/avito-lab/internal/infra/telemetry"
	positionworker "github.com/Artem-229/avito-lab/internal/worker/positions"
)

type App struct {
	logger           *slog.Logger
	repos            *Repositories
	server           *rest.Server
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
	pushClient, err := push.New(cfg.Push.HTTPURL, cfg.Push.RequestTimeout, providers.Tracer.Tracer("trip-service/push"))
	if err != nil {
		repos.Close()
		return nil, err
	}
	positionPool, err := positionworker.New(positionworker.Config{
		StaleAfter:    cfg.Positions.StaleAfter,
		ScanTimeout:   cfg.Postgres.QueryTimeout,
		PushTimeout:   cfg.Push.RequestTimeout,
		Workers:       cfg.Positions.Workers,
		QueueSize:     cfg.Positions.QueueSize,
		ScanBatchSize: cfg.Positions.ScanBatchSize,
	}, repos.Trips, pushClient, logger, providers.Tracer.Tracer("trip-service/positions"), meter)
	if err != nil {
		pushClient.Close()
		repos.Close()
		return nil, err
	}
	usecases := NewUsecases(repos, cfg, logger, created, completed, saved, positionPool)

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
		pushClient.Close()
		return nil, fmt.Errorf("create http server: %w", err)
	}

	ready = true
	return &App{
		logger:           logger,
		telemetry:        providers,
		shutdownTimeout:  cfg.HTTP.ShutdownTimeout,
		repos:            repos,
		server:           server,
		positionPool:     positionPool,
		positionInterval: cfg.Positions.CheckInterval,
		push:             pushClient,
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	a.logger.InfoContext(ctx, "container started")
	ticks := time.NewTicker(a.positionInterval)
	stopPool := a.positionPool.Start(context.WithoutCancel(ctx), ticks.C)
	serverErrors := make(chan error, 1)
	go func() { serverErrors <- a.server.Run(ctx) }()
	var runErr error
	select {
	case runErr = <-serverErrors:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout)
	defer cancel()
	serverErr := a.server.Shutdown(shutdownCtx)
	ticks.Stop()
	poolErr := stopPool(shutdownCtx)
	a.push.Close()
	telemetryErr := a.telemetry.Shutdown(shutdownCtx)
	closed := make(chan struct{})
	go func() { a.repos.Close(); close(closed) }()
	select {
	case <-closed:
	case <-shutdownCtx.Done():
		a.logger.ErrorContext(shutdownCtx, "shutdown timeout exceeded", "err", shutdownCtx.Err())
		return errors.Join(runErr, serverErr, poolErr, telemetryErr, shutdownCtx.Err())
	}
	a.logger.InfoContext(shutdownCtx, "container stopped")
	return errors.Join(runErr, serverErr, poolErr, telemetryErr)
}
