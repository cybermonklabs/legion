package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdOneRow(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the row's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	tag, err := holder.Exec(ctx, query+` for update`, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold one row by %s: %d rows, %v", query, tag.RowsAffected(), err)
	}
	return holder
}
