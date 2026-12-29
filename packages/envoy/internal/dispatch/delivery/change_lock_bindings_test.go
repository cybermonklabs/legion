package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func beginDeliveryBinding(t *testing.T, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func changeLockBindingIdentity(t *testing.T, ctx context.Context, tx pgx.Tx, wantObject int) {
	t.Helper()
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from pg_catalog.pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted
		  and classid = 6900 and objid::pg_catalog.int8 = $1::pg_catalog.int8 and objsubid = 2`, wantObject).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the participant holds %d copies of advisory identity (6900, %d), %v; want one", held, wantObject, err)
	}
}
