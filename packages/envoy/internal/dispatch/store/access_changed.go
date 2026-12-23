package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const AccessChangedChannel = "dispatch_access_changed"

func AnnounceAccessChange(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, AccessChangedChannel); err != nil {
		return fmt.Errorf("announce the access change: %w", err)
	}
	return nil
}
