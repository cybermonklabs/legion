package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOwnerLockModesPinTheReviewedOverload(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, owners := openOwnerLockStore(t)
	if _, err := s.Pool.Exec(ctx, `create table owner_overload_result (locked_key text, legacy_fleet boolean);
		create function public.owner_lock(text, integer, text[], integer, integer)
		returns setof owner_overload_result language plpgsql as $$
		begin return query select 'integer-overload'::text, false; end $$`); err != nil {
		t.Fatal(err)
	}
	const unpinned = `select locked_key from public.owner_lock('exclusive', $1, $2::pg_catalog.text[], 0, 0) as owner_lock`
	var selected string
	if err := s.Pool.QueryRow(ctx, unpinned, OwnerLockNamespace, []string{owners.issueA.LockKey()}).Scan(&selected); err != nil || selected != "integer-overload" {
		t.Fatalf("the unpinned control selected %q: %v", selected, err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table owner_overload_result in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, mode string
		take       func(pgx.Tx) error
	}{
		{"exclusive", "ExclusiveLock", func(tx pgx.Tx) error { return LockOwners(ctx, tx, owners.issueA) }},
		{"shared", "ShareLock", func(tx pgx.Tx) error { return LockOwnersShared(ctx, tx, owners.issueA) }},
		{"try", "ExclusiveLock", func(tx pgx.Tx) error {
			held, err := TryLockOwners(ctx, tx, owners.issueA)
			if err == nil && (len(held) != 1 || held[0] != owners.issueA) {
				t.Errorf("try held %v, want %v", held, owners.issueA)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := s.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			pool, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
				t.Fatal(err)
			}
			if err := row.take(tx); err != nil {
				t.Fatalf("the pinned %s mode reached the held alternate result type: %v", row.name, err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists (
				select from pg_catalog.pg_locks
				where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory'
					and classid::pg_catalog.int8 = $1::pg_catalog.int4
					and objid::pg_catalog.int8 = (pg_catalog.hashtext($2::pg_catalog.text)::pg_catalog.int8 & 4294967295)
					and objsubid = 2 and mode = $3::pg_catalog.text and granted)`,
				OwnerLockNamespace, owners.issueA.LockKey(), row.mode).Scan(&held); err != nil || !held {
				t.Fatalf("the pinned %s mode took the reviewed owner's %s: held=%t, error=%v", row.name, row.mode, held, err)
			}
		})
	}
}

//nolint:paralleltest // the cold-prepare control intentionally expires its 200 ms statement timeout.
func TestDottedFieldResolutionKeepsThePrepareBoundary(t *testing.T) {
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table derived_field_guard (k integer);
		create function public.lock_key(derived_field_guard) returns bigint
		language plpgsql immutable as $$ begin return 7287002; end $$`); err != nil {
		t.Fatal(err)
	}
	const sessionSQL = `select pg_catalog.pg_advisory_lock(v.lock_key) from (values (1)) as v(k)`
	const transactionSQL = `select pg_catalog.pg_advisory_xact_lock(v.lock_key) from (values (1)) as v(k)`
	config := s.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	config.ConnConfig.RuntimeParams["statement_timeout"] = "200ms"
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	validation, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{sessionSQL, transactionSQL} {
		if _, err := validation.Prepare(ctx, "", sql); err != nil {
			_ = validation.Close(ctx)
			t.Fatalf("the unlocked field control must resolve: %v", err)
		}
	}
	if err := validation.Close(ctx); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table derived_field_guard in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	control, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	_, err = control.Prepare(ctx, "held_field_control", transactionSQL)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		_ = control.Close(ctx)
		t.Fatalf("the held composite must cut an unlifted cold prepare with 57014: %v", err)
	}
	if err := control.Close(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	var wire bytes.Buffer
	conn.Conn().PgConn().Frontend().Trace(&wire, pgproto3.TracerOptions{SuppressTimestamps: true})
	err = ExecSessionLockWait(ctx, conn, sessionSQL)
	if err == nil || errors.As(err, &pgErr) || wire.Len() != 0 || conn.Conn().IsClosed() {
		t.Fatalf("the unknown field must refuse before send and preserve its session: error=%v, closed=%t, wire=%s", err, conn.Conn().IsClosed(), wire.String())
	}
	var still uint32
	if err := conn.QueryRow(ctx, `select pg_catalog.pg_backend_pid()`).Scan(&still); err != nil || still != pid {
		t.Fatalf("the refused session must remain usable on backend %d: backend=%d, error=%v", pid, still, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if before := lockWaitTimeoutIn(t, tx); before != lockWaitRoleDefault {
		t.Fatalf("the cold transaction starts at %s, want %s", before, lockWaitRoleDefault)
	}
	waited := make(chan error, 1)
	waitCtx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		waited <- ExecLockWait(waitCtx, tx, transactionSQL)
	}()
	defer func() {
		cancel()
		<-exited
	}()
	waitPastTheDefault(t, holder, pid, waited)
	if after := lockWaitTimeoutIn(t, tx); after != lockWaitRoleDefault {
		t.Fatalf("the transaction restored %s, want %s", after, lockWaitRoleDefault)
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select from pg_catalog.pg_locks
		where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory'
			and classid = 0 and objid = 7287002 and objsubid = 1 and granted)`).Scan(&held); err != nil || !held {
		t.Fatalf("the resolved transaction must hold the function's advisory key: held=%t, error=%v", held, err)
	}
}
