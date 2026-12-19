package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMigrationSavepointWritesAreRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, operation, function string }{
		{"append", accountingAppend("accounting#0000", 1), "graph_tx_append_tuples"},
		{"lock", accountingLock(accountingKeys(1, 1)), "graph_tx_lock_nodes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := accountingOpenHeads("accounting#0000") + "savepoint attempted_write;" + row.operation + "release savepoint attempted_write;" + accountingFinish
			accountingRun(t, accountingStore(t), body, "GX004", row.function)
		})
		t.Run(row.name+"_rolled_back_before_close", func(t *testing.T) {
			// The inner block is a real subtransaction. Its handler rolls back
			// the refused attempt, including its setting changes, but not its
			// heap-write counters. The outer close must reconcile that residue.
			body := accountingOpenHeads("accounting#0000") + fmt.Sprintf(`do $attempt$ begin
				begin %s exception when sqlstate 'GX004' then null; end;
			end $attempt$;`, strings.ReplaceAll(row.operation, "select graph_tx_", "perform graph_tx_")) + accountingFinish
			accountingRun(t, accountingStore(t), body, "GX011", "graph_tx_close")
		})
	}
	t.Run("raw_savepoint_rollback_keeps_tuple_effect", func(t *testing.T) {
		body := accountingOpenHeads("accounting#0000") + "savepoint raw_attempt;" + accountingRawTuple(accountingOwnWho(), "0", "accounting#0000") + "rollback to savepoint raw_attempt; release savepoint raw_attempt;" + accountingFinish
		accountingRun(t, accountingStore(t), body, "GX011", "graph_tx_close")
	})
}

func TestMigrationRefusesWhenCountingIsOff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, body, function string }{
		{"before_open", "set local track_counts = off;" + accountingOpenHeads("accounting#0000") + accountingFinish, "graph_tx_open"},
		{"before_lock", accountingOpenHeads("accounting#0000") + "set local track_counts = off;" + accountingLock(accountingKeys(1, 1)) + accountingFinish, "graph_tx_lock_nodes"},
		{"before_append", accountingOpenHeads("accounting#0000") + "set local track_counts = off;" + accountingAppend("accounting#0000", 1) + accountingFinish, "graph_tx_append_tuples"},
		{"before_close", accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 1) + "set local track_counts = off;" + accountingFinish, "graph_tx_close"},
	} {
		t.Run(row.name, func(t *testing.T) {
			// A 42501 is a missing server prerequisite, not a semantic negative.
			// accountingRun requires GX011 and never skips this row.
			accountingRun(t, accountingStore(t), row.body, "GX011", row.function)
		})
	}
	t.Run("append_canary_counting_stops_during_insert", func(t *testing.T) {
		db := accountingStore(t)
		if _, err := db.Pool.Exec(t.Context(), `create function accounting_stop_counts() returns trigger language plpgsql as $body$
			begin perform set_config('track_counts', 'off', true); return new; end $body$;
			create trigger accounting_stop_counts after insert on graph_tuples for each row execute function accounting_stop_counts()`); err != nil {
			t.Fatal(err)
		}
		body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 2) + accountingFinish
		accountingRun(t, db, body, "GX011", "graph_tx_append_tuples")
	})
}

func TestMigrationRefusesCountersBelowTheirInsertedFloors(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"graph_tuples", "graph_node_heads"} {
		t.Run(table, func(t *testing.T) {
			db := accountingStore(t)
			accountingRequireFloors(t, db)
			// The static reader forbids these statements in a migration. Here
			// they establish a positive floor and then lower the actual counter,
			// to isolate the runtime reset check from the list/count checks.
			body := accountingRawTuple("'{}'", "0", "before-open")
			body += `insert into graph_node_heads (kind, id) values ('person', 'before-open');
				update graph_node_heads set locked_xid = pg_current_xact_id() where kind = 'person' and id = 'before-open';`
			body += accountingOpenHeads("accounting#0000") + "truncate " + table + ";" + accountingFinish
			accountingRun(t, db, body, "GX011", "graph_tx_close")
		})
	}
}

func TestOrdinaryGraphWritersPayNoMigrationAccounting(t *testing.T) {
	t.Parallel()
	t.Run("null_floors_large_lazy_lock_and_Go_bulk", func(t *testing.T) {
		db := accountingStore(t)
		accountingRequireFloors(t, db)
		ctx := t.Context()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `set local track_counts = off;
			select graph_tx_open('{"kind":"service","service":"ordinary-accounting-control"}', '{ordinary}', '{exclusive}', '{}', '{}')`); err != nil {
			t.Fatal(err)
		}
		var floorsNull bool
		if err := tx.QueryRow(ctx, `select tuples_inserted_floor is null and heads_updated_floor is null and protocol = 0 and discovery = 'scan'
			from graph_transactions where id = current_setting('dispatch.graph_transaction')::uuid`).Scan(&floorsNull); err != nil || !floorsNull {
			t.Fatalf("ordinary identity has migration floors or changed protocol: null floors/protocol 0/scan=%v: %v", floorsNull, err)
		}
		ids := accountingKeys(0, 1001)
		for i := range ids {
			ids[i] = strings.Replace(ids[i], "accounting", "ordinary", 1)
		}
		if _, err := tx.Exec(ctx, `select graph_tx_lock_nodes($1::text[], $2::text[])`, slices.Repeat([]string{"block"}, 1001), ids); err != nil {
			t.Fatalf("ordinary 1001-node lazy lock: %v", err)
		}
		// Use the existing Go write-phase API, not migration append (which is
		// intentionally migration-only). graphstore imports store, so importing
		// graphstore here would make a test-package cycle.
		batch := NewWriteBatch(ctx)
		batch.Queue("ordinary 3000-tuple bulk write", `insert into graph_tuples
			(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'block', 'ordinary#0000', 'title', 'value', value, now(), '{"kind":"service","id":"ordinary-accounting-control"}', 0
			from unnest($1::text[]) as v(value)`, accountingKeys(0, 3000))
		if err := batch.Send(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, accountingFinish); err != nil {
			t.Fatalf("ordinary close with counting off: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var tuples, heads int
		if err := db.Pool.QueryRow(ctx, `select
			(select count(*) from graph_tuples where from_id = 'ordinary#0000'),
			(select count(*) from graph_node_heads where id like 'ordinary#%')`).Scan(&tuples, &heads); err != nil || tuples != 3000 || heads != 1001 {
			t.Fatalf("ordinary committed tuples=%d heads=%d: %v; want 3000, 1001", tuples, heads, err)
		}
	})
	t.Run("lock_identity_one_primary_key_probe", func(t *testing.T) {
		db := accountingStore(t)
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `select graph_tx_open('{"kind":"service","service":"ordinary-probe"}', '{}', '{}', '{}', '{}')`); err != nil {
			t.Fatal(err)
		}
		const query = `select pg_stat_get_xact_numscans('graph_transactions_pkey'::regclass),
			pg_stat_get_xact_tuples_fetched('graph_transactions_pkey'::regclass),
			pg_stat_get_xact_numscans('graph_transactions'::regclass),
			pg_stat_get_xact_tuples_returned('graph_transactions_pkey'::regclass),
			pg_stat_get_xact_tuples_fetched('graph_transactions'::regclass)`
		var before, after [5]int64
		if err := tx.QueryRow(t.Context(), query).Scan(&before[0], &before[1], &before[2], &before[3], &before[4]); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `select graph_tx_lock_nodes('{}', '{}')`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), query).Scan(&after[0], &after[1], &after[2], &after[3], &after[4]); err != nil {
			t.Fatal(err)
		}
		t.Logf("SQL: %s\nPostgreSQL (PK scans, PK heap fetches, table seq scans, PK entries, table bitmap fetches) before=%v after=%v", query, before, after)
		var delta [5]int64
		for i := range delta {
			delta[i] = after[i] - before[i]
		}
		want := [5]int64{1, 1, 0, 1, 0}
		if delta != want {
			t.Fatalf("ordinary lock identity probes: before=%v after=%v delta=%v; want %v (one PK probe/entry/fetch, no sequential or bitmap heap scan)", before, after, delta, want)
		}
	})
	for _, operation := range []string{"lock", "close"} {
		t.Run("missing_identity_"+operation, func(t *testing.T) {
			db := accountingStore(t)
			body := `select graph_tx_open('{"kind":"service","service":"ordinary-missing"}', '{}', '{}', '{}', '{}');
				delete from graph_transactions where id = current_setting('dispatch.graph_transaction')::uuid;`
			function := "graph_tx_close"
			if operation == "lock" {
				body += `select graph_tx_lock_nodes('{}', '{}');`
				function = "graph_tx_lock_nodes"
			}
			accountingRun(t, db, body+accountingFinish, "P0002", function)
		})
	}
}

func accountingCheckFloors(ctx context.Context, conn *pgx.Conn, beforeT, beforeH, wantT, wantH int64) error {
	var floorT, floorH, deltaT, deltaH int64
	const query = `select tuples_inserted_floor, heads_updated_floor,
		pg_stat_get_xact_tuples_inserted('graph_tuples'::regclass) - tuples_inserted_floor,
		pg_stat_get_xact_tuples_updated('graph_node_heads'::regclass) - heads_updated_floor
		from graph_transactions where id = current_setting('dispatch.graph_transaction')::uuid`
	if err := conn.QueryRow(ctx, query).Scan(&floorT, &floorH, &deltaT, &deltaH); err != nil {
		return err
	}
	if floorT != beforeT || floorH != beforeH || deltaT != wantT || deltaH != wantH {
		return fmt.Errorf("INSERT-event floors=(%d,%d), pre-sample=(%d,%d), effects=(%d,%d), want=(%d,%d)", floorT, floorH, beforeT, beforeH, deltaT, deltaH, wantT, wantH)
	}
	return nil
}

func TestMigrationCarryOverDoesNotRefuse(t *testing.T) {
	t.Parallel()
	// PostgreSQL flushes a backend's pending counters, which are all the xact counters read, at
	// the first idle point a second or more after its last flush (pgstat_report_stat,
	// PGSTAT_MIN_INTERVAL). Each statement the runner sends outside a transaction is such an idle
	// point. So the prime runs in beforeMigrationTransaction, once the runner holds the key and
	// right before it begins the migration's transaction, after a forced flush: the prime's own end
	// is then the one idle point between that flush and the pre-sample, and how long the runner
	// took to get there does not decide whether the carry-over survives. A prime sent before
	// MigrateSet lost it to the runner's own preparation wherever that took a second: CI run
	// 50523431377 saw no carry-over in 26 minutes of attempts on arm64. The held-key row holds the
	// runner's preparation past that second on purpose.
	//
	// A forced flush with nothing pending returns before it records its time, so the statement
	// that forces it also scans graph_node_heads, which leaves that scan's count pending.
	for _, row := range []struct {
		name    string
		heldKey bool
	}{
		{"after_commit_same_connection", false},
		{"after_commit_same_connection_after_a_held_migration_key", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := accountingStore(t)
			accountingRequireFloors(t, db)
			ctx := t.Context()
			noCarry := errors.New("backend flushed the prior transaction before the runner sampled it")
			var beforeT, beforeH int64
			var backend uint32
			db.beforeMigrationTransaction = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				backend = conn.PgConn().PID()
				if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush(), count(*) from graph_node_heads`); err != nil {
					return err
				}
				_, err := conn.Exec(ctx, `begin;
					insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					select 'person', 'carried', 'title', 'value', i::text, now(), '{}', 0 from generate_series(1,900) i;
					insert into graph_node_heads (kind, id) select 'person', 'carried-' || i from generate_series(1,900) i on conflict do nothing;
					update graph_node_heads set locked_xid = pg_current_xact_id() where kind = 'person' and id like 'carried-%';
					commit;`)
				return err
			}
			db.beforeMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				if backend != conn.PgConn().PID() {
					return fmt.Errorf("carry-over changed backend: prime=%d runner=%d", backend, conn.PgConn().PID())
				}
				if err := conn.QueryRow(ctx, "select "+accountingTupleCounter+", "+accountingHeadCounter).Scan(&beforeT, &beforeH); err != nil {
					return err
				}
				if beforeT < 900 || beforeH < 900 {
					return noCarry
				}
				return accountingEvidence(t, ctx, conn, "observed committed carry-over")
			}
			db.afterMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				if err := accountingCheckFloors(ctx, conn, beforeT, beforeH, 100, 100); err != nil {
					return err
				}
				return accountingEvidence(t, ctx, conn, "100/100 migration after committed 900/900")
			}
			body := accountingOpenHeads(accountingKeys(0, 100)...) + accountingAppend("accounting#0000", 100) + accountingFinish
			set := accountingSet(t, body)
			// No wall-clock assertion: a prime that itself spans the flush interval is primed
			// again. Only an attempt whose pre-sample actually has carry-over counts.
			testwait.Until(t, "committed 900/900 carry-over on the runner's one connection", func() (string, bool) {
				released := make(chan error, 1)
				if row.heldKey {
					// Another session holds the migration key for two seconds, so the runner's
					// preparation polls for it past PostgreSQL's one-second flush interval.
					holder := connectForTest(t, ctx, db)
					if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, migrationLockKey); err != nil {
						t.Fatal(err)
					}
					go func() {
						_, err := holder.Exec(ctx, `select pg_sleep(2)`)
						if err == nil {
							_, err = holder.Exec(ctx, `select pg_advisory_unlock($1)`, migrationLockKey)
						}
						released <- err
					}()
				} else {
					released <- nil
				}
				err := db.MigrateSet(ctx, set)
				if heldErr := testwait.Receive(t, "the other session's release of the migration key", released); heldErr != nil {
					t.Fatalf("hold the migration key for two seconds: %v", heldErr)
				}
				if errors.Is(err, noCarry) {
					return fmt.Sprintf("pre-sample=(%d,%d)", beforeT, beforeH), false
				}
				if err != nil {
					t.Fatalf("migration after observed carry-over: %v", err)
				}
				return fmt.Sprintf("pre-sample=(%d,%d)", beforeT, beforeH), true
			})
		})
	}
	t.Run("runner_lock_timeout_retry_same_connection", func(t *testing.T) {
		db := accountingStore(t)
		accountingRequireFloors(t, db)
		observer := connectForTest(t, t.Context(), db)
		if _, err := observer.Exec(t.Context(), `create table accounting_retry_blocker (id integer primary key, value integer);
			insert into accounting_retry_blocker values (1, 0); create sequence accounting_attempt`); err != nil {
			t.Fatal(err)
		}
		first := accountingOpenHeads(accountingKeys(0, 900)...) + accountingAppend("accounting#0000", 900)
		second := accountingOpenHeads(accountingKeys(0, 100)...) + accountingAppend("accounting#0000", 100)
		first = strings.ReplaceAll(first, "select graph_tx_", "perform graph_tx_")
		second = strings.ReplaceAll(second, "select graph_tx_", "perform graph_tx_")
		body := fmt.Sprintf("do $attempt$ begin if nextval('accounting_attempt') = 1 then %s else %s end if; end $attempt$;", first, second)
		body += `update accounting_retry_blocker set value = value + 1 where id = 1;` + accountingFinish
		set := accountingSet(t, body)
		noCarry := errors.New("backend flushed the rolled-back attempt before its retry")
		testwait.Until(t, "a real lock-timeout retry with observed 900/900 carry-over", func() (string, bool) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fake := underLocking(db, shortLockTimeout)
			holder, err := observer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `update accounting_retry_blocker set value = value + 1 where id = 1`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `select setval('accounting_attempt', 1, false)`); err != nil {
				t.Fatal(err)
			}
			var attempts int
			var backend uint32
			var beforeT, beforeH int64
			started := make(chan uint32, 1)
			db.beforeMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				attempts++
				if backend != 0 && backend != conn.PgConn().PID() {
					return fmt.Errorf("retry changed backend: first=%d retry=%d", backend, conn.PgConn().PID())
				}
				backend = conn.PgConn().PID()
				if err := conn.QueryRow(ctx, "select "+accountingTupleCounter+", "+accountingHeadCounter).Scan(&beforeT, &beforeH); err != nil {
					return err
				}
				if attempts == 2 && (beforeT < 900 || beforeH < 900) {
					return noCarry
				}
				if attempts == 1 {
					started <- backend
				}
				return accountingEvidence(t, ctx, conn, fmt.Sprintf("retry attempt %d pre-sample", attempts))
			}
			db.afterMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				if err := accountingCheckFloors(ctx, conn, beforeT, beforeH, 100, 100); err != nil {
					return err
				}
				return accountingEvidence(t, ctx, conn, "successful retry effects")
			}
			returned := make(chan error, 1)
			go func() { returned <- db.MigrateSet(ctx, set) }()
			finished := false
			defer func() {
				cancel()
				_ = holder.Rollback(context.Background())
				if !finished {
					_ = testwait.Receive(t, "the retry runner to stop before another schedule or database teardown", returned)
				}
			}()
			pid := testwait.Receive(t, "the runner's first accounting attempt to start", started)
			// The fake pause is armed only after the real lock timeout rolled back
			// the attempt. Read the actual waiting backend whenever it is still queued.
			const lockQuery = `select exists (select from pg_locks where pid = $1 and not granted
				and $2::integer = any(pg_blocking_pids(pid)))`
			testwait.Until(t, "the accounting runner's rollback and retry pause", func() (bool, bool) {
				select {
				case err := <-returned:
					finished = true
					t.Fatalf("runner ended before its lock-timeout retry pause: %v", err)
				default:
				}
				var queued bool
				if err := observer.QueryRow(ctx, lockQuery, pid, observer.PgConn().PID()).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				t.Logf("SQL: %s pid=%d holder=%d PostgreSQL queued=%v", lockQuery, pid, observer.PgConn().PID(), queued)
				for _, armed := range fake.Armed() {
					if armed.Equal(fake.Now().Add(retryPause(1))) {
						return queued, true
					}
				}
				return queued, false
			})
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			fake.Advance(retryPause(1))
			err = testwait.Receive(t, "the accounting migration's real lock-timeout retry", returned)
			finished = true
			if attempts != 2 {
				t.Fatalf("runner made %d accounting attempts, want one rollback and one retry", attempts)
			}
			if errors.Is(err, noCarry) {
				// Scheduling may let the backend flush between attempts. Repeat
				// the schedule, never count an unobserved carry-over as a pass.
				return fmt.Sprintf("flushed pre-sample=(%d,%d)", beforeT, beforeH), false
			}
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("retry pre-sample=(%d,%d)", beforeT, beforeH), true
		})
	})
}
