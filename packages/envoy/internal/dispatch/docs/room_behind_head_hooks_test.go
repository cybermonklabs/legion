//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement whose room a close retires while the settlement holds the document's lock to catch
// that room up to the head, a close that moves no room generation - ygo's idle sweep, the close of
// the room at its issue's reopen, a repeated close of a record that already reads closed; the test
// closes the room through ygo (CloseRoom), which moves none - finds the room gone (catchUpGone),
// and no load of the document follows to arm its settlement again: the timer that ran it was its
// only arming. It stops short (errRoomReplaced), its rollback lets the close finish, and its retry
// loads the room at the head and settles both processes' text. It counts as no failure of the
// document, so its room does not fail though two settlements failed before.
func TestASettlementWhoseRoomClosedBeforeItsCatchUpIsArmedAgain(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 2, bob, "Bob's paragraph.\n")
	versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	wait := roomWait(t)
	var closed atomic.Bool
	pair.taskA.afterSettleLock = func(artifactID string) {
		if artifactID != pair.artifactID || !closed.CompareAndSwap(false, true) {
			return
		}
		setSettleFailures(pair.taskA, artifactID, maxSettleFailures-1)
		go func() { _ = pair.taskA.srv.CloseRoom(artifactID, true) }()
		if err := testwait.InHelper(t.Name(), "task A's room to close", func() bool { return pair.taskA.srv.GetDoc(artifactID) != room }); err != nil {
			t.Error(err)
		}
	}
	pair.taskA.settle = 20 * time.Millisecond
	pair.taskA.scheduleSettle(pair.artifactID)
	waitFor(t, wait, "the document whose room closed under its settlement's catch-up to settle", func() bool {
		owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
		return err == nil && !owed
	})
	if !closed.Load() {
		t.Fatal("no settlement reached its catch-up holding the document's lock")
	}
	if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions+1 {
		t.Fatalf("latest version = %d after the retried settlement, want %d", now, versions+1)
	}
	if markdown, _ := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") {
		t.Fatalf("the settled version = %q, want it to hold task B's paragraph", markdown)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("task A's room failed: %v", err)
	}
}

// A settlement from a room behind the head keeps its room, catches it up and writes no version
// while this process still has work in flight on it - an open live write, which arms the
// settlement when it ends, or an append the room's persistence has not stored, whose settlement is
// armed again - and once the work is done the document settles both processes' text at the head.
// A shutdown's settlement catches its room up and settles it then and there, since nothing about
// the room is left for the next process.
func TestASettlementFromARoomBehindTheHeadKeepsItsRoomWithWorkInFlightOnIt(t *testing.T) {
	t.Parallel()
	for _, inFlight := range []struct {
		name string
		hold func(t *testing.T, pair processPair) (end func())
	}{
		{"an open live write", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Fatalf("open a live write on task A's room: %v", err)
			}
			return func() { pair.taskA.finishLiveWrite(write) }
		}},
		{"an append its persistence has not stored", func(t *testing.T, pair processPair) func() {
			var once sync.Once
			var state *roomState
			pair.taskA.afterSettleLock = func(room string) {
				once.Do(func() {
					state = pair.taskA.room(room)
					state.durableAppends.Add(1)
				})
			}
			return func() {
				if state == nil {
					t.Fatal("the settlement never reached its gate, so no append was put in flight")
				}
				state.durableAppends.Add(-1)
			}
		}},
		{"a shutdown", func(t *testing.T, pair processPair) func() {
			pair.taskA.shutdownRooms.Store(pair.artifactID, struct{}{})
			testcleanup.Add(t, func() { pair.taskA.shutdownRooms.Delete(pair.artifactID) })
			return nil
		}},
	} {
		t.Run(inFlight.name, func(t *testing.T) {
			pair := newProcessPair(t)
			bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
			pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
			versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
			room := pair.taskA.srv.GetDoc(pair.artifactID)
			pair.taskA.settle = 20 * time.Millisecond
			end := inFlight.hold(t, pair)

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if pair.taskA.srv.GetDoc(pair.artifactID) != room {
				t.Fatal("the settlement closed task A's room")
			}
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("the settlement failed task A's room: %v", err)
			}
			if roomBehind(t, pair.taskA, pair.artifactID) {
				t.Fatal("task A's room is still behind the head after its settlement")
			}
			if end != nil {
				if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions {
					t.Fatalf("task A's settlement wrote version %d with work in flight on its room", now)
				}
				end()
			}
			waitFor(t, 30*time.Second, "the document to settle", func() bool {
				owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
				return err == nil && !owed
			})
			if markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") ||
				cursor != storedHead(t, pair.database, pair.artifactID) {
				t.Fatalf("the settled version = %q at cursor %d, want Bob's paragraph at the head %d",
					markdown, cursor, storedHead(t, pair.database, pair.artifactID))
			}
		})
	}
}

// A write that opens while a settlement runs moves the room's generation, which ends that
// settlement, so the write takes it over and arms it when the write ends - also when the write
// changed nothing, which publishes no update whose observer would arm one. Here the settlement
// meets the write at its gate, on a room behind the head that it catches up there: a settlement
// that handed itself to such a write only when it found the write still open left nothing armed
// for one that had ended, and the document stayed owed until the minute-old resumption came back
// for it. The first row is the control, a write still open; the second is the take-over of a
// settlement already running (settling).
func TestAWriteOpenedWhileASettlementRunsArmsItWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name string
		open func(t *testing.T, pair processPair) (end func())
	}{
		{"still open at the gate (control)", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Errorf("open a live write on task A's room: %v", err)
				return nil
			}
			return func() { pair.taskA.finishLiveWrite(write) }
		}},
		{"ended having changed nothing before the gate", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Errorf("open a live write on task A's room: %v", err)
				return nil
			}
			pair.taskA.finishLiveWrite(write)
			return nil
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			pair := newProcessPair(t)
			pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
			versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
			stale := pair.taskA.srv.GetDoc(pair.artifactID)
			pair.taskA.settle = 20 * time.Millisecond
			var once sync.Once
			var end func()
			pair.taskA.afterSettleLock = func(room string) {
				if room == pair.artifactID {
					once.Do(func() { end = writer.open(t, pair) })
				}
			}

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if end != nil {
				if live := pair.taskA.srv.GetDoc(pair.artifactID); live != stale {
					t.Fatal("the settlement closed task A's room with a write open on it")
				}
				if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions {
					t.Fatalf("task A's settlement wrote version %d with a write open on its room", now)
				}
				end()
			}
			waitFor(t, 30*time.Second, "the settlement the write took over to settle the document", func() bool {
				owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
				return err == nil && !owed
			})
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("task A's room failed: %v", err)
			}
			markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
			if !strings.Contains(markdown, "Bob's paragraph.") || cursor != storedHead(t, pair.database, pair.artifactID) {
				t.Fatalf("the settled version = %q at cursor %d, want Bob's paragraph at the head %d",
					markdown, cursor, storedHead(t, pair.database, pair.artifactID))
			}
		})
	}
}

// A write that opens as a settlement starts - its timer fired and its callback not yet past the
// generation it compares, or the last browser leaving and settleLastPeer having taken the timer -
// ends that settlement too, and takes it over though no timer is left to stop: a fired timer is
// still registered until its callback returns, and settleLastPeer counts its settlement running
// from the moment it takes the timer. Taking over only the timer it stopped, the write that changed
// nothing armed nothing, and the document stayed owed until the minute-old resumption.
func TestAWriteOpenedAsASettlementStartsArmsItWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name string
		fire func(t *testing.T, service *Service, artifactID string, browser *docstest.Peer)
	}{
		{"its timer fired", func(t *testing.T, service *Service, artifactID string, _ *docstest.Peer) {
			service.scheduleSettle(artifactID)
		}},
		{"the last browser left", func(t *testing.T, _ *Service, _ string, browser *docstest.Peer) {
			browser.Close()
		}},
	} {
		t.Run(start.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, server.Close)
			browser := connectPeer(t, server.URL, artifactID, "alice")
			waitFor(t, 10*time.Second, "the browser to join the document's room", func() bool {
				return service.srv.GetDoc(artifactID) != nil
			})
			editLiveTree(t, service, artifactID, replaceRun("before", "after"))
			waitForLandedAppends(t, service, artifactID)
			if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || !owed {
				t.Fatalf("the document owes a settlement = %v (%v), want true", owed, err)
			}
			versions := latestVersionNumber(t, service, artifactID)

			var once sync.Once
			service.beforeSettleStart = func(room string) {
				if room != artifactID {
					return
				}
				once.Do(func() {
					write, err := service.openLiveWrite(context.Background(), &Ledger{}, artifactID)
					if err != nil {
						t.Errorf("open a live write as the settlement starts: %v", err)
						return
					}
					service.finishLiveWrite(write)
				})
			}
			service.settle = 20 * time.Millisecond
			state := service.room(artifactID)
			state.mu.Lock()
			armed := service.isSettleTimerArmed(state.settle)
			state.mu.Unlock()
			if !armed {
				t.Fatal("the edit armed no settlement, so no settlement starts for a write to take over")
			}

			start.fire(t, service, artifactID, browser)
			waitFor(t, 10*time.Second, "the settlement the write took over to settle the document", func() bool {
				owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
				return err == nil && !owed
			})
			if now := latestVersionNumber(t, service, artifactID); now != versions+1 {
				t.Fatalf("the document's latest version is %d, want %d: one settlement of the edit", now, versions+1)
			}
		})
	}
}
