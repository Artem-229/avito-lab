package trip

import (
	"context"
	"fmt"

	"github.com/Artem-229/avito-lab/internal/infra/postgres/transaction"
)

func (t *TripsRepository) CountActive(ctx context.Context) (int64, error) {
	query, args, err := psql.Select("count(*)").
		From("trips").
		Where("status = 'active'").
		ToSql()
	if err != nil {
		return 0, fmt.Errorf("build active trips count query: %w", err)
	}

	var count int64
	if err := transaction.ExtractTx(ctx, t.pool).QueryRow(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active trips: %w", err)
	}
	return count, nil
}
