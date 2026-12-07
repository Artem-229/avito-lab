//go:build integration

package trip_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/infra/postgres/transaction"
	triprepo "github.com/Artem-229/avito-lab/internal/repository/trip"
)

func TestStaleTripPages(t *testing.T) {
	ctx := t.Context()
	pool := testPool(t)
	repo := triprepo.NewTripsRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-96 * time.Hour)
	newer := old.Add(time.Hour)
	fresh := now.Add(-time.Second)
	fixtures := []struct {
		startedAt      time.Time
		lastPositionAt *time.Time
		completed      bool
		wantFreshness  time.Time
	}{
		{
			startedAt:     old,
			wantFreshness: old,
		},
		{
			startedAt:      old.Add(-time.Hour),
			lastPositionAt: &old,
			wantFreshness:  old,
		},
		{
			startedAt:     newer,
			wantFreshness: newer,
		},
		{
			startedAt:      old,
			lastPositionAt: &fresh,
		},
		{startedAt: fresh},
		{
			startedAt: old,
			completed: true,
		},
	}

	want := make([]domain.PositionRequest, 0, 3)
	for _, fixture := range fixtures {
		trip := createPositionTrip(t, ctx, pool, repo)
		if _, err := pool.Exec(ctx, "UPDATE trips SET started_at = $2, last_position_at = $3 WHERE id = $1",
			trip.ID, fixture.startedAt, fixture.lastPositionAt); err != nil {
			t.Fatal(err)
		}
		if fixture.completed {
			if _, err := repo.FinishTrip(ctx, trip.ID, now); err != nil {
				t.Fatal(err)
			}
		}
		if !fixture.wantFreshness.IsZero() {
			want = append(want, domain.PositionRequest{
				TripID:      trip.ID,
				DriverID:    trip.DriverID,
				FreshnessAt: fixture.wantFreshness,
			})
		}
	}
	if bytes.Compare(want[0].TripID[:], want[1].TripID[:]) > 0 {
		want[0], want[1] = want[1], want[0]
	}

	var cursor *domain.PositionCursor
	for i, trip := range want {
		page, err := repo.ListStaleTrips(ctx, 72*time.Hour, 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != 1 || page[0].TripID != trip.TripID || page[0].DriverID != trip.DriverID || !page[0].FreshnessAt.Equal(trip.FreshnessAt) {
			t.Fatalf("page %d = %v, want [%+v]", i+1, page, trip)
		}
		cursor = &domain.PositionCursor{
			FreshnessAt: page[0].FreshnessAt,
			TripID:      page[0].TripID,
		}
	}
	if page, err := repo.ListStaleTrips(ctx, 72*time.Hour, 1, cursor); err != nil || len(page) != 0 {
		t.Fatalf("last page = %v, %v; want empty", page, err)
	}
}

func TestPositionTransaction(t *testing.T) {
	ctx := t.Context()
	pool := testPool(t)
	repo := triprepo.NewTripsRepository(pool)
	tx := transaction.NewTxManager(pool, time.Second)
	created := createPositionTrip(t, ctx, pool, repo)
	if created.LastPositionAt != nil {
		t.Fatalf("last_position_at on new trip = %v, want nil", created.LastPositionAt)
	}
	id := created.ID
	missing := uuid.New()
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, err := repo.ListPositions(ctx, missing); !errors.Is(err, domain.ErrTripNotFound) {
		t.Fatalf("missing route: %v", err)
	}
	if err := repo.UpdateLastPosition(ctx, missing, now); !errors.Is(err, domain.ErrTripNotFound) {
		t.Fatalf("update for absent trip: %v", err)
	}
	if points, err := repo.ListPositions(ctx, id); err != nil || points == nil || len(points) != 0 {
		t.Fatalf("empty route = %v, %v", points, err)
	}

	save := func(point domain.Position) (domain.Position, error) {
		var saved domain.Position
		err := tx.Do(ctx, func(ctx context.Context) error {
			if err := repo.UpdateLastPosition(ctx, point.TripID, point.RecordedAt); err != nil {
				return err
			}
			var err error
			saved, err = repo.InsertPosition(ctx, point)
			return err
		})
		return saved, err
	}

	old := now.Add(-time.Minute)
	ids := make([]int64, 0, 3)
	for _, at := range []time.Time{now, old, old} {
		point, err := save(domain.Position{
			TripID:     id,
			RecordedAt: at,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, point.ID)
	}
	if _, err := save(domain.Position{
		TripID:      id,
		Coordinates: domain.Point{Latitude: 91},
		RecordedAt:  now.Add(time.Second),
	}); err == nil {
		t.Fatal("insert outside coordinate range succeeded")
	}

	updated, err := repo.GetTrip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastPositionAt == nil || !updated.LastPositionAt.Equal(now) {
		t.Errorf("last_position_at = %v, want %v", updated.LastPositionAt, now)
	}
	points, err := repo.ListPositions(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]int64, len(points))
	for i, point := range points {
		got[i] = point.ID
	}
	if want := []int64{ids[1], ids[2], ids[0]}; !slices.Equal(got, want) {
		t.Errorf("route IDs = %v, want %v", got, want)
	}
}

func TestPositionAndFinishSerialize(t *testing.T) {
	pool := testPool(t)
	repo := triprepo.NewTripsRepository(pool)
	tx := transaction.NewTxManager(pool, time.Second)
	for _, tt := range []struct {
		name        string
		finishFirst bool
		wantErr     error
		wantCount   int
	}{
		{
			name:      "position first",
			wantCount: 1,
		},
		{
			name:        "finish first",
			finishFirst: true,
			wantErr:     domain.ErrTripCompleted,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			id := createPositionTrip(t, ctx, pool, repo).ID
			now := time.Now().UTC()
			finish := func(ctx context.Context) error {
				_, err := repo.FinishTrip(ctx, id, now)
				return err
			}
			save := func(ctx context.Context) error {
				if err := repo.UpdateLastPosition(ctx, id, now); err != nil {
					return err
				}
				_, err := repo.InsertPosition(ctx, domain.Position{
					TripID:     id,
					RecordedAt: now,
				})
				return err
			}
			first, second := save, finish
			if tt.finishFirst {
				first, second = finish, save
			}

			started := make(chan struct{})
			secondDone := make(chan error, 1)
			if err := tx.Do(ctx, func(firstCtx context.Context) error {
				if err := first(firstCtx); err != nil {
					return err
				}
				go func() {
					secondDone <- tx.Do(ctx, func(secondCtx context.Context) error {
						close(started)
						return second(secondCtx)
					})
				}()
				select {
				case <-started:
					return nil
				case err := <-secondDone:
					return fmt.Errorf("start second transaction: %w", err)
				case <-ctx.Done():
					return ctx.Err()
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-secondDone; !errors.Is(err, tt.wantErr) {
				t.Fatalf("second transaction error = %v, want %v", err, tt.wantErr)
			}
			points, err := repo.ListPositions(ctx, id)
			if err != nil || len(points) != tt.wantCount {
				t.Fatalf("route points = %d, want %d, error = %v", len(points), tt.wantCount, err)
			}
		})
	}
}

func createPositionTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, repo *triprepo.TripsRepository) *domain.Trip {
	t.Helper()
	id := uuid.New()
	cleanupTrip(t, pool, id)
	trip, err := repo.CreateTrip(ctx, validTrip(id, uuid.New()))
	if err != nil {
		t.Fatal(err)
	}
	return trip
}
