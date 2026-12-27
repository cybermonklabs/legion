package store

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func poolOfOne(t *testing.T, s *Store) *Pool {
	t.Helper()
	config := s.Pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(single)
	t.Cleanup(pool.Close)
	return pool
}

// A release opens this pool before it runs the migrations, so a connection can meet a schema with no
// kept_values_begin and serve writes on the next one.
func TestAConnectionIsReadiedBeforeItsFirstWriteOnceTheSchemaAllowsIt(t *testing.T) {
	t.Parallel()
	s := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	pool := poolOfOne(t, s)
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
	held := &Store{Pool: pool}
	if err := held.WithClickHouseMigrationKey(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	require("the first write after a session key's reset", pgx.TxOptions{}, true)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which every test of the process writes to.
func TestAConnectionThatClosesWhileItIsReadiedIsLoggedUnlessItsRequestEnded(t *testing.T) {
	s := openMigratedTestStore(t, latestVersion)
	ctx := testwait.Context(t)
	warmWith := func(body string) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `create or replace function public.kept_values_warm() returns void language plpgsql as $$ begin `+body+` end $$`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Pool.Exec(ctx, `create sequence public.kept_values_warmed`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	closed := func() []string {
		var lines []string
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, "closed while it was readied") {
				lines = append(lines, line)
			}
		}
		return lines
	}

	warmWith(`if nextval('public.kept_values_warmed') = 1 then perform pg_terminate_backend(pg_backend_pid()), pg_sleep(600); end if;`)
	tx, err := poolOfOne(t, s).Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write after the first connection died: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if lines := closed(); len(lines) != 1 || !strings.Contains(lines[0], "terminating connection due to administrator command") {
		t.Fatalf("a connection that the server ended logged %q, want one line with the cause", lines)
	}

	warmWith(`perform pg_sleep(600);`)
	pool := poolOfOne(t, s)
	request, end := context.WithCancel(ctx)
	defer end()
	begun := make(chan error, 1)
	go func() {
		_, err := pool.Begin(request)
		begun <- err
	}()
	testwait.Until(t, "the set-up to run", func() (bool, bool) {
		var running bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep')`).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return running, running
	})
	end()
	if err := testwait.Receive(t, "the ended request's begin", begun); !errors.Is(err, context.Canceled) {
		t.Fatalf("the ended request's begin: %v, want its cancellation", err)
	}
	if lines := closed(); len(lines) != 1 {
		t.Errorf("a request that ended logged %q, want nothing more", lines[1:])
	}
}
