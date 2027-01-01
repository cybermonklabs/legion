package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const goingRunTablesVersion = 20261222141900

const goingRunSeed = `
	insert into going_runs (id, author_login, words, conversation_id, level, mode, state, shape, first_step_at, first_text_at)
	values (':run', 'alice', 'tidy DEMO-1', ':run', 'standard', 'ask', 'done', 1, now(), now());
	insert into going_runs (id, author_login, words, conversation_id, continues, level, mode, state, shape)
	values (':follow_up', 'alice', 'and close it', ':run', ':run', 'fast', 'ask', 'queued', 1);
	insert into going_run_steps (run_id, step, kind, body, note)
	values (':run', 0, 'model', '{}', 'asked the model'), (':follow_up', 0, 'model', '{}', 'asked again');
	insert into going_run_events (run_id, sequence, name, data) values (':run', 1, 'text', '{"delta": "hi"}');
	insert into going_run_grants (run_id, kind, login, generation, expires_at)
	values (':run', 'sign_in', 'alice', 3, now() + interval '30 days'), (':follow_up', 'header', 'alice', null, null);`

func TestTheRunTablesHoldTheirRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, goingRunTablesVersion-1)
	exec := func(t *testing.T, what, statement string, arguments ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// The preceding build uses owner-lock protocol 1 but does not register a run shape.
	const register = `insert into server_processes (instance, signing_keys, owner_lock_protocol) values ($1::uuid, '{fingerprint}', 1)`
	const before = "00000000-0000-4000-8000-0000000000b1"
	const after = "00000000-0000-4000-8000-0000000000b2"
	exec(t, "register a process before the migration", register, before)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate over the schema before the run tables: %v", err)
	}

	seed := func(t *testing.T, run, followUp string) {
		t.Helper()
		facts.Exec(t, db.Pool, strings.NewReplacer(":follow_up", followUp, ":run", run).Replace(goingRunSeed))
	}
	refused := func(t *testing.T, what, code, constraint, statement string) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.ConstraintName != constraint {
			t.Errorf("%s: %v, want %s to refuse it (SQLSTATE %s)", what, err, constraint, code)
		}
	}

	t.Run("old registration leaves shape unknown before and after migrate", func(t *testing.T) {
		exec(t, "register an older process after the migration", register, after)
		for _, instance := range []string{before, after} {
			var shapeless bool
			if err := db.Pool.QueryRow(ctx, `select going_run_shape is null from server_processes where instance = $1::uuid`, instance).Scan(&shapeless); err != nil || !shapeless {
				t.Errorf("process %s shape is null = %t (%v), want true", instance, shapeless, err)
			}
		}
	})

	t.Run("a run's child rows and follow-up are deleted with it", func(t *testing.T) {
		const run, followUp = "00000000-0000-4000-8000-0000000000c1", "00000000-0000-4000-8000-0000000000c2"
		seed(t, run, followUp)
		exec(t, "delete the run", `delete from going_runs where id = $1::uuid`, run)
		for _, table := range []string{"going_runs", "going_run_steps", "going_run_events", "going_run_grants"} {
			column := "run_id"
			if table == "going_runs" {
				column = "id"
			}
			var left int
			if err := db.Pool.QueryRow(ctx, `select count(*) from `+table+` where `+column+` in ($1::uuid, $2::uuid)`, run, followUp).Scan(&left); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if left != 0 {
				t.Errorf("%s holds %d rows of the deleted run and its follow-up, want none", table, left)
			}
		}
	})

	t.Run("invalid values are refused", func(t *testing.T) {
		const run = "00000000-0000-4000-8000-0000000000e1"
		seed(t, run, "00000000-0000-4000-8000-0000000000e2")
		of := "where run_id = '" + run + "'"
		for _, refusal := range []struct{ what, code, constraint, statement string }{
			{"a run's state paused", pgerrcode.CheckViolation, "going_runs_state_check", `update going_runs set state = 'paused' where id = '` + run + `'`},
			{"a run's level max", pgerrcode.CheckViolation, "going_runs_level_check", `update going_runs set level = 'max' where id = '` + run + `'`},
			{"a run's mode auto", pgerrcode.CheckViolation, "going_runs_mode_check", `update going_runs set mode = 'auto' where id = '` + run + `'`},
			{"a grant of kind cookie", pgerrcode.CheckViolation, "going_run_grants_kind_check", `update going_run_grants set kind = 'cookie' ` + of},
			{"a grant of a token no row holds", pgerrcode.ForeignKeyViolation, "going_run_grants_token_id_fkey", `update going_run_grants set kind = 'token', token_id = gen_random_uuid() ` + of},
			{"an event of sequence 0", pgerrcode.CheckViolation, "going_run_events_sequence_check", `update going_run_events set sequence = 0 ` + of},
		} {
			refused(t, refusal.what, refusal.code, refusal.constraint, refusal.statement)
		}
	})

	t.Run("a grant names a credential without storing it", func(t *testing.T) {
		rows, err := db.Pool.Query(ctx, `
			select column_name from information_schema.columns
			where table_schema = current_schema() and table_name = 'going_run_grants'
			order by ordinal_position`)
		if err != nil {
			t.Fatalf("read the grant's columns: %v", err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the grant's columns: %v", err)
		}
		want := []string{"run_id", "kind", "login", "generation", "expires_at", "token_id", "granted_at"}
		if !slices.Equal(columns, want) {
			t.Errorf("going_run_grants columns = %v, want exactly %v", columns, want)
		}
	})
}

// The only existing-table locks above AccessShare are for the grant foreign key and the
// registration column. The latter must not rewrite the registry while it is locked.
func TestGoingRunMigrationLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, goingRunTablesVersion-1)
	var existing []uint32
	var before uint32
	if err := db.Pool.QueryRow(ctx, `
		select array(select oid from pg_class where relnamespace = current_schema()::regnamespace
			and relkind in ('r', 'p', 'v')), pg_relation_filenode('server_processes')`).Scan(&existing, &before); err != nil {
		t.Fatalf("read existing relations: %v", err)
	}
	if len(existing) == 0 || before == 0 {
		t.Fatalf("no existing tables or registry filenode: %d relations, filenode %d", len(existing), before)
	}
	body, err := migrationFiles.ReadFile(fmt.Sprintf("migrations/%d_going_run_tables.up.sql", goingRunTablesVersion))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	readLocks := func() []string {
		t.Helper()
		rows, err := tx.Query(ctx, `
			select c.relname || ':' || l.mode from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = pg_backend_pid() and l.database = (select oid from pg_database where datname = current_database())
			  and l.locktype = 'relation' and l.granted and l.mode <> 'AccessShareLock'
			  and l.relation = any($1::oid[])
			order by c.relname, l.mode`, existing)
		if err != nil {
			t.Fatalf("read run migration locks: %v", err)
		}
		locks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read run migration locks: %v", err)
		}
		return locks
	}
	control, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open the control lock's savepoint: %v", err)
	}
	if _, err := control.Exec(ctx, `lock table only issues in access exclusive mode`); err != nil {
		t.Fatalf("plant a lock on an unrelated table: %v", err)
	}
	if got, want := readLocks(), []string{"issues:AccessExclusiveLock"}; !slices.Equal(got, want) {
		t.Fatalf("lock control = %v, want %v", got, want)
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatalf("remove the control lock: %v", err)
	}
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply run migration: %v", err)
	}
	want := []string{"agent_tokens:ShareRowExclusiveLock", "server_processes:AccessExclusiveLock"}
	if locks := readLocks(); !slices.Equal(locks, want) {
		t.Errorf("run migration existing-table locks = %v, want %v", locks, want)
	}
	var after uint32
	if err := tx.QueryRow(ctx, `select pg_relation_filenode('server_processes')`).Scan(&after); err != nil || after != before {
		t.Errorf("run migration changed registry filenode %d to %d (%v)", before, after, err)
	}
}
