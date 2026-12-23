package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The notices include each live server reading and its exact query for capture
// in the verbose test log before an .out fixture is recorded.
func accountingCounterNotice(label string) string {
	return "do $capture$ begin raise notice '%', " + QuoteLiteral(label+" SQL: "+accountingEvidenceQuery+" PostgreSQL: ") + " || (" + accountingEvidenceQuery + "); end $capture$;"
}

func TestTransactionEffectCounterSemanticsOnTheServerUnderTest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, body string }{
		{"protocol_insert_and_head_shapes", accountingSaveCounters("start") + accountingOpenHeads("accounting#0000") +
			accountingAppend("accounting#0000", 3) + accountingLock(accountingKeys(1, 1)) + accountingSaveCounters("held") + accountingLock(accountingKeys(0, 2)) +
			accountingAssert(accountingCountersEqual("held"), "held head re-request changed the counters") +
			accountingAssert(accountingTupleCounter+" - (current_setting('accounting.start')::jsonb->>0)::bigint = 3", "protocol append counter is not the three inserted tuples") +
			accountingAssert(accountingHeadCounter+" - (current_setting('accounting.start')::jsonb->>1)::bigint = 2", "open plus lazy lock did not count exactly two head updates") + accountingFinish},
		{"rolled_back_savepoint", accountingSaveCounters("start") + "savepoint attempted_insert;" + accountingRawTuple("'{}'", "0", "accounting#0000") + "rollback to savepoint attempted_insert; release savepoint attempted_insert;" +
			accountingAssert(accountingTupleCounter+" - (current_setting('accounting.start')::jsonb->>0)::bigint = 1", "savepoint rollback lowered the heap-insert counter")},
		{"truncate_current_level", accountingRawTuple("'{}'", "0", "accounting#0000") + "truncate graph_tuples;" +
			accountingAssert(accountingTupleCounter+" = 0", "TRUNCATE did not zero the current-level tuple counter")},
		{"statistics_reset_keeps_pending", accountingRawTuple("'{}'", "0", "accounting#0000") + accountingSaveCounters("reset") + "select pg_stat_reset();" +
			accountingAssert(accountingCountersEqual("reset"), "pg_stat_reset changed the backend's pending transaction counters")},
		{"counting_off_stops_heap_counts", accountingSaveCounters("start") + "set local track_counts = off;" + accountingRawTuple("'{}'", "0", "accounting#0000") +
			accountingAssert(accountingCountersEqual("start"), "track_counts off still counted a heap insert") + accountingCounterNotice("counting off actual") + "set local track_counts = on;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := accountingCounterStore(t, row.name)
			if row.name == "truncate_current_level" {
				// The captured shape measures the heap truncate, without the
				// independent backlink queue write and its relation locks.
				if _, err := db.Pool.Exec(t.Context(), `alter table public.graph_tuples disable trigger backlink_mark_graph_tuples_truncate`); err != nil {
					t.Fatal(err)
				}
			}
			body := accountingCounterNotice(row.name+" before") + row.body + accountingCounterNotice(row.name+" after")
			accountingRun(t, db, body, "", "")
		})
	}
	t.Run("on_conflict_committed_key", func(t *testing.T) {
		db := accountingCounterStore(t, "on_conflict_committed_key")
		seed := connectForTest(t, t.Context(), db)
		if _, err := seed.Exec(t.Context(), `insert into graph_node_heads (kind, id) values ('person', 'committed-key')`); err != nil {
			t.Fatal(err)
		}
		body := accountingCounterNotice("committed conflict before") + accountingSaveCounters("conflict") + `insert into graph_node_heads (kind, id) values ('person', 'committed-key') on conflict do nothing;`
		body += accountingAssert(accountingCountersEqual("conflict"), "on conflict against a committed key changed t/h")
		body += accountingCounterNotice("committed conflict after")
		accountingRun(t, db, body, "", "")
	})
	t.Run("present_head_open_and_lock", func(t *testing.T) {
		db := accountingCounterStore(t, "present_head_open_and_lock")
		seed := connectForTest(t, t.Context(), db)
		if _, err := seed.Exec(t.Context(), `insert into graph_node_heads (kind, id) values ('block', 'accounting#0000'), ('block', 'accounting#0001')`); err != nil {
			t.Fatal(err)
		}
		body := accountingCounterNotice("present head before") + accountingSaveCounters("present") + accountingOpenHeads("accounting#0000") + accountingLock(accountingKeys(1, 1))
		body += accountingAssert(accountingHeadCounter+" - (current_setting('accounting.present')::jsonb->>1)::bigint = 2", "present heads did not each contribute one update")
		body += accountingCounterNotice("present head updates") + accountingFinish
		accountingRun(t, db, body, "", "")
	})
	for _, ending := range []string{"commit", "rollback"} {
		t.Run("carry_after_"+ending, func(t *testing.T) {
			var before, after int64
			db := accountingCounterStore(t, "carry_after_"+ending, func(notice *pgconn.Notice) {
				if strings.HasPrefix(notice.Message, "before "+ending+" SQL: ") {
					before = accountingNoticeTupleCount(t, notice.Message)
				}
				if strings.HasPrefix(notice.Message, "after "+ending+" SQL: ") {
					after = accountingNoticeTupleCount(t, notice.Message)
				}
			})
			body := "begin;" + accountingRawTuple("'{}'", "0", "carried-counter") + accountingCounterNotice("before "+ending) +
				ending + ";begin;" + accountingCounterNotice("after "+ending) + "rollback;"
			t.Logf("F1 carry SQL: %s", body)
			testwait.Until(t, "actual unflushed counter carry after "+ending, func() (string, bool) {
				conn := connectForTest(t, t.Context(), db)
				_, err := conn.Exec(t.Context(), body)
				closeErr := conn.Close(t.Context())
				if err != nil || closeErr != nil {
					t.Fatalf("carry capture execution=%v close=%v", err, closeErr)
				}
				return fmt.Sprintf("before=%d after=%d", before, after), before > 0 && after == before
			})
		})
	}
	t.Run("competing_absent_head_inserts", func(t *testing.T) {
		db := accountingCounterStore(t, "competing_absent_head_inserts")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := connectForTest(t, ctx, db)
		second := connectForTest(t, ctx, db)
		holder, err := first.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		const open = `select graph_tx_open('{"kind":"service","service":"counter-head-race"}', '{}', '{}', '{person}', '{absent-head-race}')`
		if _, err := holder.Exec(ctx, open); err != nil {
			t.Fatal(err)
		}
		returned := make(chan error, 1)
		go func() {
			_, err := second.Exec(ctx, "begin;"+accountingSaveCounters("race")+open+";"+
				accountingAssert(accountingHeadCounter+" - (current_setting('accounting.race')::jsonb->>1)::bigint = 1", "lost head-insert race took more than one head update")+
				accountingCounterNotice("competing absent-head insert actual counters")+accountingFinish+"commit;")
			returned <- err
		}()
		finished := false
		defer func() {
			cancel()
			_ = holder.Rollback(context.Background())
			if !finished {
				_ = testwait.Receive(t, "the competing head writer to stop before its database closes", returned)
			}
		}()
		testwait.Until(t, "the competing head writer to queue behind the first writer", func() (bool, bool) {
			var waiting bool
			if err := first.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2)) and exists
				(select from pg_locks where pid = $2 and not granted)`, first.PgConn().PID(), second.PgConn().PID()).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-returned:
				finished = true
				t.Fatalf("competing writer ended instead of waiting: %v", err)
			default:
			}
			return waiting, waiting
		})
		if _, err := holder.Exec(ctx, accountingFinish); err != nil {
			t.Fatal(err)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		err = testwait.Receive(t, "the head-insert conflict to resolve after the first writer committed", returned)
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("lost_speculative_head_insert_race", accountingLostSpeculativeHeadRace)
}

func TestGraphAccountingJSONTextEncodingsOnTheServerUnderTest(t *testing.T) {
	t.Parallel()
	db := accountingStore(t)
	body := accountingOpenHeads("accounting#z", "accounting#a/with/slash") + accountingLock([]string{"accounting#a/with/slash"})
	body += `do $encoding$ declare notes text; held text; escaped text; begin
		notes := ('[]'::jsonb || to_jsonb(array[9223372036854775807, 1]::bigint[]))::text;
		held := current_setting('dispatch.graph_held_nodes');
		escaped := to_json(array['quote"', E'back\\slash', E'control\001'])::text;
		raise notice 'server_version_num=% track_counts=% notes=% escaped=% held=%',
			current_setting('server_version_num'), current_setting('track_counts'), notes, escaped, held;
		if notes <> '[9223372036854775807, 1]' then raise exception 'unexpected jsonb bigint-list text'; end if;
		if held::jsonb <> '["block/accounting#a/with/slash", "block/accounting#z"]'::jsonb then raise exception 'unexpected held-list encoding'; end if;
		if escaped::jsonb <> to_jsonb(array['quote"', E'back\\slash', E'control\001']) then raise exception 'to_json text[] did not round-trip'; end if;
	end $encoding$;` + accountingFinish
	t.Logf("SQL JSON encoding capture: %s", body)
	accountingRun(t, db, body, "", "")
	accountingCompareJSONTextFixture(t, db)
}

// PostgreSQL's own index counters supplement heap counters in the inert-close
// proof. Keep the exact diagnostic query available in the test log.
func TestGraphAccountingCounterQueriesNameRealRelations(t *testing.T) {
	t.Parallel()
	db := accountingStore(t)
	for _, query := range []string{"select " + accountingCloseReads + "::text", "select " + accountingPublicationEffects + "::text"} {
		var answer string
		if err := db.Pool.QueryRow(t.Context(), query).Scan(&answer); err != nil {
			t.Fatal(err)
		}
		t.Logf("SQL: %s\nPostgreSQL: %s", query, answer)
	}
	var definitions []string
	rows, err := db.Pool.Query(t.Context(), `select pg_get_functiondef(oid) from pg_proc where pronamespace = 'public'::regnamespace
		and proname in ('graph_tx_open', 'graph_tx_lock_nodes', 'graph_tx_append_tuples', 'graph_tx_close') order by proname`)
	if err != nil {
		t.Fatal(err)
	}
	definitions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(definitions) != 4 {
		t.Fatalf("installed protocol catalog has %d function definitions: %v", len(definitions), err)
	}
	t.Logf("SQL: select pg_get_functiondef(oid) from pg_proc where pronamespace = 'public'::regnamespace and proname in ('graph_tx_open', 'graph_tx_lock_nodes', 'graph_tx_append_tuples', 'graph_tx_close') order by proname\nPostgreSQL:\n%s", strings.Join(definitions, "\n"))
}
