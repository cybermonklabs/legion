package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A release opens this pool before it runs the migrations, so a connection can meet a schema with no
// kept_values_begin and serve writes on the next one.
func TestAConnectionIsReadiedBeforeItsFirstWriteOnceTheSchemaAllowsIt(t *testing.T) {
	t.Parallel()
	s := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	config := s.Pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(single)
	t.Cleanup(pool.Close)
	migrate := func(direction string) {
		t.Helper()
		text, err := migrationFiles.ReadFile("migrations/20261227162500_kept_values_tables_stay" + direction)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool.Exec(ctx, string(text)); err != nil {
			t.Fatal(err)
		}
	}
	require := func(when string, options pgx.TxOptions, want bool) {
		t.Helper()
		tx, err := pool.BeginTx(ctx, options)
		if err != nil {
			t.Fatalf("begin %s: %v", when, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var made, holdsID bool
		if err := tx.QueryRow(ctx, `
			select to_regclass('pg_temp.user_agent_unread_parents') is not null and to_regclass('pg_temp.comment_hydration_due') is not null,
				pg_current_xact_id_if_assigned() is not null`).Scan(&made, &holdsID); err != nil {
			t.Fatal(err)
		}
		if made != want || holdsID {
			t.Errorf("%s: the connection has its tables %t, want %t; the transaction begins with an id %t, want none", when, made, want, holdsID)
		}
	}
	migrate(".down.sql")
	require("a write on the schema before the function", pgx.TxOptions{}, false)
	migrate(".up.sql")
	require("a read-only transaction", pgx.TxOptions{AccessMode: pgx.ReadOnly}, false)
	require("the first write after the migration", pgx.TxOptions{}, true)
	require("the write after that", pgx.TxOptions{}, true)
}
