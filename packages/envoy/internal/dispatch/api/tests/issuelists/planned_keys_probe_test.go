//go:build testhooks

package issuelists_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func probeKeys(ctx context.Context, tx pgx.Tx, closedFrom *time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `select i.key from issues i where i.status = 'done' and ($1::timestamptz is null or i.closed_at >= $1)
		and (`+workflowstore.PlannedOrRated("i.key", "i.project_key", "$2")+`)`, closedFrom, []string(nil))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
