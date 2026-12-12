package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestASwitchedOwnerSectionRestoresItsPriorRole(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	request, err := store.OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, request.Close)
	ctx := store.WithViewer(t.Context(), model.Viewer{Open: true})
	for _, pool := range []*store.Pool{database.Pool, request} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		var before, inside, after, owner string
		if err := tx.QueryRow(ctx, `select current_user::text, session_user::text`).Scan(&before, &owner); err != nil {
			t.Fatal(err)
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			store.QueueAsOwner(b, func(b *store.WriteBatch) {
				store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) {
					b.Queue("read the role only in the test", `select current_user::text`).QueryRow(func(row pgx.Row) error { return row.Scan(&inside) })
				})
			})
			b.Queue("read the restored role only in the test", `select current_user::text`).QueryRow(func(row pgx.Row) error { return row.Scan(&after) })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if inside != owner || after != before {
			t.Fatalf("before=%q inside=%q owner=%q after=%q", before, inside, owner, after)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) { b.Queue("fail inside the owner section", `select 1/0`) })
		return nil
	})
	if err == nil {
		t.Fatal("the failed owner section succeeded")
	}
	if _, err := tx.Exec(ctx, `select current_user`); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("failed owner section left a live transaction: %v", err)
	}
}
