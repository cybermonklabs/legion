package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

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
	db := openTestStore(t)
	exec := func(t *testing.T, what, statement string, arguments ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// The preceding build uses owner-lock protocol 1 but does not register a run shape.
	const register = `insert into server_processes (instance, signing_keys, owner_lock_protocol, schema_version) values ($1::uuid, '{fingerprint}', 1, 25)`
	const instance = "00000000-0000-4000-8000-0000000000b2"

	seed := func(t *testing.T, run, followUp string) {
		t.Helper()
		facts.Exec(t, db.Pool, strings.NewReplacer(":follow_up", followUp, ":run", run).Replace(goingRunSeed))
	}
	refused := func(t *testing.T, what, code, constraint, statement string) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, statement)
		if state := ReadSQLState(err); !state.Is(code) || state.PgError().ConstraintName != constraint {
			t.Errorf("%s: %v, want %s to refuse it (SQLSTATE %s)", what, err, constraint, code)
		}
	}

	t.Run("old registration leaves shape unknown", func(t *testing.T) {
		exec(t, "register an older process", register, instance)
		var shapeless bool
		if err := db.Pool.QueryRow(ctx, `select going_run_shape is null from server_processes where instance = $1::uuid`, instance).Scan(&shapeless); err != nil || !shapeless {
			t.Errorf("process %s shape is null = %t (%v), want true", instance, shapeless, err)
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
