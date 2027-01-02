package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const requestKeyRefusalDetail = "request key test refused its row"

type requestKeyRefusalTrace struct{ seen atomic.Bool }

func (*requestKeyRefusalTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (trace *requestKeyRefusalTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if requestKeyRefused(query.Err) {
		trace.seen.Store(true)
	}
}

func requestKeyRefused(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == pgerrcode.QueryCanceled && pg.Detail == requestKeyRefusalDetail
}

func TestOneBatchAtATimeLeavesARestAndNoneRunsBesideAMigration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	try := func(by string) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		return takeBatchTurn(ctx, tx, by)
	}
	require := func(when, by string, want error) {
		t.Helper()
		if err := try(by); !errors.Is(err, want) {
			t.Errorf("%s, the batch of %s is answered %v, want %v", when, by, err, want)
		}
	}

	batch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Rollback(ctx)
	if err := takeBatchTurn(ctx, batch, database.keyFillTurn()); err != nil {
		t.Fatal(err)
	}
	require("beside an open batch", "a worker", errOthersTurn)
	if _, err := batch.Exec(ctx, `select pg_sleep(3)`); err != nil {
		t.Fatal(err)
	}
	if err := endBatchTurn(ctx, batch, database.keyFillTurn(), walkedBlocks{}); err != nil {
		t.Fatal(err)
	}
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	require("in the rest after it", "a worker", errOthersTurn)
	require("in its own rest, which it sleeps through itself", database.keyFillTurn(), nil)
	testwait.Until(t, "the rest after the batch to end", func() (error, bool) {
		err := try("a worker")
		return err, err == nil
	})

	runner, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Release()
	if err := database.pollSessionKey(ctx, runner.Conn(), advisorystore.LockMigration(), migrationLockKey, migrationLockName); err != nil {
		t.Fatal(err)
	}
	require("while a migration runs", "a worker", errMigrationRuns)
	if _, err := runner.Exec(ctx, `select pg_advisory_unlock($1)`, migrationLockKey); err != nil {
		t.Fatal(err)
	}
	require("after the migration", "a worker", nil)
}

// TestTheKeyFillNamesARowThatItPassesOverUntilTheRowIsFilled: whoever watches the fill reads what holds it from
// key_fill_control, also after the batches of other tables and a migration.
//
// The line stays there through batches of other tables, migrations and restarts, and goes once the fill has got through
// the row's whole block. A table that the fill leaves out for another reason, such as a deadlock, has no line there: the
// job's log names it.
func TestTheKeyFillNamesARowThatItPassesOverUntilTheRowIsFilled(t *testing.T) {
	t.Parallel()
	const refused, independent = "9d000000-0000-4000-8000-000000000002", "issue_folds"
	for _, passed := range []struct {
		name, table, step, row, unfilled, refuse string
		stored                                   []string
	}{
		{
			name: "a row that its own batch cannot fill", table: "handoffs", row: refused, refuse: "old.id = '" + refused + "'",
			unfilled: RowSecurityClasses.unfilledRow("handoffs", "t"),
			stored:   []string{`insert into handoffs (id, issue_key, phase, version, author, body) values ('` + refused + `', 'KEYCASE-1', 'first', 1, '{"kind":"user","id":"carol"}', '{}')`},
		},
		{
			name: "a reply that takes the keys of a row that is filled", table: "comments", row: refused, refuse: "old.id = '" + refused + "'",
			unfilled: RowSecurityClasses.unfilledRow("comments", "t"),
			stored: []string{
				`insert into comments (id, direct_session_id, author, body, reply_to) values ('` + refused + `', 'reader', '{"kind":"user","id":"erin"}', 'reply', '` + manySource + `')`,
				`insert into comments (id, direct_session_id, author, body) values ('` + manySource + `', 'reader', '{"kind":"user","id":"carol"}', 'words')`,
			},
		},
		{
			name: "a session that its entries place", table: "agent_sessions", step: "agent_sessions_projects", row: "quiet",
			refuse: "old.project_key is null and new.project_key is not null", unfilled: "t.project_key is null",
			stored: []string{
				`insert into agent_sessions (id, target_project_keys) values ('quiet', '{SEEDA}')`,
				`insert into events (seq, type, actor, payload, notify) values (0, 'issue.updated', '{"kind":"session","id":"quiet","project":"SEEDA"}', '{}', false)`,
			},
		},
	} {
		t.Run(passed.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			clock := fillClock(t, database)
			seedContentProjects(t, database)
			changeRow(t, database, `grant select (id) on `+passed.table+` to dispatch_reader`)
			changeRow(t, database, `set session_replication_role = replica; `+strings.Join(passed.stored, "; ")+`; reset session_replication_role`)
			changeRow(t, database, `create function refuse_row() returns trigger language plpgsql as $$
				begin
					raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
				end $$;
				create trigger refuse_row after update on `+passed.table+` for each row when (`+passed.refuse+`) execute function refuse_row()`)
			read := func() (waitsFor []string, unfilled bool) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select coalesce(string_to_array(waits_for, E'\n'), '{}'),
					(select `+passed.unfilled+` from `+passed.table+` t where t.id::text = $1) from key_fill_control`, passed.row).Scan(&waitsFor, &unfilled); err != nil {
					t.Fatal(err)
				}
				return waitsFor, unfilled
			}
			passedOver := false
			paced := database.inTurn(clock, database.pausedAndPaced(clock, func(float64, int64, time.Duration, int64) time.Duration { return 0 }))
			around := func(ctx context.Context, batch func() (bool, error)) (bool, error) {
				done, err := paced(ctx, batch)
				if waitsFor, unfilled := read(); passedOver && unfilled && len(waitsFor) == 0 {
					t.Error("a batch leaves key_fill_control.waits_for empty while the row that the fill passed over is not filled")
				}
				return done, err
			}
			fill := func() error {
				fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool {
					return fill.table != independent && (fill.table != passed.table || fill.progress != passed.step)
				})
				return database.fillKeys(ctx, discardLog, RowSecurityClasses, inBackground(fills, database.keyFillTurn(), around))
			}

			if err := fill(); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the fill answers %v, want the cancellation of the row that is refused", err)
			}
			if record := readKeyFill(t, database, independent); !record.done {
				t.Fatalf("the fill of %s, which takes no keys from %s, is %+v, want done", independent, passed.table, record)
			}
			first, _ := read()
			if len(first) != 1 || !strings.Contains(first[0], passed.table) || !strings.Contains(first[0], passed.row) {
				t.Fatalf("after the fill passed over a row it waits for %q, want one line that names %s and %s", first, passed.table, passed.row)
			}
			passedOver = true

			if _, err := database.awaitTurn(ctx, clock, errMigrationRuns); err != nil {
				t.Fatal(err)
			}
			if waitsFor, _ := read(); !slices.Equal(waitsFor, []string{"a migration", first[0]}) {
				t.Errorf("beside a migration the fill waits for %q, want the migration and the row", waitsFor)
			}
			if err := fill(); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the second try answers %v, want the cancellation of the row that is refused", err)
			}
			if waitsFor, _ := read(); !slices.Equal(waitsFor, first) {
				t.Errorf("after its second try the fill waits for %q, want the row once: %q", waitsFor, first)
			}

			changeRow(t, database, `drop trigger refuse_row on `+passed.table)
			if err := fill(); err != nil {
				t.Fatalf("the fill of a row that is refused no more: %v", err)
			}
			if waitsFor, unfilled := read(); unfilled || len(waitsFor) != 0 {
				t.Errorf("at its end the fill waits for %q, and the row is unfilled: %t; want neither", waitsFor, unfilled)
			}
		})
	}
}

// TestTheKeyFillNamesNoReplayKeyOfARowThatItPassesOver: whoever has a replay key repeats another caller's request with it, and
// dispatch_reader reads what the fill waits for.
func TestTheKeyFillNamesNoReplayKeyOfARowThatItPassesOver(t *testing.T) {
	t.Parallel()
	const replayKey = "the-replay-key-of-carol"
	const request = `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('carol', '` + replayKey + `', 'digest', 'POST', '/api/v2/messages')`
	for _, passed := range []struct{ table, stored, named string }{
		{"request_keys", request, `(0,1) {"login": "carol"}`},
		{"request_key_steps", request + `; insert into request_key_steps (login, idempotency_key, entry) values ('carol', '` + replayKey + `', '{"key":"KEYCASE-1","step":"a step"}')`,
			`(0,1) {"id": 1, "login": "carol"}`},
	} {
		t.Run(passed.table, func(t *testing.T) {
			t.Parallel()
			trace := &requestKeyRefusalTrace{}
			database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = trace
			})
			seedContentProjects(t, database)
			clock := fillClock(t, database)
			changeRow(t, database, `set session_replication_role = replica; `+passed.stored+`; reset session_replication_role`)
			changeRow(t, database, `create function refuse_row() returns trigger language plpgsql as $$
				begin
					raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled', detail = `+QuoteLiteral(requestKeyRefusalDetail)+`;
				end $$;
				create trigger refuse_row after update on `+passed.table+` for each row execute function refuse_row()`)
			paced := database.inTurn(clock, database.pausedAndPaced(clock, func(float64, int64, time.Duration, int64) time.Duration { return 0 }))
			fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != passed.table })
			trace.seen.Store(false)
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, inBackground(fills, database.keyFillTurn(), paced))
			if !trace.seen.Load() {
				t.Fatalf("the fill answers %v without executing the row's refusal trigger", err)
			}
			var timeout *pgconn.PgError
			if !requestKeyRefused(err) && !(errors.As(err, &timeout) && timeout.Code == TransactionTimeout && timeout.Severity == "FATAL") {
				t.Fatalf("the fill answers %v, want the row's refusal or a transaction timeout after refusal", err)
			}
			var waitsFor string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(waits_for, '') from key_fill_control`).Scan(&waitsFor); err != nil {
				t.Fatal(err)
			}
			for where, text := range map[string]string{"key_fill_control.waits_for": waitsFor, "the error for the log": err.Error()} {
				if !strings.Contains(text, passed.named) || strings.Contains(text, replayKey) {
					t.Errorf("%s says %q, want the row as %s and no replay key", where, text, passed.named)
				}
			}
		})
	}
}

func TestTheKeyFillNamesNoRowOfATableThatItCannotReach(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	changeRow(t, database, `set session_replication_role = replica;
		insert into handoffs (issue_key, phase, version, author, body) values ('KEYCASE-1', 'first', 1, '{"kind":"user","id":"carol"}', '{}');
		reset session_replication_role`)
	filled := false
	err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "handoffs", turn: database.keyFillTurn(),
		around: func(_ context.Context, batch func() (bool, error)) (bool, error) {
			if filled {
				return false, &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}
			}
			done, err := batch()
			filled = readKeyFill(t, database, "handoffs").filled != 0
			return done, err
		}}})
	if !filled || !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("the fill answers %v, want the lock that it did not get after it filled the row", err)
	}
	if strings.Contains(err.Error(), "(0,") {
		t.Errorf("the fill answers %v, and the row that it names is filled", err)
	}
	contentWant(t, database, `select coalesce(waits_for, 'nothing') from key_fill_control`, "nothing")
}

func TestAPauseIsAtLeastAThirdOfItsBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `update key_fill_control set duty = 1`)
	start := time.Unix(0, 0)
	clock := clocktest.New(start)
	clock.MoveAtEachArm(t)
	around := database.pausedAndPaced(clock, func(float64, int64, time.Duration, int64) time.Duration { return 0 })
	if _, err := around(t.Context(), func() (bool, error) {
		clock.Advance(3 * time.Second)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if passed := clock.Now().Sub(start); passed != 4*time.Second {
		t.Errorf("a batch of 3s and its pause take %s at full pace, want 4s", passed)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `select pg_sleep(0.3)`); err != nil {
			return err
		}
		if err := endBatchTurn(t.Context(), tx, database.keyFillTurn(), walkedBlocks{}); err != nil {
			return err
		}
		var third bool
		if err := tx.QueryRow(t.Context(), `select rest_until between transaction_timestamp() + interval '0.4 seconds'
			and clock_timestamp() + (clock_timestamp() - transaction_timestamp()) / 2 from key_fill_control`).Scan(&third); err != nil {
			return err
		}
		if !third {
			t.Error("at full pace a batch of 0.3s leaves a rest of less than a third or more than half of its time")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestASessionTupleStepGivesWayToAMigrationOnlyInItsTurn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	changeRow(t, database, `insert into agent_sessions (id) values ('turned')`)
	runner, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Release()
	if err := database.pollSessionKey(ctx, runner.Conn(), advisorystore.LockMigration(), migrationLockKey, migrationLockName); err != nil {
		t.Fatal(err)
	}
	if _, err := database.stepSessionTuples(ctx, "turned", database.sessionTuplesTurn()); !errors.Is(err, errMigrationRuns) {
		t.Errorf("beside a migration a step in turn is answered %v, want %v", err, errMigrationRuns)
	}
	if _, err := database.StepSessionTuples(ctx, "turned"); err != nil {
		t.Errorf("beside a migration a step out of turn is answered %v, want none of its waits", err)
	}
}

const manySource = "9d000000-0000-4000-8000-000000000001"
