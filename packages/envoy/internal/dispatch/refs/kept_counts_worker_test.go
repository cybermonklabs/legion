package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestKeptCountUnitBoundsItsWholeTransaction(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(w.ctx)

	var milliseconds int
	if err := tx.QueryRow(w.ctx, `select setting::integer from pg_settings where name = 'transaction_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatal(err)
	}
	if milliseconds <= 0 || milliseconds > 60_000 {
		t.Fatalf("worker transaction_timeout = %dms, want a positive bound of at most one minute", milliseconds)
	}
}

func TestKeptCountsDoesNotLetOneTimedOutAskHoldBackTheOthers(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	slow, quick := min(w.ids.ask, w.ids.other), max(w.ids.ask, w.ids.other)
	w.asWorker(`
		create table slow_kept_ask (id text);
		insert into slow_kept_ask values ($1);
		insert into backlink_marks (target_kind, target_id) values ('ask', $1), ('ask', $2);
		create function delay_kept_ask() returns trigger language plpgsql as $$
		begin
			if exists (select from slow_kept_ask where id = new.target_id) then
				perform pg_sleep(30);
			end if;
			return new;
		end $$;
		create trigger delay_kept_ask before insert on backlink_counts
			for each row execute function delay_kept_ask();
	`, slow, quick)
	worker := w.workers[0]
	worker.countTransactionSettings = `set local dispatch.backlink_counts_worker = 'on'; set local transaction_timeout = '2s'`
	for range 2 {
		if _, err := worker.Pass(w.ctx); !store.ReadSQLState(err).Is("25P04") {
			t.Fatalf("slow ask should exhaust its PostgreSQL transaction timeout: %v", err)
		}
	}
	if worked, err := worker.Pass(w.ctx); err != nil || !worked {
		t.Fatalf("worker did not move to the next ask: worked=%t, error=%v", worked, err)
	}
	w.requireStored(quick, "after a slow ask timed out")
	var owed bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (
		select from backlink_marks where target_kind = 'ask' and target_id = $1
	)`, slow).Scan(&owed); err != nil || !owed {
		t.Fatalf("the timed-out ask's mark was lost: owed=%t, error=%v", owed, err)
	}
}

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait is that read's moment again.
func TestTheWorkerWaitsAfterAUnitThatStoresNothing(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	clk := clocktest.New(time.Now())
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk, manifest: "another build's", fillAfter: clk.Now().Add(-time.Minute)}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx, make(chan struct{}))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	first := clk.Now().Add(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after a unit that stored nothing", first)
	clk.Advance(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after the next unit that stored nothing", first.Add(keptCountRetry))
	var marked bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select 1 from backlink_marks where target_id = $1)`, w.ids.ask).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("a worker that trusts no storage deleted the ask's mark")
	}
	cancel()
	<-done
	worker.manifest = ""
	for range 500 {
		worked, err := worker.Pass(w.ctx)
		if err != nil {
			t.Fatalf("a unit under trusted storage: %v", err)
		}
		if !worked {
			break
		}
	}
	if worker.fillAfter.IsZero() {
		t.Fatal("the worker counted what was left and set no moment for its next read of it")
	}
	idle, stop := context.WithCancel(w.ctx)
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		worker.wait(idle, clk, make(chan struct{}))
	}()
	clk.AwaitArmedAt(t, "the idle wait once the storage is trusted again", worker.fillAfter)
	stop()
	<-waited
}
