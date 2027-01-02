package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pushedHead = "5555555555555555555555555555555555555555"

type claimMarkWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func claimMarkExec(t *testing.T, q claimMarkWriter, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func claimMarkCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_request_item_claim_marks`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

type itemUseQueryCounter struct {
	store.Queryer
	queries int
}

func (q *itemUseQueryCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *itemUseQueryCounter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.queries++
	return q.Queryer.QueryRow(ctx, sql, args...)
}
