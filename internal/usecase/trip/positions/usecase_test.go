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
	point := domain.Position{
		TripID:     uuid.New(),
		RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	saved := point
	saved.ID = 42
	for _, tt := range []struct {
		name          string
		txErr         error
		want          domain.Position
		wantCommitted bool
	}{
		{
			name:          "success",
			want:          saved,
			wantCommitted: true,
		},
		{
			name:  "commit_error",
			txErr: commitError,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			ctrl := gomock.NewController(t)
			repo := NewMockrepository(ctrl)
			tx := NewMocktxManager(ctrl)
			queue := NewMockqueue(ctrl)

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
					return tt.txErr
				}),
				repo.EXPECT().UpdateLastPosition(ctx, point.TripID, point.RecordedAt).Return(nil),
				repo.EXPECT().InsertPosition(ctx, point).Return(saved, nil),
			)

			got, err := New(repo, tx, queue, noop.Int64Counter{}).Save(ctx, point)
			if !errors.Is(err, tt.txErr) {
				t.Fatalf("Save error = %v, want %v", err, tt.txErr)
			}
			if got != tt.want {
				t.Errorf("Save = %+v, want %+v", got, tt.want)
			}
			if !released || savedInQueue != tt.wantCommitted {
				t.Errorf("queue released = %v, committed = %v", released, savedInQueue)
			}
		})
	}
}
