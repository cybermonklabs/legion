package legionfacts

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// leasedPassesRan is how many passes of the loop recorder has seen end under its lease:
// duty.Exclusive logs each one as it ends.
func leasedPassesRan(recorder *logtest.Recorder) int {
	n := 0
	for _, record := range recorder.Records() {
		if record.Message != "dispatch duty: leased pass ran" {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "lease" && attr.Value.String() == Lease {
				n++
				return false
			}
			return true
		})
	}
	return n
}

// TestAnIntakeChangeReachesTheLogOnTheNoticeOfItsCommit measures how long an intake write's change
// takes from the write's commit to its row in delivery_changes, with the drain run as the server
// runs it. The write is delivery.UpsertPullRequest on a connection of this build, whose change row
// waits in the outbox (store.ChangeLogSetting) and notifies delivery.ChangesChannel at its commit.
// The loop is the Legion facts consumer as the server runs it (run, under its lease), its
// Deliveries the wake of a listener hub on that channel, as cmd/dispatch wires it
// (startup_wakes.go, factsChangesWake): the notice wakes a pass, and the pass moves every pending
// row into the log once its own write has committed (writePass, delivery.DrainPending). No live
// hub runs, so that drain is the one that moves the row; the live hub drains on the same notice
// (api's catchUpChanges) where a page subscribes.
//
// Five writes are measured with no other holder of the change log's lock: each row arrives within
// loopLatencyBound of its commit. Three are measured while another session holds the lock at
// session level for HeldWaitSpan from just before the write: the write commits without waiting for
// the lock, its row stays in the outbox while the lock is held, and it arrives within
// loopLatencyBound of the release. Every figure is logged, the arrival read on a connection of its
// own every 2 ms, so a figure is late by up to that much and the time to read it.
func TestAnIntakeChangeReachesTheLogOnTheNoticeOfItsCommit(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to count the loop's passes.
	c := newConsumer(t, 2)
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	ctx := t.Context()
	pool := c.database.Pool

	hub := &pglisten.Hub{Owner: "legion facts arrival test", Dial: pool.Listener}
	deliveries := hub.Wake(delivery.ChangesChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	deps := c.deps
	deps.Leases = storetest.Leases(t, pool)
	deps.Deliveries = deliveries
	loops, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { hub.Run(loops) })
	running.Go(func() { run(loops, deps, c.sched) })
	t.Cleanup(func() {
		stop()
		testwait.Returns(t, "the loop and the listener hub to return once their context ended", running.Wait)
	})
	testwait.Receive(t, "the listener hub to listen", connected)
	testwait.Until(t, "the loop's boot pass to end", func() (int, bool) {
		n := leasedPassesRan(recorder)
		return n, n >= 1
	})

	probe, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open the arrival probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Close(context.Background()) })
	where := func(number int) (pending, logged bool) {
		t.Helper()
		if err := probe.QueryRow(ctx, `
			select exists (select 1 from delivery_changes_pending where kind = 'pull_request' and repo = 'acme/arrival' and ref = $1),
			       exists (select 1 from delivery_changes where kind = 'pull_request' and repo = 'acme/arrival' and ref = $1)
		`, fmt.Sprint(number)).Scan(&pending, &logged); err != nil {
			t.Fatalf("read where the change of #%d stands: %v", number, err)
		}
		return pending, logged
	}
	// arrival answers when the change of #number was first read in the log, polling until bound
	// has passed, and false where it never was.
	arrival := func(number int, bound time.Duration) (time.Time, bool) {
		t.Helper()
		deadline := time.Now().Add(bound)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			if _, logged := where(number); logged {
				return time.Now(), true
			}
			if !time.Now().Before(deadline) {
				return time.Time{}, false
			}
			<-tick.C
		}
	}
	merged := c.at.Add(-time.Hour)
	write := func(number int) (committed time.Time, took time.Duration) {
		t.Helper()
		created := merged.Add(-time.Hour)
		started := time.Now()
		if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
			Repo: "acme/arrival", Number: number, Title: fmt.Sprintf("feat: arrival %d", number),
			URL: fmt.Sprintf("https://github.com/acme/arrival/pull/%d", number), Author: "octocat",
			CreatedAt: &created, MergedAt: &merged,
		}); err != nil {
			t.Fatalf("write #%d: %v", number, err)
		}
		committed = time.Now()
		return committed, committed.Sub(started)
	}
	summary := func(figures []time.Duration) string {
		sorted := slices.Clone(figures)
		slices.Sort(sorted)
		return fmt.Sprintf("min %s, median %s, max %s over %d writes",
			sorted[0].Round(time.Millisecond), sorted[len(sorted)/2].Round(time.Millisecond), sorted[len(sorted)-1].Round(time.Millisecond), len(sorted))
	}

	var free []time.Duration
	for i := range 5 {
		number := 1 + i
		committed, took := write(number)
		arrived, ok := arrival(number, loopLatencyBound)
		if !ok {
			t.Fatalf("the change of #%d, committed with no holder of the change log's lock, was not in the log %s after its commit", number, loopLatencyBound)
		}
		free = append(free, arrived.Sub(committed))
		t.Logf("no holder: #%d's write took %s, and its change reached the log %s after its commit",
			number, took.Round(time.Millisecond), arrived.Sub(committed).Round(time.Millisecond))
	}

	var heldFromCommit, heldFromRelease []time.Duration
	changeLog := delivery.ChangeLogKey()
	for i := range 3 {
		number := 101 + i
		holder, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("open the change log lock's holder: %v", err)
		}
		if _, err := holder.Exec(ctx, changeLog.Session); err != nil {
			t.Fatalf("hold the change log's lock: %v", err)
		}
		held := time.Now()
		committed, took := write(number)
		if took >= storetest.HeldWaitTransactionBound {
			t.Errorf("#%d's write took %s with the change log's lock held elsewhere: it waited for the lock", number, took.Round(time.Millisecond))
		}
		if pending, logged := where(number); !pending || logged {
			t.Errorf("right after #%d's commit, with the change log's lock held, its change is pending %t and in the log %t; want pending and not in the log", number, pending, logged)
		}
		if arrived, early := arrival(number, time.Until(held.Add(storetest.HeldWaitSpan))); early {
			t.Errorf("#%d's change reached the log %s after its commit, while the change log's lock was held: a drain moved it without the lock", number, arrived.Sub(committed).Round(time.Millisecond))
		}
		var freed bool
		if err := holder.QueryRow(ctx, changeLog.Unlock).Scan(&freed); err != nil || !freed {
			t.Fatalf("let the change log's lock go: freed %t, %v", freed, err)
		}
		released := time.Now()
		_ = holder.Close(ctx)
		arrived, ok := arrival(number, loopLatencyBound)
		if !ok {
			t.Fatalf("the change of #%d was not in the log %s after the change log's lock was let go", number, loopLatencyBound)
		}
		heldFromCommit = append(heldFromCommit, arrived.Sub(committed))
		heldFromRelease = append(heldFromRelease, arrived.Sub(released))
		t.Logf("held %s: #%d's write took %s, its change stayed pending while the lock was held, and reached the log %s after its commit, %s after the release",
			released.Sub(held).Round(time.Millisecond), number, took.Round(time.Millisecond),
			arrived.Sub(committed).Round(time.Millisecond), arrived.Sub(released).Round(time.Millisecond))
	}
	t.Logf("commit to log with no holder of the change log's lock: %s", summary(free))
	t.Logf("commit to log with another session holding the lock for %s: %s; release to log: %s",
		storetest.HeldWaitSpan, summary(heldFromCommit), summary(heldFromRelease))
	t.Logf("the loop ran %d passes", leasedPassesRan(recorder))
}
