package positions

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

//go:generate go tool mockgen -source=pool.go -destination=mocks_test.go -package=positions

type repository interface {
	ListStaleTrips(context.Context, time.Duration, int, *domain.PositionCursor) ([]domain.PositionRequest, error)
}

type requester interface {
	RequestPosition(context.Context, uuid.UUID, uuid.UUID) error
}

type Config struct {
	StaleAfter    time.Duration
	ScanTimeout   time.Duration
	PushTimeout   time.Duration
	Workers       int
	QueueSize     int
	ScanBatchSize int
}

type task struct {
	request domain.PositionRequest
	scan    trace.SpanContext
}

type Pool struct {
	cfg     Config
	repo    repository
	push    requester
	logger  *slog.Logger
	tracer  trace.Tracer
	metrics poolMetrics

	queue           []*task
	queueReady      *sync.Cond
	queueClosed     bool
	active          atomic.Int64
	mu              sync.Mutex
	pending         map[uuid.UUID]*task
	saves           map[uuid.UUID]int
	savedDuringScan map[uuid.UUID]struct{}
}

func New(cfg Config, repo repository, push requester, logger *slog.Logger, tracer trace.Tracer, meter metric.Meter) (*Pool, error) {
	p := &Pool{
		cfg:     cfg,
		repo:    repo,
		push:    push,
		logger:  logger,
		tracer:  tracer,
		queue:   make([]*task, 0, cfg.QueueSize),
		pending: make(map[uuid.UUID]*task),
		saves:   make(map[uuid.UUID]int),
	}
	p.queueReady = sync.NewCond(&p.mu)
	if err := p.registerMetrics(meter); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Pool) Start(ctx context.Context, ticks <-chan time.Time) func(context.Context) error {
	scanCtx, stopScan := context.WithCancel(ctx)
	workCtx, stopWork := context.WithCancel(context.WithoutCancel(ctx))

	var workers sync.WaitGroup
	for range p.cfg.Workers {
		workers.Go(func() {
			for job := p.take(workCtx); job != nil; job = p.take(workCtx) {
				p.process(workCtx, job)
			}
		})
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopWork()
		p.pollStaleTrips(scanCtx, ticks)
		p.closeQueue()
		workers.Wait()
	}()

	return func(ctx context.Context) error {
		stopScan()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			stopWork()
			p.mu.Lock()
			p.queueReady.Broadcast()
			p.mu.Unlock()
			return ctx.Err()
		}
	}
}

func (p *Pool) BeginSave(ctx context.Context, id uuid.UUID) func(committed bool) {
	p.mu.Lock()
	p.saves[id]++
	p.mu.Unlock()

	return func(committed bool) {
		p.mu.Lock()
		removed := false
		if committed {
			if job := p.pending[id]; job != nil {
				removed = p.removeQueued(job)
			}
			if p.savedDuringScan != nil {
				p.savedDuringScan[id] = struct{}{}
			}
		}
		p.saves[id]--
		if p.saves[id] == 0 {
			delete(p.saves, id)
			p.queueReady.Broadcast()
		}
		p.mu.Unlock()

		if removed {
			p.metrics.requests.Add(ctx, 1, resultAttribute(resultCancelled))
		}
	}
}

func (p *Pool) pollStaleTrips(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			p.scan(ctx)
		}
	}
}

func (p *Pool) scan(ctx context.Context) {
	ctx, span := p.tracer.Start(ctx, "positions.scan")
	defer span.End()

	p.mu.Lock()
	p.savedDuringScan = make(map[uuid.UUID]struct{})
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.savedDuringScan = nil
		p.mu.Unlock()
	}()

	var rowsRead int64
	defer func() { p.metrics.rowsRead.Record(ctx, rowsRead) }()
	var after *domain.PositionCursor
	for ctx.Err() == nil {
		queryCtx, cancel := context.WithTimeout(ctx, p.cfg.ScanTimeout)
		trips, err := p.repo.ListStaleTrips(queryCtx, p.cfg.StaleAfter, p.cfg.ScanBatchSize, after)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "scan stale trips")
				p.logger.ErrorContext(ctx, "scan stale trips", "err", err)
			}
			return
		}

		rowsRead += int64(len(trips))
		for _, trip := range trips {
			if ctx.Err() != nil {
				return
			}
			result, dropped := p.enqueue(trip, span.SpanContext())
			if result != resultSkipped {
				p.metrics.checks.Add(ctx, 1, resultAttribute(result))
			}
			if dropped != nil {
				if result == resultQueued {
					p.metrics.checks.Add(ctx, 1, resultAttribute(resultDropped))
				}
				p.logger.WarnContext(ctx, "position request queue full", "trip_id", dropped.request.TripID)
				return
			}
		}

		if len(trips) < p.cfg.ScanBatchSize {
			return
		}
		last := trips[len(trips)-1]
		after = &domain.PositionCursor{
			FreshnessAt: last.FreshnessAt,
			TripID:      last.TripID,
		}
	}
}

func (p *Pool) process(ctx context.Context, job *task) {
	id := job.request.TripID

	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()

	ctx, span := p.tracer.Start(ctx, "positions.process",
		trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: job.scan}))
	defer span.End()

	p.active.Add(1)
	defer p.active.Add(-1)
	started := time.Now()
	pushCtx, cancel := context.WithTimeout(ctx, p.cfg.PushTimeout)
	defer cancel()

	var err error
	defer func() {
		elapsed := time.Since(started)
		result := resultSuccess
		if value := recover(); value != nil {
			err = fmt.Errorf("request position panic: %v", value)
			p.logger.ErrorContext(ctx, "request position panic", "trip_id", id, "err", err, "stack", string(debug.Stack()))
		} else if err != nil {
			p.logger.WarnContext(ctx, "request position", "trip_id", id, "err", err)
		}
		if err != nil {
			result = resultError
			span.RecordError(err)
			span.SetStatus(codes.Error, "request position")
		}
		p.metrics.requests.Add(ctx, 1, resultAttribute(result))
		p.metrics.duration.Record(ctx, elapsed.Seconds(), resultAttribute(result))
	}()

	err = p.push.RequestPosition(pushCtx, job.request.DriverID, id)
}
