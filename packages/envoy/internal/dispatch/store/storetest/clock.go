package storetest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var clocks atomic.Int64

// ClockAt reopens database with a now() that answers at, for the owner's statements and for a request's.
func ClockAt(t testing.TB, database *store.Store, at time.Time, configure ...func(*pgxpool.Config)) *store.Store {
	t.Helper()
	ctx := context.Background()
	at = at.UTC().Truncate(time.Microsecond)
	schema := fmt.Sprintf("clock_%d", clocks.Add(1))
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select '%[2]s'::timestamptz $$;
		grant usage on schema %[1]s to %[3]s;
	`, schema, at.Format(time.RFC3339Nano), store.RequestRole)); err != nil {
		t.Fatalf("storetest: make a clock that stands at %s: %v", at, err)
	}
	pinned := Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
		for _, change := range configure {
			change(config)
		}
	})
	err := pgx.BeginFunc(ctx, pinned.Pool, func(tx pgx.Tx) error {
		var owner, request time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select now()`).Scan(&request); err != nil {
			return err
		}
		if !owner.Equal(at) || !request.Equal(at) {
			return fmt.Errorf("the owner reads %s and a request %s, want %s for both", owner, request, at)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("storetest: read the clock that stands at %s: %v", at, err)
	}
	return pinned
}
