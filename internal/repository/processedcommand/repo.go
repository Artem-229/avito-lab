package processedcommand

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Artem-229/avito-lab/internal/infra/postgres/transaction"
)

type Repository struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

func (r *Repository) AlreadyProcessed(ctx context.Context, id uuid.UUID) (bool, error) {
	db := transaction.ExtractTx(ctx, r.pool)
	// Hold the lock through commit so a concurrent duplicate sees the inbox row.
	if _, err := db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", id.String()); err != nil {
		return false, fmt.Errorf("lock command: %w", err)
	}
	var exists bool
	err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM processed_commands WHERE command_id = $1)", id).Scan(&exists)
	return exists, err
}

func (r *Repository) Record(ctx context.Context, commandID, tripID uuid.UUID) error {
	_, err := transaction.ExtractTx(ctx, r.pool).Exec(ctx, "INSERT INTO processed_commands (command_id, trip_id) VALUES ($1, $2)", commandID, tripID)
	return err
}
