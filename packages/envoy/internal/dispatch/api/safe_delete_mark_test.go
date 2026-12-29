package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type storedDeleteMark struct {
	held                 bool
	deletedAt, deletedBy string
	count                int64
}

func readDeleteMark(t *testing.T, database *store.Store, document string) storedDeleteMark {
	t.Helper()
	mark := storedDeleteMark{held: true}
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(deleted_at::text, ''), coalesce(deleted_by->>'id', ''), delete_count
		from artifact_deletions where artifact_id = $1`, document,
	).Scan(&mark.deletedAt, &mark.deletedBy, &mark.count)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedDeleteMark{}
	}
	if err != nil {
		t.Fatalf("read the delete mark of %s: %v", document, err)
	}
	return mark
}
