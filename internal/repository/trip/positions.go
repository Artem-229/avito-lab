package trip

import (
	"context"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	domain "github.com/Artem-229/avito-lab/internal/domain/trip"
	"github.com/Artem-229/avito-lab/internal/infra/postgres/transaction"
)

func (t *TripsRepository) UpdateLastPosition(ctx context.Context, tripID uuid.UUID, recordedAt time.Time) error {
	query, args, err := psql.Update("trips").
		Set("last_position_at", sq.Expr("GREATEST(last_position_at, ?)", recordedAt)).
		Where(sq.Eq{"id": tripID, statusColumn: domain.StatusActive}).
		ToSql()
	if err != nil {
		return fmt.Errorf("build last position update: %w", err)
	}

	db := transaction.ExtractTx(ctx, t.pool)
	tag, err := db.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update last position: %w", err)
	}
	if tag.RowsAffected() != 0 {
		return nil
	}

	query, args, err = psql.Select("1").From("trips").Where(sq.Eq{"id": tripID}).ToSql()
	if err != nil {
		return fmt.Errorf("build trip existence query: %w", err)
	}

	var one int
	err = db.QueryRow(ctx, query, args...).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrTripNotFound
	}
	if err != nil {
		return fmt.Errorf("check trip existence: %w", err)
	}
	return domain.ErrTripCompleted
}

func (t *TripsRepository) InsertPosition(ctx context.Context, position domain.Position) (domain.Position, error) {
	query, args, err := psql.Insert("trip_positions").
		Columns("trip_id", "latitude", "longitude", "recorded_at").
		Values(position.TripID, position.Coordinates.Latitude, position.Coordinates.Longitude, position.RecordedAt).
		Suffix("RETURNING id, recorded_at").
		ToSql()
	if err != nil {
		return domain.Position{}, fmt.Errorf("build position insert: %w", err)
	}

	err = transaction.ExtractTx(ctx, t.pool).QueryRow(ctx, query, args...).Scan(&position.ID, &position.RecordedAt)
	if err != nil {
		return domain.Position{}, fmt.Errorf("insert position: %w", err)
	}
	return position, nil
}

func (t *TripsRepository) ListPositions(ctx context.Context, tripID uuid.UUID) ([]domain.Position, error) {
	query, args, err := psql.Select("p.id", "p.latitude", "p.longitude", "p.recorded_at").
		From("trips t").
		LeftJoin("trip_positions p ON p.trip_id = t.id").
		Where(sq.Eq{"t.id": tripID}).
		OrderBy("p.recorded_at", "p.id").
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("build positions query: %w", err)
	}

	rows, err := t.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query positions: %w", err)
	}

	positions := make([]domain.Position, 0)
	found := false
	defer rows.Close()

	for rows.Next() {
		found = true
		var id *int64
		var lat, lon *float64
		var recordedAt *time.Time
		if err := rows.Scan(&id, &lat, &lon, &recordedAt); err != nil {
			return nil, fmt.Errorf("scan position: %w", err)
		}
		if id != nil {
			positions = append(positions, domain.Position{
				ID:     *id,
				TripID: tripID,
				Coordinates: domain.Point{
					Latitude:  *lat,
					Longitude: *lon,
				},
				RecordedAt: *recordedAt,
			})
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read positions: %w", err)
	}
	if !found {
		return nil, domain.ErrTripNotFound
	}
	return positions, nil
}

func (t *TripsRepository) ListStaleTrips(ctx context.Context, staleAfter time.Duration, limit int, after *domain.PositionCursor) ([]domain.PositionRequest, error) {
	const freshness = "COALESCE(last_position_at, started_at)"

	interval := pgtype.Interval{
		Microseconds: staleAfter.Microseconds(),
		Valid:        true,
	}
	builder := psql.Select("id", "driver_id", freshness).
		From("trips").
		Where("status = 'active'").
		Where(freshness+" < statement_timestamp() - ?::interval", interval).
		OrderBy(freshness, "id").
		Suffix("LIMIT ?", limit)
	if after != nil {
		builder = builder.Where("("+freshness+", id) > (?, ?)", after.FreshnessAt, after.TripID)
	}
	query, args, err := builder.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build stale trips query: %w", err)
	}

	rows, err := t.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query stale trips: %w", err)
	}
	trips, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.PositionRequest])
	if err != nil {
		return nil, fmt.Errorf("read stale trips: %w", err)
	}
	return trips, nil
}
