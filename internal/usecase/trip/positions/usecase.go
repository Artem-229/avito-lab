package positions

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/positionfeed"
)

//go:generate go tool mockgen -source=usecase.go -destination=mocks_test.go -package=positions

type repository interface {
	UpdateLastPosition(context.Context, uuid.UUID, time.Time) error
	InsertPosition(context.Context, domain.Position) (domain.Position, error)
	ListPositions(context.Context, uuid.UUID) ([]domain.Position, error)
}

type txManager interface {
	Do(context.Context, func(context.Context) error) error
}

type queue interface {
	BeginSave(context.Context, uuid.UUID) func(committed bool)
}

type Usecase struct {
	repo  repository
	tx    txManager
	queue queue
	saved metric.Int64Counter
	feed  *positionfeed.Feed
}

func New(repo repository, tx txManager, queue queue, saved metric.Int64Counter) *Usecase {
	return &Usecase{
		repo:  repo,
		tx:    tx,
		queue: queue,
		saved: saved,
	}
}

func (u *Usecase) WithFeed(feed *positionfeed.Feed) *Usecase {
	u.feed = feed
	return u
}

func (u *Usecase) Save(ctx context.Context, position domain.Position) (domain.Position, error) {
	if err := position.Validate(time.Now()); err != nil {
		return domain.Position{}, err
	}

	if u.feed != nil {
		unlock := u.feed.Lock(position.TripID)
		defer unlock()
	}

	finishSave := u.queue.BeginSave(ctx, position.TripID)
	committed := false
	defer func() {
		finishSave(committed)
		if committed {
			u.saved.Add(ctx, 1)
		}
	}()

	var saved domain.Position
	err := u.tx.Do(ctx, func(ctx context.Context) error {
		if err := u.repo.UpdateLastPosition(ctx, position.TripID, position.RecordedAt); err != nil {
			return err
		}

		var err error
		saved, err = u.repo.InsertPosition(ctx, position)
		return err
	})
	if err != nil {
		return domain.Position{}, err
	}

	committed = true
	if u.feed != nil {
		u.feed.Publish(saved)
	}
	return saved, nil
}

func (u *Usecase) List(ctx context.Context, tripID uuid.UUID) ([]domain.Position, error) {
	return u.repo.ListPositions(ctx, tripID)
}
