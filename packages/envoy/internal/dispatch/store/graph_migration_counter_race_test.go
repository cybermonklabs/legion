package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Hold both inserts after their primary-key conflict precheck but before either speculative
// insertion. The additional test-only unique index has a backend-specific key, so it cannot
// itself arbitrate the conflict. Its first expression evaluation provides the barrier. This
// deliberately non-immutable test function/index exists only in this test's disposable database.
// The actual insert/delete counters, not the schedule's description, must prove one loser.
func accountingLostSpeculativeHeadRace(t *testing.T) {
	t.Helper()
	db := accountingCounterStore(t, "lost_speculative_head_insert_race")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	controller := connectForTest(t, ctx, db)
	const setup = `create function accounting_speculation_gate(kind text, id text) returns text language plpgsql immutable as $body$
	begin
		if id = 'speculative-head-race' and coalesce(current_setting('accounting.speculation_gate', true), '') <> 'passed' then
			perform set_config('accounting.speculation_gate', 'passed', true);
			perform pg_advisory_xact_lock(` + accountingAdvisoryClass + `, pg_backend_pid());
		end if;
		return kind || '/' || id || '/' || pg_backend_pid();
	end $body$;
	create unique index accounting_speculation_gate on graph_node_heads (accounting_speculation_gate(kind, id))`
	t.Logf("F1 speculative-race setup SQL: %s", setup)
	if _, err := controller.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	first := connectForTest(t, ctx, db)
	second := connectForTest(t, ctx, db)
	pids := []int32{int32(first.PgConn().PID()), int32(second.PgConn().PID())}
	for _, pid := range pids {
		if _, err := controller.Exec(ctx, `select pg_advisory_lock(`+accountingAdvisoryClass+`, $1)`, pid); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		counts [3]int64
		err    error
	}
	returned := make(chan result, 2)
	finished := 0
	defer func() {
		cancel()
		for _, pid := range pids {
			_, _ = controller.Exec(context.Background(), `select pg_advisory_unlock(`+accountingAdvisoryClass+`, $1)`, pid)
		}
		for finished < 2 {
			_ = testwait.Receive(t, "both speculative head writers to stop before database teardown", returned)
			finished++
		}
	}()
	const open = `select graph_tx_open('{"kind":"service","service":"counter-speculative-head-race"}', '{}', '{}', '{person}', '{speculative-head-race}')`
	const counters = `select pg_stat_get_xact_tuples_inserted('graph_node_heads'::regclass),
		pg_stat_get_xact_tuples_updated('graph_node_heads'::regclass), pg_stat_get_xact_tuples_deleted('graph_node_heads'::regclass)`
	t.Logf("F1 speculative-race SQL on each writer: begin; %s; %s; %s %s commit;", open, counters, accountingCounterNotice("speculative head writer"), accountingFinish)
	for _, conn := range []*pgx.Conn{first, second} {
		go func() {
			var got result
			tx, err := conn.Begin(ctx)
			if err != nil {
				returned <- result{err: err}
				return
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, got.err = tx.Exec(ctx, open); got.err == nil {
				got.err = tx.QueryRow(ctx, counters).Scan(&got.counts[0], &got.counts[1], &got.counts[2])
			}
			if got.err == nil {
				_, got.err = tx.Exec(ctx, accountingCounterNotice("speculative head writer")+accountingFinish)
			}
			if got.err == nil {
				got.err = tx.Commit(ctx)
			}
			returned <- got
		}()
	}
	const queued = `select count(distinct l.pid) = 2 from pg_locks l
		where l.pid = any($1::integer[]) and l.locktype = 'advisory' and not l.granted
		and l.classid = ` + accountingAdvisoryClass + ` and l.objid = l.pid::oid and l.objsubid = 2
		and $2::integer = any(pg_blocking_pids(l.pid))`
	testwait.Until(t, "both primary-key prechecks to reach the speculative-insert barrier", func() (bool, bool) {
		select {
		case got := <-returned:
			finished++
			t.Fatalf("speculative head writer ended before both prechecks reached the barrier: counts=%v err=%v", got.counts, got.err)
		default:
		}
		var both bool
		if err := controller.QueryRow(ctx, queued, pids, controller.PgConn().PID()).Scan(&both); err != nil {
			t.Fatal(err)
		}
		return both, both
	})
	for _, pid := range pids {
		if _, err := controller.Exec(ctx, `select pg_advisory_unlock(`+accountingAdvisoryClass+`, $1)`, pid); err != nil {
			t.Fatal(err)
		}
	}
	var inserted, deleted int64
	for finished < 2 {
		got := testwait.Receive(t, "both speculative head inserts to resolve and commit", returned)
		finished++
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.counts[1] != 1 {
			t.Fatalf("speculative head writer updated %d heads, want exactly one", got.counts[1])
		}
		inserted += got.counts[0]
		deleted += got.counts[2]
		t.Logf("SQL: %s\nPostgreSQL inserts/updates/deletes=%v", counters, got.counts)
	}
	if inserted != 2 || deleted != 1 {
		t.Fatalf("lost speculative head-insert proof: inserted=%d deleted=%d, want two physical inserts and one deleted loser", inserted, deleted)
	}
}
