package positions

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metricResult string

const (
	resultSkipped   metricResult = ""
	resultQueued    metricResult = "queued"
	resultDuplicate metricResult = "duplicate"
	resultDropped   metricResult = "dropped"
	resultSuccess   metricResult = "success"
	resultError     metricResult = "error"
	resultCancelled metricResult = "cancelled"
)

type poolMetrics struct {
	checks, requests metric.Int64Counter
	duration         metric.Float64Histogram
	rowsRead         metric.Int64Histogram
}

func resultAttribute(result metricResult) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("result", string(result)))
}

func (p *Pool) registerMetrics(meter metric.Meter) error {
	var err error
	p.metrics.checks, err = meter.Int64Counter("tripgo.stale_checks")
	if err != nil {
		return fmt.Errorf("create stale checks metric: %w", err)
	}
	p.metrics.rowsRead, err = meter.Int64Histogram("tripgo.stale_checks.rows_read")
	if err != nil {
		return fmt.Errorf("create rows read metric: %w", err)
	}

	p.metrics.requests, err = meter.Int64Counter("tripgo.position_requests")
	if err != nil {
		return fmt.Errorf("create position requests metric: %w", err)
	}
	p.metrics.duration, err = meter.Float64Histogram("tripgo.position_requests.duration", metric.WithUnit("s"))
	if err != nil {
		return fmt.Errorf("create request duration metric: %w", err)
	}

	_, err = meter.Int64ObservableGauge("tripgo.position_requests.queue.size", metric.WithInt64Callback(
		func(_ context.Context, observer metric.Int64Observer) error {
			p.mu.Lock()
			size := len(p.queue)
			p.mu.Unlock()
			observer.Observe(int64(size))
			return nil
		},
	))
	if err != nil {
		return fmt.Errorf("create queue size metric: %w", err)
	}
	_, err = meter.Int64ObservableGauge("tripgo.position_requests.workers.active", metric.WithInt64Callback(
		func(_ context.Context, observer metric.Int64Observer) error {
			observer.Observe(p.active.Load())
			return nil
		},
	))
	if err != nil {
		return fmt.Errorf("create active workers metric: %w", err)
	}
	return nil
}
