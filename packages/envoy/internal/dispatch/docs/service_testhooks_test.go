//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A deploy stops the server on a fixed budget, and a large document's settlement can take longer
// than it: a 1 MiB `a_b*` document's took 4.5 s at load 90, and a shutdown running it took 8.4 s
// against its 5 s budget. Shutdown abandoned the settlement its budget cut short, and the
// settlement lived only in memory, so the restarted server armed none: the document's ask blocks
// stayed out of the open asks, and an edit's version unwritten, until someone edited it again. The
// settlement a shutdown leaves runs on the document's next load instead, and Shutdown names it.
func TestShutdownThatCutsASettlementShortLeavesItToTheNextLoad(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID,
		":::ask{#ask-block urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load live document: %v", err)
	}
	// The settlement Shutdown runs stops once it holds the document's locks, and stays stopped
	// past the shutdown budget, as a settlement that renders 1 MiB under load does. The budget is a
	// fake clock's, which the settlement moves past its end once it holds those locks, so the
	// budget ends while the settlement is stopped there, however long a loaded machine takes to
	// reach them; Shutdown's own drain, which the settlement runs under, ends at the test's give-up
	// rather than ShutdownDrainBudget's 9 s of the wall clock, so it does not end that settlement
	// first. A budget of 300 ms on the wall clock ran out first on a loaded runner, while the
	// settlement still read the document's latest version, and Shutdown never ran it to its locks.
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(t))
	budget := clocktest.New(time.Now())
	ctx, cancel := budget.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	service.settleSeams.afterSettleLock = func(string) {
		enteredOnce.Do(func() {
			close(entered)
			budget.Advance(300 * time.Millisecond)
		})
		<-release
	}
	err := service.Shutdown(ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown past its budget = %v, want deadline exceeded", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("shutdown never ran the document's settlement")
	}
	if asks := indexedAsks(t, service, artifactID); asks != 0 {
		t.Fatalf("the settlement shutdown cut short indexed %d asks", asks)
	}

	restarted := New(Deps{Store: service.store, Events: events.NewBroker(), Settle: 10 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := restarted.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown restarted document service: %v", err)
		}
	})
	if err := restarted.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document on the restarted server: %v", err)
	}
	deadline := time.Now().Add(recoveryBound)
	for indexedAsks(t, restarted, artifactID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the restarted server never ran the settlement the shutdown left: its ask block is unindexed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(err.Error(), artifactID) {
		t.Fatalf("shutdown error %q does not name the document whose settlement it left", err)
	}
}

// Quiesce is what lets the browser-test harness truncate its database between scenarios: it
// leaves the server with no live document and no settlement of its own to run. It has to flush
// each room before it closes it, or an edit that had only reached the room would be lost, and
// it has to leave the service able to load the document again afterwards. The record of a room it
// closes goes with the settlement it cancels, unless a browser that joined while it ran still
// holds it (evictRoom).
func TestQuiesceFlushesEveryLiveDocumentAndLeavesTheServiceUsable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))

	if err := service.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce document service: %v", err)
	}
	if _, live := service.rooms.Load(artifactID); live {
		t.Fatal("a document room outlived the quiesce")
	}

	// The room is gone, so this text is what the store holds: the edit reached it.
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document after quiesce: %v", err)
	}
	if !strings.Contains(text, "after") {
		t.Fatalf("document text after quiesce = %q, want the edit", text)
	}

	// And the service schedules its own settlements again: an edit after the quiesce arms the
	// room's timer. A quiesce that never lifted its hold would leave that timer unarmed and
	// every later edit unsettled, which settling this room by hand below cannot show.
	editLiveTree(t, service, artifactID, replaceRun("after", "later"))
	state := service.room(artifactID)
	state.mu.Lock()
	armed := service.isSettleTimerArmed(state.settle)
	state.mu.Unlock()
	if !armed {
		t.Fatal("no settlement was scheduled for the edit after the quiesce")
	}
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, service.store, artifactID, 2)
}
