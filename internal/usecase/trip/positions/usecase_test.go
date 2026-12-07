package positions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
)

func TestSaveNotificationsFollowCommit(t *testing.T) {
	commitError := errors.New("commit failed")
	for _, txErr := range []error{nil, commitError} {
		name := "success"
		if txErr != nil {
			name = "commit_error"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			ctrl := gomock.NewController(t)
			repo := NewMockrepository(ctrl)
			tx := NewMocktxManager(ctrl)
			queue := NewMockqueue(ctrl)
			point := domain.Position{
				TripID:     uuid.New(),
				RecordedAt: time.Now(),
			}
			saved := point
			saved.ID = 42
			var released, savedInQueue bool
			gomock.InOrder(
				queue.EXPECT().BeginSave(ctx, point.TripID).Return(func(committed bool) {
					released = true
					savedInQueue = committed
				}),
				tx.EXPECT().Do(ctx, gomock.Any()).DoAndReturn(func(ctx context.Context, run func(context.Context) error) error {
					if err := run(ctx); err != nil {
						return err
					}
					if released {
						t.Error("queue notified before commit")
					}
					return txErr
				}),
				repo.EXPECT().UpdateLastPosition(ctx, point.TripID, point.RecordedAt).Return(nil),
				repo.EXPECT().InsertPosition(ctx, point).Return(saved, nil),
			)
			got, err := New(repo, tx, queue, noop.Int64Counter{}).Save(ctx, point)
			if !errors.Is(err, txErr) {
				t.Fatalf("Save error = %v, want %v", err, txErr)
			}
			if txErr == nil && got != saved {
				t.Errorf("Save = %+v, want %+v", got, saved)
			}
			if !released || savedInQueue != (txErr == nil) {
				t.Errorf("queue released = %v, committed = %v", released, savedInQueue)
			}
		})
	}
}
