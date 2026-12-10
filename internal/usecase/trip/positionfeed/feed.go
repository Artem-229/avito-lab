package positionfeed

import (
	"sync"

	"github.com/google/uuid"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

type Feed struct {
	operations  [64]sync.Mutex
	mu          sync.Mutex
	subscribers map[uuid.UUID]map[*Subscription]struct{}
	closed      bool
	capacity    int
}

type Subscription struct {
	Positions chan domain.Position
	Done      chan struct{}
	slow      bool
}

func New(capacity int) *Feed {
	return &Feed{capacity: capacity, subscribers: make(map[uuid.UUID]map[*Subscription]struct{})}
}

// Lock keeps post-commit notifications ordered with respect to finishing the trip.
func (f *Feed) Lock(id uuid.UUID) func() {
	mu := &f.operations[id[0]%byte(len(f.operations))]
	mu.Lock()
	return mu.Unlock
}

func (f *Feed) Subscribe(id uuid.UUID) (*Subscription, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sub := &Subscription{Positions: make(chan domain.Position, f.capacity), Done: make(chan struct{})}
	if f.closed {
		close(sub.Positions)
		close(sub.Done)
		return sub, func() {}
	}

	if f.subscribers[id] == nil {
		f.subscribers[id] = make(map[*Subscription]struct{})
	}
	f.subscribers[id][sub] = struct{}{}
	return sub, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.remove(id, sub)
	}
}

// Slow reports an overflow. Call it only after Done has closed.
func (s *Subscription) Slow() bool { return s.slow }

func (f *Feed) Publish(p domain.Position) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for sub := range f.subscribers[p.TripID] {
		select {
		case sub.Positions <- p:
		default:
			sub.slow = true
			f.remove(p.TripID, sub)
		}
	}
}

func (f *Feed) Finish(id uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for sub := range f.subscribers[id] {
		f.remove(id, sub)
	}
}

func (f *Feed) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for id, subs := range f.subscribers {
		for sub := range subs {
			f.remove(id, sub)
		}
	}
}

func (f *Feed) remove(id uuid.UUID, sub *Subscription) {
	subs := f.subscribers[id]
	if _, exists := subs[sub]; !exists {
		return
	}
	delete(subs, sub)
	if len(subs) == 0 {
		delete(f.subscribers, id)
	}

	close(sub.Done)
	close(sub.Positions)
}
