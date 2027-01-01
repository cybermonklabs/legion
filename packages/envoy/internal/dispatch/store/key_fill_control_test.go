//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
)

const keyFillControlVersion = 20261229080302

func requireKeyFillPaused(t *testing.T, database *Store, when string, want bool) {
	t.Helper()
	var paused bool
	if err := database.Pool.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || paused != want {
		t.Errorf("%s, key_fill_control.paused = %t (%v), want %t", when, paused, err, want)
	}
}

func TestTheMigrationPausesTheKeyFillWhereADatabaseHoldsRows(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		table  string
		values map[string]any
	}{
		"no row":    {},
		"a project": {"projects", map[string]any{"key": "ALPHA"}},
		"an issue":  {"issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"}},
		"an event":  {"events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "user", "id": "carol"}}},
		"a session": {"agent_sessions", map[string]any{"id": "held"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, keyFillControlVersion)
			database := openMigratedTestStore(t, before)
			if row.table != "" {
				plant(t, database, row.table, row.values)
			}
			migrateAbove(t, database, before, latestVersion)
			requireKeyFillPaused(t, database, "after the migration over a database with "+name, row.table != "")
		})
	}
}

func TestANewDatabaseHoldsOnlyRowsThatLeaveTheKeyFillRunning(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var held, watched bool
	var nodes int
	var goOn int
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from projects) or exists (select from issues)
		or exists (select from events) or exists (select from agent_sessions), (select count(*) from graph_nodes),
		(select num_nonnulls(watched_until, first_started_at, size_at_first_start, graph_tuples_paused_at) <> 0 from key_fill_control),
		(select go_on from key_fill_control)`).Scan(&held, &nodes, &watched, &goOn); err != nil {
		t.Fatal(err)
	}
	if held || nodes == 0 || watched {
		t.Errorf("a new database holds a row of projects, issues, events or agent_sessions: %t, %d rows of graph_nodes, and a watch of the key fill: %t; want none, the migrations' own and none", held, nodes, watched)
	}
	if goOn != 0 {
		t.Errorf("a new database has consumed resume number %d, want 0", goOn)
	}
	requireKeyFillPaused(t, database, "on a new database", false)
}

func TestAnotherMigrateKeepsWhatTheOperatorChose(t *testing.T) {
	t.Parallel()
	for name, paused := range map[string]bool{"paused": true, "running": false} {
		t.Run(name, func(t *testing.T) {
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			changeRow(t, database, `update key_fill_control set paused = $1, go_on = 7`, paused)
			if err := database.Migrate(t.Context()); err != nil {
				t.Fatalf("migrate again: %v", err)
			}
			requireKeyFillPaused(t, database, "after another migrate run", paused)
			var goOn int
			if err := database.Pool.QueryRow(t.Context(), `select go_on from key_fill_control`).Scan(&goOn); err != nil || goOn != 7 {
				t.Errorf("after another migrate run, consumed resume number = %d (%v), want 7", goOn, err)
			}
		})
	}
}

func TestKeyFillsAreNotDoneWhilePausedOrWithAStepLeftOrWithoutTheirControl(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	for _, step := range []struct {
		change string
		want   bool
		gone   bool
	}{
		{change: `update key_fill_control set paused = true`},
		{change: `update key_fill_control set paused = false`, want: true},
		{change: `update key_fill_control set watched_until = now() - interval '1 second'`, want: true},
		{change: `insert into key_fills (table_name) values ('a_later_step')`},
		{change: `update key_fills set done_at = now() where table_name = 'a_later_step'`, want: true},
		{change: `delete from key_fill_control`},
		{change: `drop table key_fill_control`, gone: true},
	} {
		changeRow(t, database, step.change)
		done, err := database.KeyFillsDone(t.Context())
		if done != step.want || errors.Is(err, ErrKeyFillsGone) != step.gone || (err != nil) != step.gone {
			t.Errorf("after %s KeyFillsDone answers %t (%v), want %t and an unreadable control %t", step.change, done, err, step.want, step.gone)
		}
	}
}

func TestABackgroundBatchIsPacedWhetherOrNotItFailed(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{"committed": nil, "failed": errors.New("the batch failed")} {
		t.Run(name, func(t *testing.T) {
			database := openTestStore(t)
			changeRow(t, database, `create table paced_batch (body text)`)
			clock := clocktest.New(time.Unix(0, 0))
			clock.MoveAtEachArm(t)
			var measured time.Duration
			var walBytes int64
			around := database.pausedAndPaced(clock, func(_ float64, _ int64, elapsed time.Duration, written int64) time.Duration {
				measured, walBytes = elapsed, written
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `lock table paced_batch in access exclusive mode nowait`)
					return err
				}); err != nil {
					t.Errorf("the wait is asked for while a batch still holds its table: %v", err)
				}
				return 7 * time.Second
			})
			done, err := around(t.Context(), func() (bool, error) {
				err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					clock.Advance(2 * time.Second)
					if _, err := tx.Exec(t.Context(), `insert into paced_batch select repeat('x', 1000) from generate_series(1, 100)`); err != nil {
						return err
					}
					return failure
				})
				return failure == nil, err
			})
			if done != (failure == nil) || !errors.Is(err, failure) {
				t.Errorf("the paced batch answers done=%t (%v), want its own answer %t (%v)", done, err, failure == nil, failure)
			}
			if measured != 2*time.Second || walBytes < 100_000 {
				t.Errorf("the wait is asked for with %s and %d bytes of write-ahead log, want 2s and at least the 100000 bytes the batch stored", measured, walBytes)
			}
			if passed := clock.Now().Sub(time.Unix(0, 0)); passed != 9*time.Second {
				t.Errorf("the batch and its wait take %s, want 2s and then 7s", passed)
			}
		})
	}
}

func TestNoRequestReadsOrChangesThePauseOfTheKeyFill(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, asksAsStepTwo)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	ctx := WithViewer(t.Context(), Viewer{Person: "dave", Open: true})
	for _, statement := range []string{
		`select paused from public.key_fill_control`,
		`insert into public.key_fill_control (paused) values (false)`,
		`update public.key_fill_control set paused = false`,
		`delete from public.key_fill_control`,
	} {
		if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s in a request: %v, want SQLSTATE 42501", statement, err)
		}
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var owner, granted int
	if err := tx.QueryRow(t.Context(), `select count(*) from public.key_fill_control`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `grant select on public.key_fill_control to dispatch_app; set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select count(*) from public.key_fill_control`).Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if owner != 1 || granted != 0 {
		t.Errorf("the owner reads %d rows, and a request role with a grant %d; want 1, 0", owner, granted)
	}
}

func TestTheKeyFillHasOnePause(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ statement, state string }{
		{`insert into key_fill_control (paused) values (true)`, pgerrcode.UniqueViolation},
		{`insert into key_fill_control (singleton, paused) values (false, true)`, pgerrcode.CheckViolation},
		{`update key_fill_control set paused = null`, pgerrcode.NotNullViolation},
		{`update key_fill_control set go_on = null`, pgerrcode.NotNullViolation},
	} {
		if _, err := database.Pool.Exec(t.Context(), row.statement); !ReadSQLState(err).Is(row.state) {
			t.Errorf("%s: %v, want SQLSTATE %s", row.statement, err, row.state)
		}
	}
}

func TestTheKeyFillTakesOnlyAPaceInBounds(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ pace, state string }{
		{`duty = 0`, pgerrcode.CheckViolation},
		{`duty = 0.0009`, pgerrcode.CheckViolation},
		{`duty = 1.5`, pgerrcode.CheckViolation},
		{`duty = 'NaN'`, pgerrcode.CheckViolation},
		{`duty = null`, pgerrcode.NotNullViolation},
		{`wal_bytes_per_second = 0`, pgerrcode.CheckViolation},
		{`wal_bytes_per_second = null`, pgerrcode.NotNullViolation},
	} {
		if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set `+row.pace); !ReadSQLState(err).Is(row.state) {
			t.Errorf("a pace of %s: %v, want SQLSTATE %s", row.pace, err, row.state)
		}
	}
	for _, pace := range []string{`duty = 0.001, wal_bytes_per_second = 1`, `duty = 1`} {
		if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set `+pace); err != nil {
			t.Errorf("a pace of %s: %v, want it taken", pace, err)
		}
	}
}
