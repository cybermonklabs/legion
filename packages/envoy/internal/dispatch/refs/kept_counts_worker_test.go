package refs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait looks for a mark again a poll later, well before
// that read's moment.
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
		worker.Run(ctx)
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
		worker.wait(idle, clk)
	}()
	clk.AwaitArmedAt(t, "the idle poll once the storage is trusted again", clk.Now().Add(keptCountPoll))
	stop()
	<-waited
}

// A marking write's commit sends no notification, so it takes no part in Postgres's notify lock:
// PreCommit_Notify takes that one lock of the database at the commit of a transaction that queued a
// notification, and every notifying commit queues on it while it holds all its own locks. A session
// listening on the channel the marking functions notified hears nothing from the commit of a write
// that left a mark and a pending row.
func TestAMarkingWritersCommitSendsNoNotification(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	listener, err := pgx.ConnectConfig(w.ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(w.ctx, `listen dispatch_backlink_marks`); err != nil {
		t.Fatal(err)
	}
	w.replica(`
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', 'KEPT/doc#b9', 'paragraph', 'project', 'live', '{}', now(), '{}', 0);`, w.ids.ask)
	var marked, pending bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select from backlink_marks where target_id = $1),
		exists (select from backlink_pending where kind = 'graph_node' and key = 'block:KEPT/doc#b9')`, w.ids.ask).Scan(&marked, &pending); err != nil {
		t.Fatal(err)
	}
	if !marked || !pending {
		t.Fatalf("control: the write left a mark (%t) and a pending row (%t), want both", marked, pending)
	}
	heard, cancel := context.WithTimeout(w.ctx, 500*time.Millisecond)
	defer cancel()
	notification, err := listener.WaitForNotification(heard)
	if err == nil {
		t.Errorf("the marking write's commit notified %s: it took Postgres's notify lock at its commit", notification.Channel)
	} else if heard.Err() == nil {
		t.Fatalf("wait for a notification: %v", err)
	}
}

// An idle worker stores the count of an ask a write marked within a poll of the write's commit and
// the unit that counts it, with no notification to wake it: it reads whether a mark stands every
// keptCountPoll. The time from the commit to the stored count is logged.
func TestAMarkedAskIsCountedWithinAPollOfItsWrite(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.workers[0].Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	var before time.Time
	if err := w.pools[0].QueryRow(w.ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-later-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	committed := time.Now()
	limit := keptCountPoll + time.Second
	for {
		var counted bool
		if err := w.pools[0].QueryRow(w.ctx, `select not exists (select from backlink_marks where target_id = $1)
			and exists (select from backlink_counts where target_id = $1 and counted_at > $2)`, w.ids.ask, before).Scan(&counted); err != nil {
			t.Fatal(err)
		}
		took := time.Since(committed)
		if counted {
			t.Logf("the marked ask's count was stored %s after the write's commit", took)
			break
		}
		if took > limit {
			t.Fatalf("the marked ask's count was not stored %s after the write's commit, want within a poll (%s) and its unit", took, keptCountPoll)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
