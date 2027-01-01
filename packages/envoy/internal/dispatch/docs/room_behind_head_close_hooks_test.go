//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A close of a room whose stored history was replaced - a settlement's, or the catch-up's - refuses
// a write that would open on that room between the check that found no write in flight and the
// close: the close forgets the room's state, so the write would be forgotten with it, and the room
// that replaces it would load knowing nothing of the write while the write's commit moved that
// room's cursor past its update, so a version read from it would record text missing the write
// at a cursor claiming to hold it. The write answers 503, and once the room has reloaded the same
// write is made and stored.
func TestAWriteOpeningWhileAReplacedRoomClosesIsRefused(t *testing.T) {
	t.Parallel()
	for _, closer := range []struct {
		name  string
		close func(t *testing.T, pair processPair)
	}{
		{"a settlement", func(t *testing.T, pair processPair) {
			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
		}},
		{"the catch-up", func(t *testing.T, pair processPair) {
			pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
		}},
	} {
		t.Run(closer.name, func(t *testing.T) {
			pair := newProcessPair(t)
			pair.replaceTaskAsHistory(t)
			agent := model.Actor{Kind: "session", ID: "agent-session"}
			insert := []model.EditOp{{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."}}
			var windowErr error
			var reached atomic.Bool
			pair.taskA.afterRoomCloseReserved = func(room string) {
				if room == pair.artifactID && reached.CompareAndSwap(false, true) {
					_, windowErr = joinedApplyOps(pair.taskA, pair.artifactID, insert, agent, nil)
				}
			}

			closer.close(t, pair)
			if !reached.Load() {
				t.Fatal("the close never reserved task A's room")
			}
			if !errors.Is(windowErr, errRoomReloading) {
				t.Fatalf("a write opened as the room closed = %v, want errRoomReloading", windowErr)
			}
			if strings.Contains(storedMarkdown(t, pair.database, pair.artifactID), "Agent's paragraph.") {
				t.Fatal("the refused write reached the store")
			}
			if _, err := joinedApplyOps(pair.taskA, pair.artifactID, insert, agent, nil); err != nil {
				t.Fatalf("the write once the room has reloaded: %v", err)
			}
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("task A's room failed: %v", err)
			}
			commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
			markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
			for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
				if !strings.Contains(markdown, want) {
					t.Fatalf("the version after the reload = %q, want it to hold %q", markdown, want)
				}
			}
			if head := storedHead(t, pair.database, pair.artifactID); cursor != head {
				t.Fatalf("the version after the reload records update cursor %d, want the head %d", cursor, head)
			}
		})
	}
}

// A close of a room whose stored history was replaced - a settlement's, or the catch-up's - closes
// the instance it checked and no other, however that instance goes before the close reaches it.
// ygo's idle sweep retires a room without the close gate, so the room can be retired, and a
// browser's or a read's load can replace it at the head, after the close checked it and before
// ygo looks the room up by name: ygo's CloseRoom then closed the replacement, dropping its
// browsers, and the reservation stayed on the state the replacement loaded onto, refusing every
// write on it as reloading. The replacement stays open and writable, and the document settles.
// If this test fails because it is brittle, delete it.
func TestACloseOfAReplacedRoomLeavesTheRoomThatReplacedIt(t *testing.T) {
	t.Parallel()
	for _, closer := range []struct {
		name  string
		close func(t *testing.T, pair processPair)
	}{
		{"a settlement", func(t *testing.T, pair processPair) {
			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
		}},
		{"the catch-up", func(t *testing.T, pair processPair) {
			pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
			if wake := pair.taskA.catchUps.wakeIn(); wake != 0 {
				t.Fatalf("the close of a replaced room left a retry armed (wakeIn = %s) for a room at the head", wake)
			}
		}},
	} {
		t.Run(closer.name, func(t *testing.T) {
			pair := newProcessPair(t)
			pair.replaceTaskAsHistory(t)
			pair.taskA.settle = 20 * time.Millisecond
			var replacement *crdt.Doc
			var reached atomic.Bool
			pair.taskA.afterRoomCloseReserved = func(room string) {
				if room != pair.artifactID || !reached.CompareAndSwap(false, true) {
					return
				}
				if err := pair.taskA.srv.Server.CloseRoom(room, true); err != nil {
					t.Errorf("retire task A's room as the idle sweep does: %v", err)
					return
				}
				if err := pair.taskA.warmLiveDocument(context.Background(), room); err != nil {
					t.Errorf("load the room that replaces it: %v", err)
					return
				}
				replacement = pair.taskA.srv.GetDoc(room)
			}

			closer.close(t, pair)
			if !reached.Load() {
				t.Fatal("the close never reserved task A's room")
			}
			if replacement == nil {
				t.Fatal("no room replaced the one the sweep retired")
			}
			if live := pair.taskA.srv.GetDoc(pair.artifactID); live != replacement {
				t.Fatal("the close of the retired room closed the room that replaced it")
			}
			agent := model.Actor{Kind: "session", ID: "agent-session"}
			insert := []model.EditOp{{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."}}
			if _, err := joinedApplyOps(pair.taskA, pair.artifactID, insert, agent, nil); err != nil {
				t.Fatalf("a write on the room that replaced the closed one: %v", err)
			}
			waitFor(t, 30*time.Second, "the document to settle on the room that replaced the closed one", func() bool {
				owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
				return err == nil && !owed
			})
			markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
			for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
				if !strings.Contains(markdown, want) {
					t.Fatalf("the settled version = %q, want it to hold %q", markdown, want)
				}
			}
			if head := storedHead(t, pair.database, pair.artifactID); cursor != head {
				t.Fatalf("the settled version records update cursor %d, want the head %d", cursor, head)
			}
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("task A's room failed: %v", err)
			}
			requireRoomStillWrites(t, pair.taskA, pair.artifactID, 2)
		})
	}
}

// A close that fails lifts the reservation it took. The reservation refuses every transaction the
// room's writer slot (openLiveWrite, errRoomReloading), so a close that returned without lifting
// it would leave a resident room answering 503 to every write until it unloaded - and a connected
// browser keeps it resident, so that is an outage a person sees rather than one access. The close
// is made to fail here as a rebuild makes it fail: a rebuild holds the document and refuses every
// injection into its room, the one refusal the close's own mark does not pass (refuseIfRebuilding).
func TestACloseOfAReplacedRoomThatFailsLiftsItsReservation(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.replaceTaskAsHistory(t)
	stale := pair.taskA.srv.GetDoc(pair.artifactID)
	var reserved atomic.Bool
	pair.taskA.afterRoomCloseReserved = func(room string) {
		if room == pair.artifactID && reserved.CompareAndSwap(false, true) {
			pair.taskA.rebuilding.Store(room, struct{}{})
		}
	}

	closed, err := pair.taskA.closeRoomBehindHead(context.Background(), pair.artifactID, stale)
	pair.taskA.rebuilding.Delete(pair.artifactID)
	if !reserved.Load() {
		t.Fatal("the close never reserved task A's room")
	}
	if closed {
		t.Fatal("the refused close reports that it closed the room")
	}
	if err == nil {
		t.Fatal("the refused close reports no error")
	}

	if live := pair.taskA.srv.GetDoc(pair.artifactID); live != stale {
		t.Fatal("the refused close left another room behind")
	}
	state := pair.taskA.lockState(pair.artifactID)
	reloading := state.reloading
	pair.taskA.unlockState(pair.artifactID, state)
	if reloading {
		t.Fatal("the refused close left its reservation on the room, which refuses every write")
	}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	insert := []model.EditOp{{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."}}
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, insert, agent, nil); err != nil {
		t.Fatalf("a write after the refused close: %v", err)
	}
}

// An open live write that starts after the catch-up found the history replaced, and before the
// close takes the room's state lock, leaves the room open. The close reads it under the lock that
// admits a writer (closeRoomBehindHead): without that read the close would retire the room under
// a write whose commit still advances the replacement room's cursor, which is the stale-text-at-a-
// head-cursor corruption the reservation exists to prevent. The room is left as it was found, and
// the catch-up arms a retry of its own for it.
// If this test fails because it is brittle, delete it.
func TestAWriteThatOpensBeforeTheCloseTakesItsLockLeavesTheRoomOpen(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.replaceTaskAsHistory(t)
	live := pair.taskA.srv.GetDoc(pair.artifactID)
	var opened atomic.Bool
	pair.taskA.beforeCloseBehindHeadLock = func(room string) {
		if room != pair.artifactID || !opened.CompareAndSwap(false, true) {
			return
		}
		state := pair.taskA.lockState(room)
		state.liveWriter = &liveWrite{}
		pair.taskA.unlockState(room, state)
	}

	pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
	if !opened.Load() {
		t.Fatal("the close never reached its state lock, so nothing here is tested")
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != live {
		t.Fatal("the room was closed under the write in flight on it")
	}
	if wake := pair.taskA.catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the attempt that found a write in flight armed no retry (wakeIn = %s)", wake)
	}

	state := pair.taskA.lockState(pair.artifactID)
	state.liveWriter = nil
	pair.taskA.unlockState(pair.artifactID, state)
	closed, err := pair.taskA.closeRoomBehindHead(context.Background(), pair.artifactID, live)
	if err != nil {
		t.Fatalf("close the room once its write has ended: %v", err)
	}
	if !closed {
		t.Fatal("the close of the room whose write has ended closed nothing")
	}
	waitForNoLiveDocument(t, pair.taskA, pair.artifactID)
}

// A replaced room that is already another close's is an answer for the catch-up, not an attempt to
// try again: one that failed is closed and reloaded by its own eviction (evictFailed), and one a
// settlement has reserved is closed by that close or has the settlement armed again on it
// (reloadReplacedRoom). Either answers for the room, so the catch-up arms no retry for it.
// If this test fails because it is brittle, delete it.
func TestAReplacedRoomThatIsAnotherClosesIsAnAnswerForTheCatchUp(t *testing.T) {
	t.Parallel()
	for _, other := range []struct {
		name string
		take func(t *testing.T, pair processPair, live *crdt.Doc) (finish func())
	}{
		{"its failure's own eviction", func(t *testing.T, pair processPair, live *crdt.Doc) func() {
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			testcleanup.Add(t, release)
			pair.taskA.beforeFailedEviction = func(room string) {
				if room == pair.artifactID {
					<-hold
				}
			}
			pair.taskA.failRoom(pair.artifactID, errors.New("test: the room failed"))
			state := pair.taskA.lockExistingState(pair.artifactID)
			done := state.failedDone
			pair.taskA.unlockState(pair.artifactID, state)
			return func() {
				release()
				testwait.Receive(t, "the failed room's eviction to finish", done)
			}
		}},
		{"a settlement's reservation", func(t *testing.T, pair processPair, live *crdt.Doc) func() {
			state := pair.taskA.lockState(pair.artifactID)
			reservation, reserved := pair.taskA.reserveRoomCloseLocked(pair.artifactID, state, live)
			pair.taskA.unlockState(pair.artifactID, state)
			if !reserved {
				t.Fatal("the room could not be reserved, so nothing here is tested")
			}
			return func() {
				if _, err := pair.taskA.closeReservedRoom(context.Background(), reservation); err != nil {
					t.Fatalf("make the reserved close: %v", err)
				}
			}
		}},
		{"its failure while the catch-up's close runs", func(t *testing.T, pair processPair, live *crdt.Doc) func() {
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			testcleanup.Add(t, release)
			pair.taskA.beforeFailedEviction = func(room string) {
				if room == pair.artifactID {
					<-hold
				}
			}
			var done chan struct{}
			var failed atomic.Bool
			pair.taskA.afterRoomCloseReserved = func(room string) {
				if room != pair.artifactID || !failed.CompareAndSwap(false, true) {
					return
				}
				pair.taskA.failRoom(room, errors.New("test: the room failed under the catch-up's close"))
				state := pair.taskA.lockExistingState(room)
				done = state.failedDone
				pair.taskA.unlockState(room, state)
			}
			return func() {
				if !failed.Load() {
					t.Fatal("the catch-up's close never reserved the room, so nothing here is tested")
				}
				release()
				testwait.Receive(t, "the failed room's eviction to finish", done)
			}
		}},
	} {
		t.Run(other.name, func(t *testing.T) {
			pair := newProcessPair(t)
			pair.replaceTaskAsHistory(t)
			live := pair.taskA.srv.GetDoc(pair.artifactID)
			finish := other.take(t, pair, live)

			pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
			if pair.taskA.srv.GetDoc(pair.artifactID) != live {
				t.Fatal("the room was closed before the other close ran, so nothing here is tested")
			}
			if wake := pair.taskA.catchUps.wakeIn(); wake != 0 {
				t.Fatalf("the catch-up armed a retry (wakeIn = %s) for a room another close answers for", wake)
			}

			finish()
			waitForNoLiveDocument(t, pair.taskA, pair.artifactID)
		})
	}
}

// The close of a replaced room holds the room it checked against ygo's idle sweep until it
// has closed it: the sweep retires a room no peer is in once it has been idle for the room idle
// timeout, and it takes no close gate, so a check of the instance ahead of the close would not
// hold the instance ygo then looks up by name. The close runs inside a Server.Apply, which the
// sweep never retires. A browser keeps the room resident until the close holds it, so nothing can
// retire it sooner; inside the hold the browser leaves, which stamps the room idle, and a second
// document's room is loaded and left idle after it. Once the sweep has retired that sentinel, a
// sweep pass has run with the held room idle for longer than the timeout as well, and it is still
// the room the document holds when the close closes it.
func TestACloseOfAReplacedRoomHoldsItAgainstTheIdleSweep(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.srv.RoomIdleTimeout = time.Second
	seedServiceText(t, service, artifactID, "before")
	sentinel := createDocument(t, service.store, "Sentinel.")
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	browser := connectPeer(t, server.URL, artifactID, "alice")
	connected := func() int {
		state := service.room(artifactID)
		state.mu.Lock()
		defer state.mu.Unlock()
		return len(state.connected)
	}
	waitFor(t, 10*time.Second, "the browser to join the document's room", func() bool {
		return connected() == 1 && service.srv.GetDoc(artifactID) != nil
	})
	live := service.srv.GetDoc(artifactID)

	var holdErr error
	var heldThrough bool
	service.afterRoomClosePinned = func(room string) {
		browser.Close()
		if holdErr = testwait.InHelper(t.Name(), "the browser's leaving to be torn down", func() bool { return connected() == 0 }); holdErr != nil {
			return
		}
		if err := service.warmLiveDocument(context.Background(), sentinel); err != nil {
			holdErr = fmt.Errorf("load the sentinel document's room: %w", err)
			return
		}
		sweepIdleRoomsNow(service)
		if holdErr = testwait.InHelper(t.Name(), "the idle sweep to retire the sentinel room", func() bool { return service.srv.GetDoc(sentinel) == nil }); holdErr != nil {
			return
		}
		heldThrough = service.srv.GetDoc(room) == live
	}
	closed, err := service.closeRoomInstance(context.Background(), artifactID, live)
	if err != nil {
		t.Fatalf("close the room: %v", err)
	}
	if holdErr != nil {
		t.Fatal(holdErr)
	}
	if !heldThrough {
		t.Fatal("the idle sweep retired the room while the close held it")
	}
	if !closed {
		t.Fatal("the close of the room it held closed nothing")
	}
	waitForNoLiveDocument(t, service, artifactID)
}
