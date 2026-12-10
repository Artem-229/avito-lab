package positions

import (
	"bytes"
	"context"
	"slices"

	"go.opentelemetry.io/otel/trace"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func compareTask(a, b *task) int {
	if order := b.request.FreshnessAt.Compare(a.request.FreshnessAt); order != 0 {
		return order
	}
	return bytes.Compare(b.request.TripID[:], a.request.TripID[:])
}

func (p *Pool) enqueue(request domain.PositionRequest, scan trace.SpanContext) (metricResult, *task) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.savedDuringScan[request.TripID]; ok {
		return resultSkipped, nil
	}
	if p.pending[request.TripID] != nil {
		return resultDuplicate, nil
	}

	job := &task{
		request: request,
		scan:    scan,
	}
	var dropped *task
	if len(p.queue) == p.cfg.QueueSize {
		dropped = p.queue[0]
		if compareTask(job, dropped) <= 0 {
			return resultDropped, job
		}
		p.queue = slices.Delete(p.queue, 0, 1)
		delete(p.pending, dropped.request.TripID)
	}
	index, _ := slices.BinarySearchFunc(p.queue, job, compareTask)
	p.queue = slices.Insert(p.queue, index, job)
	p.pending[request.TripID] = job
	p.queueReady.Signal()
	return resultQueued, dropped
}

func (p *Pool) removeQueued(job *task) bool {
	index, found := slices.BinarySearchFunc(p.queue, job, compareTask)
	if found {
		p.queue = slices.Delete(p.queue, index, index+1)
		delete(p.pending, job.request.TripID)
	}
	return found
}

func (p *Pool) take(ctx context.Context) *task {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ctx.Err() == nil {
		for i := len(p.queue) - 1; i >= 0; i-- {
			job := p.queue[i]
			if p.saves[job.request.TripID] == 0 {
				p.queue = slices.Delete(p.queue, i, i+1)
				return job
			}
		}
		if len(p.queue) == 0 && p.queueClosed {
			break
		}
		p.queueReady.Wait()
	}
	return nil
}

func (p *Pool) closeQueue() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queueClosed = true
	p.queueReady.Broadcast()
}
