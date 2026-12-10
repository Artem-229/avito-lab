package create_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/create"
)

func TestCreateTrip(t *testing.T) {
	dbErr := errors.New("database unavailable")
	key := uuid.New()
	for _, tt := range []struct {
		name        string
		key         *uuid.UUID
		keyExists   bool
		storedHash  string
		createErr   error
		historyErr  error
		wantErr     error
		wantCreated bool
	}{
		{
			name:        "success",
			wantCreated: true,
		},
		{
			name:      "driver_busy",
			createErr: domain.ErrDriverBusy,
			wantErr:   domain.ErrDriverBusy,
		},
		{
			name:      "repository_failure",
			createErr: dbErr,
			wantErr:   dbErr,
		},
		{
			name:       "history_failure",
			historyErr: dbErr,
			wantErr:    dbErr,
		},
		{
			name:        "idempotent_create",
			key:         &key,
			wantCreated: true,
		},
		{
			name:      "idempotent_replay",
			key:       &key,
			keyExists: true,
		},
		{
			name:       "idempotency_conflict",
			key:        &key,
			keyExists:  true,
			storedHash: "different request",
			wantErr:    domain.ErrIdempotencyConflict,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			repo := NewMocktripsRepository(ctrl)
			history := NewMocktripsHistoryRepository(ctrl)
			idempotency := NewMockidempotencyRepository(ctrl)
			tx := NewMocktxManager(ctrl)

			ctx := t.Context()
			tx.EXPECT().Do(ctx, gomock.Any()).DoAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
			trip := &domain.Trip{
				UserID:   uuid.New(),
				DriverID: uuid.New(),
				Price:    100,
			}

			want := trip
			var reserve *gomock.Call
			if tt.key != nil {
				storedHash := tt.storedHash
				reserve = idempotency.EXPECT().Reserve(ctx, *tt.key, gomock.Any(), time.Hour).DoAndReturn(func(_ context.Context, _ uuid.UUID, hash string, _ time.Duration) (bool, error) {
					if storedHash == "" {
						storedHash = hash
					}
					return !tt.keyExists, nil
				})
				if tt.keyExists {
					storedTrip := *trip
					storedTrip.ID = uuid.New()
					readKey := idempotency.EXPECT().Get(ctx, *tt.key).After(reserve).DoAndReturn(func(context.Context, uuid.UUID) (string, uuid.UUID, error) {
						return storedHash, storedTrip.ID, nil
					})
					if tt.storedHash == "" {
						repo.EXPECT().GetTrip(ctx, storedTrip.ID).After(readKey).Return(&storedTrip, nil)
						want = &storedTrip
					}
				}
			}

			if !tt.keyExists {
				insert := repo.EXPECT().CreateTrip(ctx, trip).DoAndReturn(func(_ context.Context, input *domain.Trip) (*domain.Trip, error) {
					if input.ID == uuid.Nil {
						t.Fatal("trip ID was not generated")
					}
					if tt.createErr != nil {
						return nil, tt.createErr
					}
					return input, nil
				})
				if reserve != nil {
					insert.After(reserve)
				}
				if tt.createErr == nil {
					record := history.EXPECT().CreateRecord(ctx, gomock.Any(), nil, domain.StatusActive, "new trip").After(insert).DoAndReturn(func(_ context.Context, id uuid.UUID, _ *domain.Status, _ domain.Status, _ string) error {
						if id != trip.ID {
							t.Fatalf("history trip ID = %v, want %v", id, trip.ID)
						}
						return tt.historyErr
					})
					if tt.key != nil && tt.historyErr == nil {
						idempotency.EXPECT().SetTrip(ctx, *tt.key, gomock.Any()).After(record).DoAndReturn(func(_ context.Context, _, id uuid.UUID) error {
							if id != trip.ID {
								t.Fatal("wrong idempotency trip ID")
							}
							return nil
						})
					}
				}
			}
			uc := create.New(&create.Deps{
				Trips:          repo,
				TripsHistory:   history,
				Idempotency:    idempotency,
				TxManager:      tx,
				IdempotencyTTL: time.Hour,
			})
			if tt.wantErr != nil {
				want = nil
			}

			got, created, err := uc.CreateTrip(ctx, trip, tt.key)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if got != want || created != tt.wantCreated {
				t.Fatalf("got (%+v, %t), want (%+v, %t)", got, created, want, tt.wantCreated)
			}
		})
	}
}
