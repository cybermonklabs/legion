package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func LockIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}
