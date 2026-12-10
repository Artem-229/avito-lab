package positions

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type fixture struct {
	pool   *Pool
	repo   *Mockrepository
	push   *Mockrequester
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
	ticks  chan time.Time
}

func newFixture(t *testing.T, workers, queueSize int) *fixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = meter.Shutdown(context.Background()) })
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = tracer.Shutdown(context.Background()) })
	f := &fixture{
		repo:   NewMockrepository(ctrl),
		push:   NewMockrequester(ctrl),
		reader: reader,
		spans:  spans,
		ticks:  make(chan time.Time),
	}
	var err error
	f.pool, err = New(Config{
		StaleAfter:    time.Minute,
		ScanTimeout:   5 * time.Second,
		PushTimeout:   5 * time.Second,
		Workers:       workers,
		QueueSize:     queueSize,
		ScanBatchSize: 100,
	}, f.repo, f.push,
		slog.New(slog.NewTextHandler(io.Discard, nil)), tracer.Tracer("test"), meter.Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) start(t *testing.T) func(context.Context) error {
	t.Helper()
	stop := f.pool.Start(t.Context(), f.ticks)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return stop
}

func (f *fixture) tick() {
	f.ticks <- time.Now()
	synctest.Wait()
}

func jobs(n int) []domain.PositionRequest {
	result := make([]domain.PositionRequest, n)
	for i := range result {
		result[i] = domain.PositionRequest{
			TripID:      uuid.New(),
			DriverID:    uuid.New(),
			FreshnessAt: time.Unix(int64(i), 0),
		}
	}
	return result
}

func (f *fixture) metric(t *testing.T, name string, result metricResult) int64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := f.reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, signal := range scope.Metrics {
			if signal.Name != name {
				continue
			}
			switch values := signal.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range values.DataPoints {
					if attr, ok := point.Attributes.Value("result"); ok && attr.AsString() == string(result) {
						return point.Value
					}
				}
			case metricdata.Histogram[int64]:
				return values.DataPoints[0].Sum
			case metricdata.Gauge[int64]:
				return values.DataPoints[0].Value
			}
		}
	}
	return 0
}

func TestPoolProcessesAndDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers = 2
		f := newFixture(t, workers, 2)
		all := jobs(4)
		release := make(chan struct{})
		for _, job := range all[:workers] {
			f.push.EXPECT().RequestPosition(gomock.Any(), job.DriverID, job.TripID).
				DoAndReturn(func(ctx context.Context, _, _ uuid.UUID) error {
					select {
					case <-release:
						return errors.New("push unavailable")
					case <-ctx.Done():
						return ctx.Err()
					}
				})
		}
		f.push.EXPECT().RequestPosition(gomock.Any(), all[3].DriverID, all[3].TripID).Return(nil)
		gomock.InOrder(
			f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(all[:workers], nil),
			f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(all, nil),
			f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(all, nil),
		)

		stop := f.start(t)
		for range 3 {
			f.tick()
		}
		if active := f.metric(t, "tripgo.position_requests.workers.active", ""); active != workers {
			t.Fatalf("active workers = %d, want %d", active, workers)
		}
		if duplicates := f.metric(t, "tripgo.stale_checks", resultDuplicate); duplicates != 6 {
			t.Errorf("duplicates = %d, want 6", duplicates)
		}
		f.pool.BeginSave(t.Context(), all[2].TripID)(true)
		if size := f.metric(t, "tripgo.position_requests.queue.size", ""); size != 1 {
			t.Fatalf("queue size after cancellation = %d, want 1", size)
		}

		close(release)
		if err := stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		for result, want := range map[metricResult]int64{resultSuccess: 1, resultError: workers, resultCancelled: 1} {
			if got := f.metric(t, "tripgo.position_requests", result); got != want {
				t.Errorf("%s = %d, want %d", result, got, want)
			}
		}
		assertSpanLink(t, f.spans.Ended())
	})
}

func TestPoolContinuesAfterRequestPositionPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, 1, 2)
		all := jobs(2)
		f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(all, nil)
		gomock.InOrder(
			f.push.EXPECT().RequestPosition(gomock.Any(), all[0].DriverID, all[0].TripID).
				DoAndReturn(func(context.Context, uuid.UUID, uuid.UUID) error {
					panic("push panic")
				}),
			f.push.EXPECT().RequestPosition(gomock.Any(), all[1].DriverID, all[1].TripID).Return(nil),
		)

		f.start(t)
		f.tick()

		for _, result := range []metricResult{resultError, resultSuccess} {
			if got := f.metric(t, "tripgo.position_requests", result); got != 1 {
				t.Errorf("position requests with result %q = %d, want 1", result, got)
			}
		}
	})
}

func assertSpanLink(t *testing.T, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	scans := make(map[string]bool)
	for _, span := range spans {
		if span.Name() == "positions.scan" {
			scans[span.SpanContext().SpanID().String()] = true
		}
	}
	found := false
	for _, span := range spans {
		if span.Name() != "positions.process" {
			continue
		}
		found = true
		links := span.Links()
		if span.Parent().IsValid() || len(links) != 1 || !scans[links[0].SpanContext.SpanID().String()] {
			t.Fatalf("worker span parent = %v, links = %v", span.Parent(), links)
		}
	}
	if !found {
		t.Fatal("no worker spans recorded")
	}
}

func TestWorkerWaitsForPositionSave(t *testing.T) {
	for _, tt := range []struct {
		name      string
		committed bool
		wantPush  bool
	}{
		{
			name:      "commit cancels push",
			committed: true,
		},
		{
			name:     "rollback releases task",
			wantPush: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, 1, 1)
				all := jobs(1)
				trip := all[0]
				f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(all, nil)
				f.start(t)
				finishSave := f.pool.BeginSave(t.Context(), trip.TripID)
				f.tick()

				if tt.wantPush {
					f.push.EXPECT().RequestPosition(gomock.Any(), trip.DriverID, trip.TripID).Return(nil)
				}
				finishSave(tt.committed)
				synctest.Wait()
			})
		})
	}
}

func TestShutdownDeadlineCancelsPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, 1, 1)
		trips := jobs(1)
		f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, nil).Return(trips, nil)
		var pushErr error
		f.push.EXPECT().RequestPosition(gomock.Any(), trips[0].DriverID, trips[0].TripID).
			DoAndReturn(func(ctx context.Context, _, _ uuid.UUID) error {
				<-ctx.Done()
				pushErr = ctx.Err()
				return pushErr
			})

		stop := f.start(t)
		f.tick()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := stop(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("stop = %v, want context.Canceled", err)
		}
		synctest.Wait()
		if !errors.Is(pushErr, context.Canceled) {
			t.Fatalf("push = %v, want context.Canceled", pushErr)
		}
	})
}

func TestScanPages(t *testing.T) {
	trips := jobs(250)
	for i := range trips[:4] {
		trips[i].FreshnessAt = trips[0].FreshnessAt
		trips[i].TripID = uuid.UUID{15: byte(i + 1)}
	}
	for _, tt := range []struct {
		name      string
		capacity  int
		queued    int64
		dropped   int64
		pages     [][]domain.PositionRequest
		pending   []domain.PositionRequest
		wantOrder []domain.PositionRequest
	}{
		{
			name:     "all pages fit",
			capacity: 250,
			queued:   250,
			pages: [][]domain.PositionRequest{
				trips[:100],
				trips[100:200],
				trips[200:],
			},
		},
		{
			name:     "stop on rejected task",
			capacity: 50,
			queued:   50,
			dropped:  1,
			pages: [][]domain.PositionRequest{
				trips[:100],
			},
		},
		{
			name:     "stop on eviction",
			capacity: 2,
			queued:   1,
			dropped:  1,
			pages: [][]domain.PositionRequest{
				trips[:100],
			},
			pending: trips[2:4],
			wantOrder: []domain.PositionRequest{
				trips[0],
				trips[2],
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, 1, tt.capacity)
			for _, trip := range tt.pending {
				f.pool.enqueue(trip, trace.SpanContext{})
			}
			var cursor *domain.PositionCursor
			var rowsRead int64
			calls := make([]any, 0, len(tt.pages))
			for _, page := range tt.pages {
				calls = append(calls, f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 100, cursor).Return(page, nil))
				rowsRead += int64(len(page))
				last := page[len(page)-1]
				cursor = &domain.PositionCursor{
					FreshnessAt: last.FreshnessAt,
					TripID:      last.TripID,
				}
			}
			gomock.InOrder(calls...)
			f.pool.scan(t.Context())

			if got := f.metric(t, "tripgo.stale_checks.rows_read", ""); got != rowsRead {
				t.Errorf("rows_read = %d, want %d", got, rowsRead)
			}
			for result, want := range map[metricResult]int64{
				resultQueued:  tt.queued,
				resultDropped: tt.dropped,
			} {
				if got := f.metric(t, "tripgo.stale_checks", result); got != want {
					t.Errorf("%s = %d, want %d", result, got, want)
				}
			}
			f.pool.closeQueue()
			for _, want := range tt.wantOrder {
				if got := f.pool.take(t.Context()); got == nil || got.request.TripID != want.TripID {
					t.Fatalf("want next trip %v, got %v", want.TripID, got)
				}
			}
		})
	}
}

func TestSaveSuppressionSpansPages(t *testing.T) {
	f := newFixture(t, 1, 2)
	f.pool.cfg.ScanBatchSize = 1
	all := jobs(2)
	first := f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 1, nil).
		DoAndReturn(func(ctx context.Context, _ time.Duration, _ int, _ *domain.PositionCursor) ([]domain.PositionRequest, error) {
			f.pool.BeginSave(ctx, all[1].TripID)(true)
			return all[:1], nil
		})
	second := f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 1,
		&domain.PositionCursor{
			FreshnessAt: all[0].FreshnessAt,
			TripID:      all[0].TripID,
		}).Return(all[1:], nil)
	third := f.repo.EXPECT().ListStaleTrips(gomock.Any(), time.Minute, 1,
		&domain.PositionCursor{
			FreshnessAt: all[1].FreshnessAt,
			TripID:      all[1].TripID,
		}).Return(nil, nil)
	gomock.InOrder(first, second, third)
	f.pool.scan(context.Background())
	if got := f.metric(t, "tripgo.stale_checks", resultQueued); got != 1 {
		t.Fatalf("queued = %d, want 1", got)
	}
}
