package finish_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/finish"
)

func TestFinishTrip(t *testing.T) {
	dbErr := errors.New("database unavailable")
	for _, tt := range []struct {
		name       string
		status     domain.Status
		getErr     error
		updateErr  error
		historyErr error
		txErr      error
		wantErr    error
		publish    bool
	}{
		{
			name:    "success",
			status:  domain.StatusActive,
			publish: true,
		},
		{
			name:    "not_found",
			getErr:  domain.ErrTripNotFound,
			wantErr: domain.ErrTripNotFound,
		},
		{
			name:    "completed",
			status:  domain.StatusCompleted,
			wantErr: domain.ErrTripCompleted,
		},
		{
			name:      "concurrent_finish",
			status:    domain.StatusActive,
			updateErr: domain.ErrTripCompleted,
			wantErr:   domain.ErrTripCompleted,
		},
		{
			name:       "history_failure",
			status:     domain.StatusActive,
			historyErr: dbErr,
			wantErr:    dbErr,
		},
		{
			name:    "transaction_failure",
			txErr:   dbErr,
			wantErr: dbErr,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			repo := NewMocktripsRepository(ctrl)
			history := NewMocktripsHistoryRepository(ctrl)
			tx := NewMocktxManager(ctrl)
			publisher := NewMockpublisher(ctrl)

			uc := finish.New(&finish.Deps{
				Trips:        repo,
				TripsHistory: history,
				TxManager:    tx,
				Publisher:    publisher,
			})

			ctx := t.Context()
			tripID := uuid.New()
			var trip *domain.Trip
			var committed bool
			runTx := tx.EXPECT().Do(ctx, gomock.Any())
			if tt.txErr != nil {
				runTx.Return(tt.txErr)
			} else {
				runTx.DoAndReturn(func(ctx context.Context, fn func(context.Context) error) error {
					err := fn(ctx)
					committed = err == nil
					return err
				})
				if tt.getErr == nil {
					trip = &domain.Trip{
						ID:     tripID,
						Status: tt.status,
					}
				}
				read := repo.EXPECT().GetTrip(ctx, tripID).Return(trip, tt.getErr)
				if tt.status == domain.StatusActive {
					update := repo.EXPECT().FinishTrip(ctx, tripID, gomock.Any()).After(read).DoAndReturn(func(_ context.Context, _ uuid.UUID, at time.Time) (*domain.Trip, error) {
						if trip.Status != domain.StatusCompleted || trip.FinishedAt == nil || !trip.FinishedAt.Equal(at) || at.IsZero() {
							t.Fatalf("repository called before domain transition: %+v, at %v", trip, at)
						}
						if tt.updateErr != nil {
							return nil, tt.updateErr
						}
						return trip, nil
					})
					if tt.updateErr == nil {
						from := domain.StatusActive
						history.EXPECT().CreateRecord(ctx, tripID, &from, domain.StatusCompleted, "trip finished").After(update).Return(tt.historyErr)
					}
				}
			}

			if tt.publish {
				publisher.EXPECT().PublishTripCompleted(ctx, trip).Do(func(context.Context, *domain.Trip) {
					if !committed {
						t.Error("event published before commit")
					}
				})
			}

			got, err := uc.FinishTrip(ctx, tripID)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if got != nil {
					t.Errorf("FinishTrip returned %+v with error %v, want nil trip", got, err)
				}
				return
			}
			if got != trip || got.Status != domain.StatusCompleted {
				t.Fatalf("unexpected result: %+v", got)
			}
		})
	}
}
