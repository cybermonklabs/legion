package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Two envoy-dispatch processes serve one Postgres, and a room resident in one of them takes the
// updates the other appends only through its catch-up (catchUpRoom, room_catch_up_test.go), so
// between that append and its catch-up the room stands behind the durable head. Everything a
// process renders from such a room - a settlement's version and its ask reconciliation, an
// upload's replacement, an agent's edit - would be written over text that process has not seen,
// so every derived write is refused while the room's cursor is not the durable head
// (ErrRoomBehindHead, appendDerived): a settlement catches the room up under its lock first, and a
// write that can be made on the stored document instead is (coldFork). A browser's own delta is
// admitted from such a room (appendBrowser). A room whose stored history was replaced under it is
// closed and reloaded. The tests here drive each of those paths through two services on one
// database, as production's two tasks are; none of them runs room sync, so a room catches up only
// where a test or a settlement makes it.

// roomBehind reports whether service's room for artifactID stands behind the document's head.
func roomBehind(t *testing.T, service *Service, artifactID string) bool {
	t.Helper()
	return rowsBehind(t, service, artifactID) != 0
}

// rowsBehind is how many versions service's room for artifactID stands short of the document's
// head.
func rowsBehind(t testing.TB, service *Service, artifactID string) int64 {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room is resident")
	}
	cursor := service.cursorOf(live)
	if cursor == nil {
		t.Fatal("the resident room lists no cursor")
	}
	return storedHead(t, service.store, artifactID) - cursor.heldThrough()
}

// storedHead is the document's durable head, the version its stored history stands at.
func storedHead(t testing.TB, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	return head
}

// savedVersion is the number of the document's latest saved version, the one a rebuild from it
// goes back to.
func savedVersion(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the document's latest saved version: %v", err)
	}
	return number
}

// storedMarkdown is the stored document's rendering, the one every reload of it reads.
func storedMarkdown(t testing.TB, database *store.Store, artifactID string) string {
	t.Helper()
	markdown, err := renderTree(persistedProofTree(t, database, artifactID))
	if err != nil {
		t.Fatalf("render the stored document: %v", err)
	}
	return markdown
}

// latestVersionOf is the document's latest version: its markdown and the update cursor it records,
// past which a later settlement looks for content changes (contentChangedSinceVersion).
func latestVersionOf(t *testing.T, database *store.Store, artifactID string) (markdown string, cursor int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown, doc_update_version from artifact_versions
		where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown, &cursor); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	return markdown, cursor
}

// requireRoomStillWrites fails unless service's room can still make a durable write: a browser's
// edit on it reaches the store. The gate refuses the append of a room whose stored history was
// replaced, so this shows a room left unable to write. A room that stood at the head before the
// edit must stand there after it too: an append its cursor missed leaves the room behind, refusing
// its every derived write, until a catch-up reads back from the store an update the room already
// holds.
func requireRoomStillWrites(t *testing.T, service *Service, artifactID string, connection uint64) {
	t.Helper()
	text := fmt.Sprintf("Writing again as peer %d.", connection)
	before := storedHead(t, service.store, artifactID)
	atHead := service.srv.GetDoc(artifactID) != nil && !roomBehind(t, service, artifactID)
	editAsConnectedPeer(t, service, artifactID, connection,
		model.Actor{Kind: "user", ID: fmt.Sprintf("peer-%d", connection)}, appendBlocks(t, text+"\n"))
	deadline := time.Now().Add(roomWait(t))
	for time.Now().Before(deadline) {
		if strings.Contains(storedMarkdown(t, service.store, artifactID), text) {
			if head := storedHead(t, service.store, artifactID); head <= before {
				t.Fatalf("the room's edit is stored at head %d, want one past %d", head, before)
			}
			waitForLandedAppends(t, service, artifactID)
			if atHead && roomBehind(t, service, artifactID) {
				t.Fatal("the room stood at the head before its edit and behind it after: its cursor missed its own append")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the room's edit %q never reached the store (room failure: %v): its append was refused",
		text, service.roomFailure(artifactID))
}

// A settlement from a room behind the head catches that room up under the document's lock it
// holds, and the room stays: the same instance, not failed, at the head. The rows it applied are a
// content change, which arms the settlement again, so this one writes no version and clears no
// pending settlement, and the one it armed versions every update, this process's and the other's,
// at the head, crediting the other process's author. Without the gate task A's settlement would
// version its own room's text alone, record doc_update_version at a head that includes task B's
// update, and delete the doc_settlements_pending row that says the work is still owed: task B's
// words would then be past no cursor any later settlement looks behind (corruptions 1 and 2 of the
// two-process audit). Without the catch-up the refusal could only close the room, or count
// failures against it until it failed.
func TestASettlementFromARoomBehindTheHeadCatchesItUpAndTheNextSettlesBoth(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	// Task A's room has an unversioned change of its own, so a settlement of it writes a version;
	// then task B's edit leaves it behind the head.
	editAsConnectedPeer(t, pair.taskA, pair.artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	pair.leaveTaskABehind(t, 2, bob, "Bob's paragraph.\n")
	versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
	room := pair.taskA.srv.GetDoc(pair.artifactID)

	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("the settlement failed task A's room: %v", err)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("the settlement replaced task A's room rather than catching it up")
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room is still behind the head after its settlement")
	}
	if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions {
		markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
		t.Fatalf("the settlement that caught its room up wrote version %d: %q at cursor %d", now, markdown, cursor)
	}
	if owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement = %v (%v), want true", owed, err)
	}

	pair.taskA.settle = 20 * time.Millisecond
	pair.taskA.scheduleSettle(pair.artifactID)
	waitFor(t, 30*time.Second, "the settlement the catch-up armed to settle the document", func() bool {
		owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
		return err == nil && !owed
	})
	if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions+1 {
		t.Fatalf("latest version = %d after the armed settlement, want %d", now, versions+1)
	}
	markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
	for _, want := range []string{"Alice's paragraph.", "Bob's paragraph."} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("the settled version = %q, want it to hold %q", markdown, want)
		}
	}
	if head := storedHead(t, pair.database, pair.artifactID); cursor != head {
		t.Fatalf("the settled version records update cursor %d, want the head %d", cursor, head)
	}
	if authors := latestVersionAuthors(t, pair.taskA, pair.artifactID); !slices.Contains(authors, bob) || !slices.Contains(authors, alice) {
		t.Fatalf("the settled version lists %+v, want %s and %s", authors, alice.ID, bob.ID)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("task A's room failed: %v", err)
	}
}

// A settlement whose room a close retires while the settlement holds the document's lock to catch
// that room up to the head, a close that moves no room generation - ygo's idle sweep, the close of
// the room at its issue's reopen, a repeated close of a record that already reads closed; the test
// closes the room through ygo (CloseRoom), which moves none - finds the room gone (catchUpGone),
// and no load of the document follows to arm its settlement again: the timer that ran it was its
// only arming. It stops short (errRoomReplaced), its rollback lets the close finish, and its retry
// loads the room at the head and settles both processes' text.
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
		// The close runs on its own, as a close for the issue or the idle sweep does, and the
		// hook waits for the room to leave the server: what the close does once it has, it may do
		// under the document's lock this settlement holds.
		go func() { _ = pair.taskA.srv.CloseRoom(artifactID, true) }()
		deadline := time.Now().Add(wait)
		for pair.taskA.srv.GetDoc(artifactID) == room {
			if time.Now().After(deadline) {
				t.Error("task A's room was never closed")
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	// The hook stays in place, one-shot through the CAS, so nothing races the settlement that
	// reads it. The delay is written once, before the settlement it arms.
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
		// hold puts the work in flight before the settlement and returns what ends it, nil for
		// work that leaves the settlement to version the document itself.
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
			// After the settlement's own wait for durable appends, before its gate: an append
			// that starts there is the one this branch is for.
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

// The close of a replaced history closes the room instance it found on that history and no other:
// once that instance has been replaced - a settlement's own reload, or any other close and load -
// the room the document holds loaded at the head, and closing it by name would drop its browsers
// for nothing and take a write opening on it with it.
func TestACloseOfAReplacedHistoryClosesOnlyTheRoomItChecked(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.replaceTaskAsHistory(t)
	stale := pair.taskA.srv.GetDoc(pair.artifactID)
	if err := pair.taskA.Evict(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("evict task A's room: %v", err)
	}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("reload task A's room: %v", err)
	}
	replacement := pair.taskA.srv.GetDoc(pair.artifactID)

	closed, err := pair.taskA.closeRoomBehindHead(context.Background(), pair.artifactID, stale)
	if err != nil || closed {
		t.Fatalf("close the replaced room = %v, %v, want false and no error", closed, err)
	}
	if live := pair.taskA.srv.GetDoc(pair.artifactID); live != replacement {
		t.Fatal("the close of the replaced instance closed the room that replaced it")
	}
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 2)
}

// A close of a room whose stored history was replaced - a settlement's, or the catch-up's - closes
// the instance it checked and no other, however that instance goes before the close reaches it.
// ygo's idle sweep retires a room without the close gate, so the room can be retired, and a
// browser's or a read's load can replace it at the head, after the close checked it and before
// ygo looks the room up by name: ygo's CloseRoom then closed the replacement, dropping its
// browsers, and the reservation stayed on the state the replacement loaded onto, refusing every
// write on it as reloading. The replacement stays open and writable, and the document settles.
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
			// The room no longer holds the instance the close checked, and what replaced it loaded
			// at the head after that check, so the catch-up has its answer and arms no retry.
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
				// ygo's idle sweep, which takes no close gate, retires the room, and a load brings
				// the document back at the head.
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

// The close of a room whose stored history was replaced is the service's own, so a closed issue
// does not refuse it. The close runs inside a Server.Apply, and an injection a browser or an agent
// makes is refused once the document's issue is closed (allowInject): without the service's own
// mark on that context (withOwnerVerified), the close of a room whose issue closed between its load
// and the notification was refused ErrIssueClosed, and the room stayed resident with text the
// store no longer holds until its idle minute ran out. The issue closes in the database alone
// here, as a room this process holds sees an issue the other process closed.
func TestACloseOfAReplacedRoomIsNotRefusedByItsClosedIssue(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.replaceTaskAsHistory(t)
	stale := pair.taskA.srv.GetDoc(pair.artifactID)
	if _, err := pair.database.Pool.Exec(context.Background(),
		`update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the document's issue: %v", err)
	}

	closed, err := pair.taskA.closeRoomBehindHead(context.Background(), pair.artifactID, stale)
	if err != nil {
		t.Fatalf("close the closed issue's replaced room: %v", err)
	}
	if !closed {
		t.Fatal("the close of the closed issue's replaced room closed nothing")
	}
	waitForNoLiveDocument(t, pair.taskA, pair.artifactID)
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

	// The room is the one the close failed to close, and its writer slot is open again: the
	// reservation was lifted. The room's cursor is not the head, so the write takes the cold path
	// rather than the room's, which is what a write on a reserved room is refused before reaching
	// (errRoomReloading).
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

	// The write ends, and the same close closes the room: nothing else held it open.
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

// ygo closes no room another caller is inside: a browser's join, or an Apply - a write's publish,
// a read loading the room. The close of a room whose stored history was replaced meets one as it
// meets an open write: it closes nothing, arms a retry of the catch-up's own, lifts its
// reservation, so the caller inside keeps the room it is in and a write after it is not refused,
// and warns of nothing, since a browser joining the room is no fault. Once the caller has left,
// the same close closes the room.
func TestARoomOnAReplacedHistoryAnotherCallerIsInsideIsClosedOnceItLeaves(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := newProcessPairTo(t, logger)
	pair.replaceTaskAsHistory(t)
	mark := logs.Len()
	live := pair.taskA.srv.GetDoc(pair.artifactID)
	inside, leave := make(chan struct{}), make(chan struct{})
	applied := make(chan error, 1)
	go func() {
		applied <- pair.taskA.srv.Apply(withOwnerVerified(context.Background()), pair.artifactID, func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(inside)
			<-leave
		})
	}()
	<-inside
	leaveRoom := sync.OnceFunc(func() {
		close(leave)
		if err := <-applied; err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			t.Errorf("the Apply inside the room: %v", err)
		}
	})
	testcleanup.Add(t, leaveRoom)

	pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
	if pair.taskA.srv.GetDoc(pair.artifactID) != live {
		t.Fatal("the room was closed under the caller inside it")
	}
	if wake := pair.taskA.catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the attempt that found a caller inside the room armed no retry (wakeIn = %s)", wake)
	}
	state := pair.taskA.lockState(pair.artifactID)
	reloading := state.reloading
	pair.taskA.unlockState(pair.artifactID, state)
	if reloading {
		t.Fatal("the close held off by a caller inside the room left its reservation, which refuses every write")
	}
	if warned := logs.String()[mark:]; warned != "" {
		t.Errorf("the close held off by a caller inside the room warned:\n%s", warned)
	}

	leaveRoom()
	closed, err := pair.taskA.closeRoomBehindHead(context.Background(), pair.artifactID, live)
	if err != nil {
		t.Fatalf("close the room once the caller has left it: %v", err)
	}
	if !closed {
		t.Fatal("the close of the room the caller left closed nothing")
	}
	waitForNoLiveDocument(t, pair.taskA, pair.artifactID)
}

// A replaced room that is already another close's is an answer for the catch-up, not an attempt to
// try again: one that failed is closed and reloaded by its own eviction (evictFailed), and one a
// settlement has reserved is closed by that close or has the settlement armed again on it
// (reloadReplacedRoom). Either answers for the room, so the catch-up arms no retry for it.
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
				select {
				case <-done:
				case <-time.After(roomWait(t)):
					t.Fatal("the failed room's eviction never finished")
				}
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
			// The failure lands after the catch-up's close reserved the room and before its
			// Apply, which the failure refuses (allowInject). That refusal is no fault of the
			// close's: the failure's own eviction closes the room.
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
				select {
				case <-done:
				case <-time.After(roomWait(t)):
					t.Fatal("the failed room's eviction never finished")
				}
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

// A close reserved for one instance of a room does not answer for the instance that replaced it.
// A settlement's close reserves the room and holds the reservation until its close returns; ygo
// can retire the instance it checked meanwhile, and a browser's reconnect loads a replacement onto
// the same record, whose writer slot that reservation refuses. When the other process then
// replaces the stored history under the replacement too, the catch-up finds the record reserved.
// Taken as an answer, that left the replacement to a settlement the reservation's close re-arms,
// which does nothing once the document's issue has closed, and so to its reader leaving and the
// idle minute. The catch-up tries it again instead, and closes it once that close returns.
func TestARoomReservedForTheInstanceItReplacedIsTriedAgain(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	ctx := context.Background()
	catchUps := pair.taskA.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now }
	pair.replaceTaskAsHistory(t)
	first := pair.taskA.srv.GetDoc(pair.artifactID)
	// A browser that stays connected, as the reconnecting one does, holds the record across the
	// first instance's close.
	pair.taskA.addConnection(pair.artifactID, 99, model.Actor{Kind: "user", ID: "reader"})

	state := pair.taskA.lockState(pair.artifactID)
	reservation, reserved := pair.taskA.reserveRoomCloseLocked(pair.artifactID, state, first)
	pair.taskA.unlockState(pair.artifactID, state)
	if !reserved {
		t.Fatal("the first instance could not be reserved, so nothing here is tested")
	}
	if err := pair.taskA.Evict(ctx, pair.artifactID); err != nil {
		t.Fatalf("retire the first instance: %v", err)
	}
	if err := pair.taskA.warmLiveDocument(ctx, pair.artifactID); err != nil {
		t.Fatalf("load the replacement: %v", err)
	}
	replacement := pair.taskA.srv.GetDoc(pair.artifactID)
	if replacement == nil || replacement == first {
		t.Fatal("no replacement loaded, so nothing here is tested")
	}
	replaceStoredHistory(t, pair.database, pair.artifactID, "First.\n\nSecond.\n\nBob types again.\n")

	catchUps.catchUp(ctx, pair.artifactID)
	if pair.taskA.srv.GetDoc(pair.artifactID) != replacement {
		t.Fatal("the replacement was closed under the reservation for the instance before it")
	}
	if wake := catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the catch-up took the reservation for the instance before as an answer (wakeIn = %s)", wake)
	}

	// The reserving close returns, having closed nothing of its own, and the retry the catch-up
	// armed closes the replacement.
	if closed, err := pair.taskA.closeReservedRoom(ctx, reservation); err != nil || closed {
		t.Fatalf("the close reserved for the first instance = %v, %v, want false and no error", closed, err)
	}
	now = now.Add(catchUps.wakeIn())
	catchUps.woke(ctx)
	waitForNoLiveDocument(t, pair.taskA, pair.artifactID)
	if wake := catchUps.wakeIn(); wake != 0 {
		t.Fatalf("the catch-up left a retry armed (wakeIn = %s) once it closed the replacement", wake)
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
	// ygo's sweeper reads the timeout when the first room starts it, so it is set before any room:
	// a room idle for a second is retired at the next sweep, which then runs every second.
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

	const sweepBudget = 30 * time.Second
	var holdErr error
	var heldThrough bool
	service.afterRoomClosePinned = func(room string) {
		browser.Close()
		// The service forgets the browser once ygo's teardown of it has returned, which is after
		// that teardown stamped the room idle.
		for deadline := time.Now().Add(10 * time.Second); connected() != 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				holdErr = errors.New("the browser's leaving was never torn down")
				return
			}
		}
		if err := service.warmLiveDocument(context.Background(), sentinel); err != nil {
			holdErr = fmt.Errorf("load the sentinel document's room: %w", err)
			return
		}
		for deadline := time.Now().Add(sweepBudget); service.srv.GetDoc(sentinel) != nil; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				holdErr = fmt.Errorf("the idle sweep did not retire the sentinel room within %v", sweepBudget)
				return
			}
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
		// open runs inside the settlement, after it read its generation and before its gate, and
		// returns what ends the write, or nil for a write that has ended already.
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
		// fire starts the settlement the write meets, its timer armed an hour out.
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

			// From here every settlement runs within 20 ms of being armed; the one armed now is
			// the hour-long timer the edit armed. The hook opens a write as the settlement starts.
			// The state lock the timer check takes orders the delay's write and the hook's before
			// the settlement's goroutines read them: settleLastPeer takes that lock before it
			// settles, and a timer armed after it runs after it, while a browser's leaving reaches
			// the server only through its socket, which orders nothing.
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

// A named version on a process whose room stands behind the head records the stored document,
// which holds the other process's paragraph, at the head it records. Rendered from the room it
// recorded text missing Bob's paragraph at a cursor saying it held it, so no later settlement saw
// those words past that cursor (INFRA-218; corruption 1 of INFRA-66, on the version path).
func TestANamedVersionFromARoomBehindTheHeadRecordsTheStoredDocument(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	versioner := model.Actor{Kind: "session", ID: "versioner-a"}
	version := commitNamedVersion(t, pair.taskA, pair.artifactID, versioner)
	markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
	if stored := storedMarkdown(t, pair.database, pair.artifactID); markdown != stored {
		t.Fatalf("task A's named version = %q, want the stored document %q", markdown, stored)
	}
	if head := storedHead(t, pair.database, pair.artifactID); cursor != head {
		t.Fatalf("task A's named version records update cursor %d, want the head %d", cursor, head)
	}
	if !slices.Equal(version.Authors, []model.Actor{versioner, bob}) {
		t.Fatalf("task A's named version lists %+v, want %+v and %+v", version.Authors, versioner, bob)
	}
}

// A browser edit a room behind the head takes is not listed on a version that room's process names
// while the edit is in flight: the version is rendered from the stored document, which does not
// hold the edit, so it lists none of the room's in-flight credits, and the edit's append, which
// the gate admits from the room behind the head, records its author for the next version. Listed
// from the room's in-flight credits, alice was listed on that version and again on the one holding
// her stored edit.
func TestAnEditInFlightOnARoomBehindTheHeadIsListedOnlyOnceItIsStored(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	inFlight := commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	if slices.Contains(inFlight.Authors, alice) {
		t.Fatalf("the version named while alice's edit was in flight lists %+v, want no alice: the version does not hold her edit", inFlight.Authors)
	}
	if markdown, _ := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") || strings.Contains(markdown, "Alice's paragraph.") {
		t.Fatalf("the version named while alice's edit was in flight = %q, want Bob's paragraph and not Alice's", markdown)
	}

	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
	commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "sweeper-a"})
	for _, author := range []model.Actor{alice, bob} {
		if listed := countVersionAuthor(t, pair.database, pair.artifactID, author); listed != 1 {
			t.Errorf("%s is listed on %d versions, want exactly one", author.ID, listed)
		}
	}
	if owed := pendingAuthorRows(t, pair.database, pair.artifactID); len(owed) != 0 {
		t.Errorf("pending authors after the last version = %+v, want none", owed)
	}
}

// A transaction whose own write takes the cold path because its room is behind the head lists none
// of that room's in-flight credits on the version it writes: the version is rendered from the
// stored document and the transaction's write, neither of which holds the in-flight edit, and that
// edit's append, admitted from the room behind the head, records its author for the next version.
// Listed from the room's in-flight credits, alice was listed on the transaction's version and again
// on the one holding her stored edit.
func TestAColdWritesVersionListsNoneOfItsRoomsEditsInFlight(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	writeThroughLedger(t, pair.taskA, pair.artifactID, agent, "Agent's paragraph.\n", withNamedVersion)
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
	if !strings.Contains(markdown, "Bob's paragraph.") || !strings.Contains(markdown, "Agent's paragraph.") || strings.Contains(markdown, "Alice's paragraph.") {
		t.Fatalf("the cold write's version = %q, want Bob's and the agent's paragraphs and not Alice's", markdown)
	}
	if head := storedHead(t, pair.database, pair.artifactID); cursor > head {
		t.Fatalf("the cold write's version records update cursor %d, past the head %d", cursor, head)
	}
	if authors := latestVersionAuthors(t, pair.taskA, pair.artifactID); slices.Contains(authors, alice) || !slices.Contains(authors, agent) || !slices.Contains(authors, bob) {
		t.Fatalf("the cold write's version lists %+v, want %s and %s and no %s", authors, agent.ID, bob.ID, alice.ID)
	}

	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
	commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "sweeper-a"})
	for _, author := range []model.Actor{alice, bob} {
		if listed := countVersionAuthor(t, pair.database, pair.artifactID, author); listed != 1 {
			t.Errorf("%s is listed on %d versions, want exactly one", author.ID, listed)
		}
	}
	if owed := pendingAuthorRows(t, pair.database, pair.artifactID); len(owed) != 0 {
		t.Errorf("pending authors after the last version = %+v, want none", owed)
	}
}

// An open ask whose block only the other process's room held when its settlement began is not
// retracted: the settlement catches its room up before it reconciles anything, so the tree it
// reconciles on holds the block. Without the gate task A's stale tree holds no such block, and
// reconcileAskBlocks retracts the ask and publishes its `ask.resolved` event, over a question
// nobody answered (corruption 3 of the two-process audit).
func TestAnOpenAskIsNotRetractedByASettlementFromARoomBehindTheHead(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, bob,
		appendBlocks(t, ":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if state := askState(t, pair.database, pair.artifactID, "bob-ask"); state != "open" {
		t.Fatalf("the ask task B settled is %q, want open", state)
	}
	if behind := roomBehind(t, pair.taskA, pair.artifactID); !behind {
		t.Fatal("task A's room stands at the head after task B's ask block, so nothing here is tested")
	}

	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if state := askState(t, pair.database, pair.artifactID, "bob-ask"); state != "open" {
		t.Fatalf("the ask is %q after task A's settlement, want open", state)
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "Which transport?") {
		t.Fatalf("task A's room renders %q after its settlement, want the ask block it caught up", markdown)
	}
}

// askState is the state of the ask anchored to blockID of artifactID.
func askState(t *testing.T, database *store.Store, artifactID, blockID string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select state from asks where block_artifact_id = $1 and block_id = $2
	`, artifactID, blockID).Scan(&state); err != nil {
		t.Fatalf("read the ask anchored to %s: %v", blockID, err)
	}
	return state
}

// An upload from a room behind the head is rendered from the stored document, so the document it
// leaves is the one its version records. Without the gate the replacement is computed on the stale
// fork, which never held task B's paragraph: the replacement deletes what the fork held and the
// paragraph survives the merge, so the stored document holds text the version does not
// (corruption 6 of INFRA-66).
func TestAnUploadFromARoomBehindTheHeadReplacesTheStoredDocument(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	const uploaded = "First.\n\nSecond, uploaded on task A.\n"
	uploadOn(t, pair.taskA, pair.artifactID, uploaded, model.Actor{Kind: "session", ID: "uploader-on-task-a"})
	markdown, _ := latestVersionOf(t, pair.database, pair.artifactID)
	if markdown != uploaded {
		t.Fatalf("the upload's version = %q, want %q", markdown, uploaded)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); stored != uploaded {
		t.Fatalf("the stored document after the upload = %q, want %q: the upload replaced a document it had not read", stored, uploaded)
	}
}

// An agent's edit whose room is behind the head is made on the stored document and succeeds: the
// cold path is what keeps the gate from answering 503 for a write this process can still make
// correctly. The edit lands beside task B's paragraph, which the room it would otherwise have
// forked never held (corruption 7 of INFRA-66: a write made over text its writer never saw).
func TestAnEditFromARoomBehindTheHeadTakesTheColdPathAndSucceeds(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's edit on a room behind the head: %v", err)
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document after the edit = %q, want it to hold %q", stored, want)
		}
	}
}

// A write made on the stored document while its room stands behind the head reaches the room, and
// the room's browser, after the update it was built on, which the room lacked: the publish catches
// the room up to the version before the write's first and broadcasts that before the write
// (catchUpBeforePublish). The write inserts after task B's paragraph, so its items name items of
// that paragraph: applied first, the room holds them pending and sends them nobody, and nothing
// here runs room sync, so no other catch-up would deliver the paragraph. The publish reads the
// store once for it, and not at all for a second write made once the room stands at the head.
// What the room and its browser held back of the first write is logged (heldBack). A subtest makes
// the same write with the publish's catch-up switched off (skipPublishCatchUp), and two more move a
// list item with and without it (moveOverAMissedLetter). Each judges the room's pending stats:
// without the catch-up the insert's room holds the write's items pending, and the move's room the
// delete of the letter the move copied. The move is what the catch-up is for, a structural write
// the room can take in without the update it was built on, so its subtests also judge which of the
// two the browser rendered first.
func TestAWriteFromARoomBehindTheHeadReachesItsBrowserAfterTheUpdateItWasBuiltOn(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	var reads atomic.Int64
	pair.taskA.catchUps.afterRead = func(string) { reads.Add(1) }
	browser := browserOnTaskA(t, pair)
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")

	insert := func(markdown, after string) {
		t.Helper()
		if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", Markdown: markdown, After: after},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
			t.Fatalf("an agent's insert of %q on task A: %v", markdown, err)
		}
		if room := pair.taskA.srv.GetDoc(pair.artifactID); room != nil && parks(room) {
			pending := room.PendingStats()
			t.Fatalf("task A's room holds %d items and %d delete ranges it cannot place after the publish of %q: "+
				"it applied the write before the stored update it was built on", pending.Items, pending.DeleteRanges, markdown)
		}
		stored := storedMarkdown(t, pair.database, pair.artifactID)
		waitFor(t, roomWait(t), "the browser on task A to render the stored document or to hold an update it cannot place", func() bool {
			return peerMarkdown(browser) == stored || parks(browser.Doc)
		})
		if pending := browser.Doc.PendingStats(); parks(browser.Doc) {
			t.Fatalf("the browser on task A holds %d items and %d delete ranges it cannot place after the insert of %q: "+
				"the write reached it before the stored update it was built on; its copy renders %q",
				pending.Items, pending.DeleteRanges, markdown, peerMarkdown(browser))
		}
	}
	receipts := recordReceipts(browser, "Bob's paragraph.", "Agent's paragraph.")
	insert("Agent's paragraph.", "Bob's paragraph.")
	t.Logf("with the catch-up: %v", receipts.end(roomPending(pair.taskA, pair.artifactID)))
	if got := reads.Load(); got != 1 {
		t.Fatalf("the publish of a write from a room behind the head read the store %d times, want 1", got)
	}
	insert("Agent's second paragraph.", "Agent's paragraph.")
	if got := reads.Load(); got != 1 {
		t.Fatalf("the publish of a write from a room at the head read the store %d more times, want none", got-1)
	}

	t.Run("without the catch-up", func(t *testing.T) {
		pair := newProcessPair(t)
		pair.taskA.skipPublishCatchUp = true
		browser := browserOnTaskA(t, pair)
		pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
		receipts := recordReceipts(browser, "Bob's paragraph.", "Agent's paragraph.")
		if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
			t.Fatalf("an agent's insert on task A with the publish's catch-up off: %v", err)
		}
		held := catchUpAndRecord(t, pair, browser, receipts)
		t.Logf("without the catch-up: %v", held)
		if held.room.Items == 0 {
			t.Fatalf("with the publish's catch-up off, task A's room held no items pending once the publish of a write naming "+
				"task B's paragraph, which it lacks, returned: the room-side reading finds nothing the catch-up prevents (%v)", held)
		}
	})

	t.Run("a moved list item with the catch-up", func(t *testing.T) {
		held := moveOverAMissedLetter(t, false)
		if held.writeFirst {
			t.Fatalf("the browser on task A rendered the moved copy of Carol's item before her letter where she typed it, update by update %q: "+
				"the copy reached it before the update it was built on", held.frames)
		}
		if held.room.Items > 0 || held.room.DeleteRanges > 0 {
			t.Fatalf("task A's room held %d items and %d delete ranges pending once the publish returned: "+
				"it applied the move before Carol's letter it was built on", held.room.Items, held.room.DeleteRanges)
		}
	})
	t.Run("a moved list item without the catch-up", func(t *testing.T) {
		held := moveOverAMissedLetter(t, true)
		if !held.writeFirst {
			t.Fatalf("with the publish's catch-up off, the browser on task A did not render the moved copy before Carol's letter "+
				"(update by update %q; the room held %d items and %d delete ranges pending once the publish returned): "+
				"nothing overtook her update, so the catch-up prevents nothing here", held.frames, held.room.Items, held.room.DeleteRanges)
		}
		if held.room.DeleteRanges == 0 {
			t.Fatalf("with the publish's catch-up off, task A's room held no delete ranges pending once the publish of a move "+
				"deleting Carol's letter, which it lacks, returned: the room-side reading finds nothing the catch-up prevents (%v)", held)
		}
	})
}

// moveOverAMissedLetter makes the structural write the publish's catch-up is for, on a pair of its
// own, with the catch-up switched off where skip says. Carol, a browser on task B, types a letter
// into a list item, which leaves task A's room one row behind, and an agent then moves that item
// through the API on task A. The move is made on the stored document (coldFork), which holds her
// letter, and writes the item again as types of its own, her letter among their text, deleting the
// item it copied (TestAPIMoveReplacesOnlyMovedYjsTypes). So the room can take the copy in without
// her update, holding only the delete of her letter pending, and the publish broadcasts what the
// room took in. A page's structural carry (packages/proof-editor) that meets the copy before her
// letter can misread it. It answers what the write left the room and alice's browser on task A
// holding back, recorded until the browser renders the stored document.
func moveOverAMissedLetter(t *testing.T, skip bool) heldBack {
	t.Helper()
	pair := newSeededProcessPair(t, "Intro.\n\n- KFIRST\n- KTARGET\n- KLAST\n")
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	pair.taskA.skipPublishCatchUp = skip
	item := listItemBlockID(t, persistedProofTree(t, pair.database, pair.artifactID), "KTARGET")
	browser := browserOnTaskA(t, pair)
	carol := pair.openReader(t, pair.serverB, "carol")
	text := xmlTextWithPrefix(t, carol.Doc.GetXmlFragment(fragmentName), "KTARGET")
	if _, err := carol.Send(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "X", nil) }); err != nil {
		t.Fatalf("Carol's letter on task B: %v", err)
	}
	waitFor(t, roomWait(t), "Carol's letter to be stored", func() bool {
		return storedHoldsPeerEdit(t, pair.database, pair.artifactID, carol.Doc)
	})
	if behind := rowsBehind(t, pair.taskA, pair.artifactID); behind != 1 {
		t.Fatalf("task A's room stands %d rows behind the head after Carol's letter, want 1", behind)
	}
	receipts := recordReceipts(browser, "- KTARGETX\n- KLAST", "- KLAST\n- KTARGETX")
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "move", Block: item, After: "KLAST"},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's move of Carol's list item on task A: %v", err)
	}
	held := catchUpAndRecord(t, pair, browser, receipts)
	t.Logf("%v; the browser rendered, update by update: %q", held, held.frames)
	return held
}

// catchUpAndRecord ends receipts' record of a write whose publish has just returned, with what task
// A's room held pending then, once the browser renders the stored document. Nothing here runs room
// sync, so an update task A's room lacks reaches it only through a catch-up of its own: this runs
// the one the follower would run next. Its batch is sent the browser behind every frame the publish
// sent, so once the browser renders the stored document it has applied whatever the publish sent
// it.
func catchUpAndRecord(t *testing.T, pair processPair, browser *docstest.Peer, receipts *browserReceipts) heldBack {
	t.Helper()
	room := roomPending(pair.taskA, pair.artifactID)
	pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	waitFor(t, roomWait(t), "the browser on task A to render the stored document or to hold an update it cannot place", func() bool {
		return peerMarkdown(browser) == stored || parks(browser.Doc)
	})
	return receipts.end(room)
}

// browserOnTaskA loads task A's room, connects alice's browser to it and waits for the document.
func browserOnTaskA(t *testing.T, pair processPair) *docstest.Peer {
	t.Helper()
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
	if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID), roomWait(t)); err != nil {
		t.Fatalf("the browser on task A never received the document: %v", err)
	}
	return browser
}

// heldBack is what a write's publish left a room and the room's browser holding back. room is
// what the room held pending once the publish returned. From just before the write until the
// browser rendered the stored document, frames is the browser's rendering after each update that
// changed its copy, items and deletes are the most items and delete ranges the copy held pending
// after any update it applied, and writeFirst says whether an update left the copy rendering the
// write before any update had left it rendering the update the write was built on.
type heldBack struct {
	room           crdt.PendingStats
	frames         []string
	items, deletes int
	writeFirst     bool
}

func (h heldBack) String() string {
	return fmt.Sprintf("the room held %d items and %d delete ranges pending once the publish returned; "+
		"the browser applied %d updates that changed its copy, held at most %d items and %d delete ranges pending after any update it applied, "+
		"and rendered the write before the update it was built on: %t",
		h.room.Items, h.room.DeleteRanges, len(h.frames), h.items, h.deletes, h.writeFirst)
}

// browserReceipts is the record recordReceipts keeps of one browser's copy.
type browserReceipts struct {
	mu      sync.Mutex
	held    heldBack
	sawBase bool
	stop    []func()
}

// recordReceipts records, from the call on, what browser's copy holds after each transaction that
// applies an update the room sent it: the items and delete ranges it holds pending, where an update
// that arrives before one it names waits, and, after each update that changes the copy, its
// rendering, and whether that update left the copy rendering written, the write, when neither it
// nor any update before it had left the copy rendering base, the update the write was built on.
// ygo runs both observers once the transaction has released the copy's lock, so each may read the
// copy; the copy's own reads (peerMarkdown) change nothing, so they reach only the first.
func recordReceipts(browser *docstest.Peer, base, written string) *browserReceipts {
	r := &browserReceipts{}
	r.stop = append(r.stop,
		browser.Doc.OnAfterTransaction(func(*crdt.Transaction) {
			pending := browser.Doc.PendingStats()
			r.mu.Lock()
			defer r.mu.Unlock()
			r.held.items = max(r.held.items, pending.Items)
			r.held.deletes = max(r.held.deletes, pending.DeleteRanges)
		}),
		browser.Doc.OnUpdate(func([]byte, any) {
			rendered := peerMarkdown(browser)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.held.frames = append(r.held.frames, rendered)
			r.sawBase = r.sawBase || strings.Contains(rendered, base)
			r.held.writeFirst = r.held.writeFirst || strings.Contains(rendered, written) && !r.sawBase
		}),
	)
	return r
}

// end stops the record and answers it, with room, what the room held pending once the publish
// returned.
func (r *browserReceipts) end(room crdt.PendingStats) heldBack {
	for _, stop := range r.stop {
		stop()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.held
	held.room = room
	return held
}

// roomPending is what service's resident room of artifactID holds pending, nothing where no room
// is resident.
func roomPending(service *Service, artifactID string) crdt.PendingStats {
	if room := service.srv.GetDoc(artifactID); room != nil {
		return room.PendingStats()
	}
	return crdt.PendingStats{}
}

// BenchmarkPublishCatchUp measures a committed write's publish (Ledger.publish, timed apart from
// the commit) on the real store, from a room at the version before the write's first (at-base) and
// from a room one row behind it (one-behind), each with the publish's catch-up
// (catchUpBeforePublish) and without it (skipPublishCatchUp). The row behind is a paragraph another
// process stores, and the write inserts after it, as
// TestAWriteFromARoomBehindTheHeadReachesItsBrowserAfterTheUpdateItWasBuiltOn's does, so a room
// that publishes it without the catch-up holds it pending. Each case serves its document from a
// service of its own, with alice's browser in the room, and brings the room back to the head after
// each publish, outside the timer. Each reports the publishes' percentiles in milliseconds and the
// store reads the publish's catch-up made per publish.
func BenchmarkPublishCatchUp(b *testing.B) {
	for _, room := range []struct {
		name   string
		behind bool
	}{{"at-base", false}, {"one-behind", true}} {
		for _, mode := range []struct {
			name string
			skip bool
		}{{"catch-up", false}, {"no-catch-up", true}} {
			b.Run(room.name+"/"+mode.name, func(b *testing.B) {
				fixture := newPublishFixture(b, mode.skip)
				var wantReads, reads int64
				if room.behind && !mode.skip {
					wantReads = 1
				}
				latencies := make([]time.Duration, 0, b.N)
				b.ReportAllocs()
				b.ResetTimer()
				for iteration := range b.N {
					b.StopTimer()
					after := "Second."
					if room.behind {
						after = fixture.storeARowTheRoomLacks(b, iteration)
					} else if behind := rowsBehind(b, fixture.service, fixture.artifactID); behind != 0 {
						b.Fatalf("the room stands %d rows behind the head before publish %d, want 0", behind, iteration)
					}
					ledger := fixture.commitInsert(b, fmt.Sprintf("Agent's paragraph %03d.", iteration), after)
					before := fixture.reads.Load()
					b.StartTimer()
					start := time.Now()
					ledger.publish()
					latencies = append(latencies, time.Since(start))
					b.StopTimer()
					ledger.Discard()
					got := fixture.reads.Load() - before
					if got != wantReads {
						b.Fatalf("publish %d's catch-up read the store %d times, want %d", iteration, got, wantReads)
					}
					reads += got
					fixture.service.catchUps.catchUp(context.Background(), fixture.artifactID)
					b.StartTimer()
				}
				b.StopTimer()
				reportLatencyPercentiles(b, latencies)
				b.ReportMetric(float64(reads)/float64(b.N), "catch-up-reads/op")
			})
		}
	}
}

// publishFixture is one case of BenchmarkPublishCatchUp: a document on a database of its own,
// served by a service whose room of it holds alice's browser.
type publishFixture struct {
	service    *Service
	artifactID string
	// reads counts the store reads the room's catch-ups make (catchUps.afterRead).
	reads atomic.Int64
}

// newPublishFixture seeds the document newProcessPair seeds, loads its room and connects alice's
// browser, on a service whose publishes skip their catch-up where skip says.
func newPublishFixture(b *testing.B, skip bool) *publishFixture {
	b.Helper()
	database := storetest.Open(b)
	artifactID := createIssueDocument(b, database, 1, "# First")
	// The service's lines, written beside the result lines, would split them for benchstat.
	service, server := newTestServiceInstanceOnClock(b, database, slog.New(slog.DiscardHandler), nil)
	seedServiceText(b, service, artifactID, "First.\n\nSecond.\n")
	fixture := &publishFixture{service: service, artifactID: artifactID}
	service.skipPublishCatchUp = skip
	service.catchUps.afterRead = func(string) { fixture.reads.Add(1) }
	service.afterPublishRefused = func(string) { b.Errorf("the room refused a publish, so its time is no publish's") }
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		b.Fatalf("load the room: %v", err)
	}
	browser := connectPeer(b, server.URL, artifactID, "alice")
	if err := browser.AwaitText(b, peerMarkdown, storedMarkdown(b, database, artifactID)); err != nil {
		b.Fatalf("alice's browser never received the document: %v", err)
	}
	return fixture
}

// storeARowTheRoomLacks stores a paragraph a browser appends to what the room holds as another
// process's append, which the room takes in only through a catch-up, and answers the paragraph.
func (f *publishFixture) storeARowTheRoomLacks(b *testing.B, iteration int) string {
	b.Helper()
	paragraph := fmt.Sprintf("Bob's paragraph %03d.", iteration)
	room := f.service.srv.GetDoc(f.artifactID)
	if room == nil {
		b.Fatal("the room is not resident")
	}
	_, update, err := peerEditUpdate(room, appendBlocks(b, paragraph+"\n"))
	if err != nil {
		b.Fatalf("make %q: %v", paragraph, err)
	}
	if _, err := NewPgVersioned(f.service.store).AppendUpdate(context.Background(), f.artifactID, update); err != nil {
		b.Fatalf("store %q: %v", paragraph, err)
	}
	if behind := rowsBehind(b, f.service, f.artifactID); behind != 1 {
		b.Fatalf("the room stands %d rows behind the head after %q is stored, want 1", behind, paragraph)
	}
	return paragraph
}

// commitInsert commits an agent's insert of markdown after the paragraph after, in a transaction
// joined as joinedWrite's is, and answers the transaction's ledger with its publish still to run
// (Ledger.commit).
func (f *publishFixture) commitInsert(b *testing.B, markdown, after string) *Ledger {
	b.Helper()
	ctx := context.Background()
	tx, err := f.service.store.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the write's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := f.service.Join(ctx, tx)
	if _, err := f.service.ApplyOps(joined, f.artifactID, []model.EditOp{
		{Op: "insert", Markdown: markdown, After: after},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		ledger.Discard()
		b.Fatalf("an agent's insert of %q: %v", markdown, err)
	}
	if err := ledger.commit(ctx); err != nil {
		b.Fatalf("commit the insert of %q: %v", markdown, err)
	}
	return ledger
}

// A catch-up the publish cannot read fails the room, and nothing else: the write is committed
// and answered as any other, and the room's browsers reconnect to the room that replaces it and
// sync the stored document, holding task B's paragraph and the write. The read fails here at its
// bound: the test holds every connection of task A's rooms pool from the publish's start, and moves
// the service's clock to the deadline the catch-up arms (publishCatchUpTimeout).
func TestAPublishWhoseCatchUpCannotReadFailsTheRoomAndKeepsTheWrite(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, fake)
	pair.taskA.settle = time.Hour
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
	if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID), roomWait(t)); err != nil {
		t.Fatalf("the browser on task A never received the document: %v", err)
	}
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")

	release, moved := func() {}, (<-chan struct{})(nil)
	pair.taskA.beforePublish = func(*liveWrite) {
		release = holdRoomsPool(t, pair.taskA)
		moved = moveAtArmed(t, fake, publishCatchUpTimeout)
	}
	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }

	_, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
	release()
	<-moved
	if err != nil {
		t.Fatalf("the write whose publish could not catch the room up: %v, want it answered as committed", err)
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document after the write = %q, want it to hold %q", stored, want)
		}
	}
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: its catch-up's read did not fail", got)
	}
	select {
	case <-browser.Ended:
	case <-time.After(roomWait(t)):
		t.Fatal("the browser's socket stayed open: the room whose publish could not catch up was not failed")
	}
	again := docstest.Dial(t, "ws"+strings.TrimPrefix(pair.serverA.URL, "http")+"/ws/doc/"+pair.artifactID+
		"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()), http.Header{"X-Dispatch-User": []string{"alice"}}, pair.artifactID, browser.Doc)
	if err := again.WaitForText(peerMarkdown, stored, roomWait(t)); err != nil {
		t.Fatalf("the browser reconnecting with the copy it kept never synced the stored document: %v", err)
	}
}

// holdRoomsPool takes every connection of service's rooms pool, which a publish's catch-up reads
// through (catchUpBeforePublish), and returns what gives them back.
func holdRoomsPool(t *testing.T, service *Service) (release func()) {
	t.Helper()
	rooms, err := service.store.Pool.Rooms()
	if err != nil {
		t.Fatalf("the service's rooms pool: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), roomWait(t))
	defer cancel()
	var held []interface{ Release() }
	for range rooms.Config().MaxConns {
		conn, err := rooms.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold the service's rooms pool: %v", err)
		}
		held = append(held, conn)
	}
	return func() {
		for _, conn := range held {
			conn.Release()
		}
		held = nil
	}
}

// moveAtArmed moves fake, from a goroutine, to the moment d past its present once a timer is
// armed there - the deadline a publish's catch-up arms on the service's clock (publishCatchUpTimeout)
// - and closes the channel it returns once it has, or once roomWait has passed without one.
func moveAtArmed(t *testing.T, fake *clocktest.Fake, d time.Duration) <-chan struct{} {
	armed := fake.Now().Add(d)
	moved := make(chan struct{})
	wait := roomWait(t)
	go func() {
		defer close(moved)
		for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, ok := fake.SetWhen(func(_ time.Time, pending []time.Time) (time.Time, bool) {
				return armed, slices.ContainsFunc(pending, func(at time.Time) bool { return !at.Before(armed) && at.Sub(armed) < time.Second })
			}); ok {
				return
			}
		}
	}()
	return moved
}

// unpublishedOf is the versions cursor holds back from catch-ups for a live write of its
// process not yet published (roomCursor.unpublished).
func unpublishedOf(cursor *roomCursor) []int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return slices.Clone(cursor.unpublished)
}

// A row another process stores after a committed write, while the write's publish is still to
// come, reaches the room's browser after the write: the write's versions are fenced on the room's
// cursor from its commit to its publish's end (fenceWrite), so a catch-up that runs in between
// applies nothing above them, and the publish's end asks for the catch-up that takes the row in
// (unfence). Without the fence that catch-up skips the write's own rows, which the cursor names
// from the commit on, and sends the later row first. The catch-up runs here inside the window, as
// the follower's can.
func TestARowStoredAfterAWriteReachesTheRoomsBrowserAfterTheWrite(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
	if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID), roomWait(t)); err != nil {
		t.Fatalf("the browser on task A never received the document: %v", err)
	}
	var mu sync.Mutex
	var rendered []string
	browser.Doc.OnUpdate(func([]byte, any) {
		markdown := peerMarkdown(browser)
		mu.Lock()
		rendered = append(rendered, markdown)
		mu.Unlock()
	})
	runCatchUps(t, pair.taskA)

	const later = "Bob's later paragraph."
	pair.taskA.beforePublish = func(*liveWrite) {
		editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, appendBlocks(t, later+"\n"))
		waitForLandedAppends(t, pair.taskB, pair.artifactID)
		pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
	}
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "First."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's insert on task A: %v", err)
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	if !strings.Contains(stored, later) {
		t.Fatalf("the stored document = %q, want task B's later paragraph", stored)
	}
	waitFor(t, roomWait(t), "the browser on task A to render the stored document", func() bool {
		return peerMarkdown(browser) == stored
	})
	mu.Lock()
	defer mu.Unlock()
	for _, markdown := range rendered {
		if strings.Contains(markdown, later) && !strings.Contains(markdown, "Agent's paragraph.") {
			t.Fatalf("the browser rendered %q: the row task B stored after the write reached it before the write", markdown)
		}
	}
}

// A committed write's fence goes however its publish ends - published, refused for a catch-up
// that could not read, ended by a panic, or refused for a catch-up in flight it gave up waiting
// for - and the room's catch-ups then reach the row another process stored after the write: a fence
// left on the room's cursor would stop them below the write for good. The wait for a catch-up in
// flight gives up at the publish's bound (catchUpLock.lockBefore): the follower's read has no
// deadline of its own, so an unbounded wait would hold the API request for as long as that read.
func TestAPublishLiftsItsFenceHoweverItEnds(t *testing.T) {
	t.Parallel()
	const later = "Bob's later paragraph."
	const thePanic = "test: the publish panics"
	for _, exit := range []struct {
		name    string
		refused bool
	}{
		{name: "published"},
		{name: "a catch-up that cannot read", refused: true},
		{name: "a panic"},
		{name: "a catch-up in flight it gives up waiting for", refused: true},
	} {
		t.Run(exit.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			pair := newProcessPairOnClock(t, nil, fake)
			pair.taskA.settle = time.Hour
			bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
			pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
			cursor := pair.taskA.cursorOf(pair.taskA.srv.GetDoc(pair.artifactID))
			var refused atomic.Int64
			pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }

			var fenced []int64
			release, moved := func() {}, (<-chan struct{})(nil)
			returned := make(chan struct{})
			var hung atomic.Bool
			pair.taskA.beforePublish = func(*liveWrite) {
				fenced = unpublishedOf(cursor)
				editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2, bob, appendBlocks(t, later+"\n"))
				waitForLandedAppends(t, pair.taskB, pair.artifactID)
				switch exit.name {
				case "a catch-up that cannot read":
					release = holdRoomsPool(t, pair.taskA)
					moved = moveAtArmed(t, fake, publishCatchUpTimeout)
				case "a panic":
					panic(thePanic)
				case "a catch-up in flight it gives up waiting for":
					gate := holdCatchUps(pair.taskA, pair.artifactID)
					gate.hold()
					go pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
					gate.awaitHeld(t, "task B's later row")
					release = gate.open
					moved = moveAtArmed(t, fake, publishCatchUpTimeout)
					// An unbounded wait for the catch-up in flight would hold the publish until
					// that catch-up ends, which this lets it do once the shared wait would give up.
					go func() {
						select {
						case <-returned:
						case <-time.After(roomWait(t)):
							hung.Store(true)
							gate.open()
						}
					}()
				}
			}
			var err error
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_, err = joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
					{Op: "insert", Markdown: "Agent's paragraph.", After: "First."},
				}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
			}()
			close(returned)
			release()
			if moved != nil {
				<-moved
			}
			if hung.Load() {
				t.Fatal("the publish waited for the catch-up in flight until the test released it, past its own bound")
			}
			switch {
			case exit.name == "a panic" && recovered != thePanic:
				t.Fatalf("the write's publish ended with %v, want the panic it raised", recovered)
			case exit.name != "a panic" && (recovered != nil || err != nil):
				t.Fatalf("the write = %v (panic %v), want it answered as committed", err, recovered)
			}
			if len(fenced) == 0 {
				t.Fatal("the write's versions were not fenced on the room's cursor during its publish, so nothing here is tested")
			}
			if got := refused.Load(); got != map[bool]int64{true: 1}[exit.refused] {
				t.Fatalf("the publish was refused %d times, want %d", got, map[bool]int64{true: 1}[exit.refused])
			}
			if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, "Agent's paragraph.") {
				t.Fatalf("the stored document = %q, want the committed write", stored)
			}
			// The room that stands now - the same one, or the one replacing a room the publish
			// failed - takes the later row in at its next catch-up.
			if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
				t.Fatalf("load task A's room: %v", err)
			}
			pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
			if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, later) {
				t.Errorf("task A's room renders %q after a catch-up, want task B's later row", markdown)
			}
			if left := unpublishedOf(cursor); len(left) > 0 {
				t.Errorf("the room's cursor still holds back versions %v after the publish ended", left)
			}
		})
	}
}

// A room still loading when a committed write is published is caught up before the write reaches
// it: its load can have read the store before a row the write was built on, so the publish waits
// for that load (warmLiveDocument) and catches the instance it left up to the write's base
// (catchUpBeforePublish). Applied as soon as the load ends, the write names items of a row the room
// lacks, and the room holds them pending; nothing here runs room sync, so no catch-up the load
// schedules delivers that row. The load is released a moment after the publish begins, long after
// the publish has looked for the room and found it loading.
func TestAPublishWaitsForARoomStillLoadingAndCatchesItUpFirst(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	load := pair.taskA.srv.OnLoadDocument
	pair.taskA.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == pair.artifactID {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return load(ctx, room, doc)
	}
	loaded := make(chan error, 1)
	go func() { loaded <- pair.taskA.warmLiveDocument(context.Background(), pair.artifactID) }()
	select {
	case <-entered:
	case <-time.After(roomWait(t)):
		t.Fatal("task A's room load never read the store")
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)

	pair.taskA.beforePublish = func(*liveWrite) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			close(release)
		}()
	}
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's insert while task A's room loads: %v", err)
	}
	if err := <-loaded; err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	if room == nil {
		t.Fatal("task A holds no room after its load")
	}
	if parks(room) {
		pending := room.PendingStats()
		t.Fatalf("task A's room holds %d items and %d delete ranges it cannot place after the publish: "+
			"the write reached it before task B's paragraph, which its load had not read", pending.Items, pending.DeleteRanges)
	}
	markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID)
	for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("task A's room renders %q, want it to hold %q", markdown, want)
		}
	}
}

// A catch-up whose rows hold a guarded part sends the room's peers the batch before it lands that
// part (applyRemoteBatch): ygo sends a landing as it commits (observeGuardedLandings), and its
// structs name what the batch carries, so a landing sent first would wait pending in every
// browser's copy. The batch is P's row and the guarded part U's (makeGuardedHistory): the browser
// takes P in alone, and then U.
func TestACatchUpSendsItsBatchBeforeTheGuardedPartItLands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p := NewPgVersioned(database)
	f := makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base)
	service, server := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	service.settle = time.Hour
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	browser := connectPeer(t, server.URL, room, "alice")
	if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, database, room), roomWait(t)); err != nil {
		t.Fatalf("the browser never received the document: %v", err)
	}
	var mu sync.Mutex
	var took [][]crdt.ClientID
	browser.Doc.OnUpdate(func(update []byte, _ any) {
		ranges, err := insertedRanges(update)
		if err != nil {
			t.Errorf("read what the browser took in: %v", err)
			return
		}
		var clients []crdt.ClientID
		for _, inserted := range ranges {
			if !slices.Contains(clients, inserted.client) {
				clients = append(clients, inserted.client)
			}
		}
		mu.Lock()
		took = append(took, clients)
		mu.Unlock()
	})

	// The other process stores both rows after the room loaded: the catch-up applies P's row as
	// its batch and lands U's guarded part.
	if _, err := p.AppendGuardedUpdate(ctx, room, f.update); err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, p, room, f.predecessor)
	if _, err := service.catchUpRoom(ctx, service.store.Pool, room, service.srv.GetDoc(room)); err != nil {
		t.Fatalf("catch the room up: %v", err)
	}
	waitFor(t, roomWait(t), "the browser to take in the landed text", func() bool {
		return strings.Contains(peerMarkdown(browser), "landed")
	})
	mu.Lock()
	defer mu.Unlock()
	const predecessor = crdt.ClientID(71)
	for _, clients := range took {
		if slices.Contains(clients, f.client) {
			t.Fatalf("the browser took in U's structs (client %d) before or with P's alone, in %v: the landing reached it before its batch", f.client, took)
		}
		if slices.Contains(clients, predecessor) {
			return
		}
	}
	t.Fatalf("the browser took in %v, want P's structs (client %d) alone first", took, predecessor)
}

// commitThenHangUp is joinedApplyOps on a request whose client hangs up the moment the write's
// transaction commits (afterLiveCommit), before its publish runs, as an unkeyed request's context
// ends when its client goes away.
func commitThenHangUp(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write's transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, ops, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("apply the write: %v", err)
	}
	service.afterLiveCommit = func(string) { cancel() }
	defer func() { service.afterLiveCommit = nil }()
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the write whose client hangs up after the commit: %v", err)
	}
}

// A client that hangs up the moment its write commits leaves the write's publish whole, whether
// the room stands at the head, behind it or is still loading: the publish takes no request
// context (Ledger.publish), so nothing of it ends with the client's, and no room is failed for
// the hang-up. Writes at the head are made eight times over: a catch-up mutex free for the taking
// must be taken whatever a context says (catchUpLock.lockBefore).
func TestAClientThatHangsUpAfterItsWriteCommitsLeavesThePublishWhole(t *testing.T) {
	t.Parallel()
	settled := func(t *testing.T, service *Service, artifactID string, refused *atomic.Int64, want ...string) {
		t.Helper()
		if got := refused.Load(); got != 0 {
			t.Fatalf("%d publishes were refused after their clients hung up, want none", got)
		}
		if err := service.roomFailure(artifactID); err != nil {
			t.Fatalf("the room failed after a client hung up: %v", err)
		}
		requireRoomHolds(t, service, artifactID, "the writes", want...)
	}
	t.Run("at the head", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		var refused atomic.Int64
		service.afterPublishRefused = func(string) { refused.Add(1) }
		var written []string
		for i := range 8 {
			paragraph := fmt.Sprintf("Agent's paragraph %d.", i)
			commitThenHangUp(t, service, artifactID, model.EditOp{Op: "insert", Markdown: paragraph, After: "First."})
			written = append(written, paragraph)
		}
		settled(t, service, artifactID, &refused, written...)
	})
	t.Run("behind the head", func(t *testing.T) {
		t.Parallel()
		pair := newProcessPair(t)
		pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
		var refused atomic.Int64
		pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
		commitThenHangUp(t, pair.taskA, pair.artifactID, model.EditOp{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."})
		settled(t, pair.taskA, pair.artifactID, &refused, "Bob's paragraph.", "Agent's paragraph.")
	})
	t.Run("still loading", func(t *testing.T) {
		t.Parallel()
		pair := newProcessPair(t)
		closeDocumentRoom(t, pair.taskA, pair.artifactID)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		load := pair.taskA.srv.OnLoadDocument
		pair.taskA.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
			if room == pair.artifactID {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			return load(ctx, room, doc)
		}
		loaded := make(chan error, 1)
		go func() { loaded <- pair.taskA.warmLiveDocument(context.Background(), pair.artifactID) }()
		select {
		case <-entered:
		case <-time.After(roomWait(t)):
			t.Fatal("task A's room load never read the store")
		}
		editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, appendBlocks(t, "Bob's paragraph.\n"))
		waitForLandedAppends(t, pair.taskB, pair.artifactID)
		var refused atomic.Int64
		pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
		pair.taskA.beforePublish = func(*liveWrite) {
			go func() {
				time.Sleep(200 * time.Millisecond)
				close(release)
			}()
		}
		commitThenHangUp(t, pair.taskA, pair.artifactID, model.EditOp{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."})
		if err := <-loaded; err != nil {
			t.Fatalf("load task A's room: %v", err)
		}
		settled(t, pair.taskA, pair.artifactID, &refused, "Bob's paragraph.", "Agent's paragraph.")
	})
}

// A publish that gives up on a catch-up of an instance the room has since replaced fails nothing:
// the replacement loaded from the store, which holds the write, and failing the room by name would
// fail that healthy replacement (errCatchUpRoomReplaced). Here the room stands behind the write's
// base, so the publish waits for a catch-up in flight on the room's instance, which fails and is
// replaced meanwhile, and gives up at its bound.
func TestAPublishThatGivesUpOnAReplacedRoomLeavesTheReplacementAlone(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, fake)
	pair.taskA.settle = time.Hour
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	old := pair.taskA.srv.GetDoc(pair.artifactID)
	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	gate := holdCatchUps(pair.taskA, pair.artifactID)
	testcleanup.Add(t, gate.open)
	replaced := make(chan *crdt.Doc, 1)
	pair.taskA.beforePublish = func(*liveWrite) {
		gate.hold()
		go pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
		gate.awaitHeld(t, "the write's commit")
		go func() {
			// The publish is waiting for the held catch-up's mutex long before this: the room
			// fails, is evicted and loads again from the store, and only then does the clock
			// reach the publish's bound.
			time.Sleep(200 * time.Millisecond)
			pair.taskA.failRoom(pair.artifactID, errors.New("test: the room fails while a publish waits for its catch-up"))
			_ = pair.taskA.awaitRoomRecovery(context.Background(), pair.artifactID)
			_ = pair.taskA.warmLiveDocument(context.Background(), pair.artifactID)
			replaced <- pair.taskA.srv.GetDoc(pair.artifactID)
			<-moveAtArmed(t, fake, publishCatchUpTimeout)
		}()
	}
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "First."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("the write whose room was replaced during its publish: %v", err)
	}
	gate.open()
	replacement := <-replaced
	if replacement == nil || replacement == old {
		t.Fatal("the room was not replaced while the publish waited, so nothing here is tested")
	}
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: it did not give up", got)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("the replacement room failed after the publish gave up on the room it replaced: %v", err)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != replacement {
		t.Fatal("the replacement room is gone after the publish gave up on the room it replaced")
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "Agent's paragraph.") {
		t.Fatalf("the replacement renders %q, want the committed write it loaded from the store", markdown)
	}
}

// holdNextLoad holds service's next load of artifactID's room in OnLoadDocument until release.
// Released, the load goes on, or with fail fails as a load whose stored history cannot be decoded
// does (failRoomLoad). entered is closed once the load is held, and cancelled reports whether the
// load's context had ended when it was released.
func holdNextLoad(t *testing.T, service *Service, artifactID string, fail error) (entered <-chan struct{}, release func(), cancelled func() bool) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	var ended atomic.Bool
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		held := false
		if room == artifactID {
			once.Do(func() { held = true })
		}
		if !held {
			return load(ctx, room, doc)
		}
		close(in)
		<-out
		ended.Store(ctx.Err() != nil)
		if fail == nil {
			return load(ctx, room, doc)
		}
		if record, ok := service.roomLoads.Load(room); ok {
			service.failRoomLoad(room, record.(*roomLoad), fail)
		}
		return fail
	}
	release = func() { released.Do(func() { close(out) }) }
	testcleanup.Add(t, release)
	return in, release, ended.Load
}

// writeWhileLoading runs an agent's insert after Bob's paragraph on task A, from a goroutine, and
// fails the test where it is not answered within roomWait, releasing the load it waits for.
func writeWhileLoading(t *testing.T, pair processPair, release func()) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("the write whose publish waited for a loading room: %v, want it answered as committed", err)
		}
	case <-time.After(roomWait(t)):
		release()
		t.Fatal("the publish waited for the room's load past its bound")
	}
}

// The held load reads before Bob's append, so it can lack a row the write's fork will hold.
func loadHeldBeforeAWrite(t *testing.T, fail error) (fake *clocktest.Fake, pair processPair, release func(), loaded <-chan error) {
	t.Helper()
	fake = clocktest.New(time.Now())
	pair = newProcessPairOnClock(t, nil, fake)
	pair.taskA.settle = time.Hour
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	var entered <-chan struct{}
	entered, release, _ = holdNextLoad(t, pair.taskA, pair.artifactID, fail)
	answer := make(chan error, 1)
	go func() { answer <- pair.taskA.warmLiveDocument(context.Background(), pair.artifactID) }()
	select {
	case <-entered:
	case <-time.After(roomWait(t)):
		t.Fatal("task A's room load never read the store")
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	return fake, pair, release, answer
}

// requireRoomHolds fails t unless service holds a room of artifactID after what, one that parks
// nothing and renders each of want.
func requireRoomHolds(t *testing.T, service *Service, artifactID, what string, want ...string) {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatalf("the service holds no room after %s", what)
	}
	if parks(live) {
		t.Fatalf("the room after %s holds items it cannot place", what)
	}
	markdown := liveMarkdownOf(t, service, artifactID)
	for _, paragraph := range want {
		if !strings.Contains(markdown, paragraph) {
			t.Fatalf("the room after %s renders %q, want it to hold %q", what, markdown, paragraph)
		}
	}
}

// A publish waits for a room still loading no longer than its bound (publishCatchUpTimeout), and
// then fails the room, as it fails one whose catch-up gives up: the load was under way at the
// write's commit, so it can have read the store before a row the write was built on, and its
// cursor names the write's versions (roomLoad.take), which its instance would never be sent. The
// write is kept and answered as committed, and the room that loads next holds the stored document.
// The load is held from before the write until the publish has given up.
func TestAPublishThatWaitsPastItsBoundForALoadingRoomFailsItAndKeepsTheWrite(t *testing.T) {
	t.Parallel()
	fake, pair, release, loaded := loadHeldBeforeAWrite(t, nil)

	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	moved := (<-chan struct{})(nil)
	pair.taskA.beforePublish = func(*liveWrite) { moved = moveAtArmed(t, fake, publishCatchUpTimeout) }
	writeWhileLoading(t, pair, release)
	<-moved
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: it did not give up on the load", got)
	}
	// The room's eviction waits for the load it holds (onLoadDocument), so the failure stands here.
	if err := pair.taskA.roomFailure(pair.artifactID); err == nil {
		t.Fatal("the room whose load the publish gave up on was not failed")
	}
	release()
	<-loaded
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	ctx, cancel := context.WithTimeout(context.Background(), roomWait(t))
	defer cancel()
	if err := pair.taskA.awaitRoomRecovery(ctx, pair.artifactID); err != nil {
		t.Fatalf("the failed room never recovered: %v", err)
	}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room again: %v", err)
	}
	markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID)
	for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document after the write = %q, want it to hold %q", stored, want)
		}
		if !strings.Contains(markdown, want) {
			t.Fatalf("task A's room renders %q after the give-up, want it to hold %q", markdown, want)
		}
	}
}

// A publish that gives up waiting for a load that began after its write's commit fails nothing:
// that load reads the store, which holds the write, and failing the room by name would fail it
// (errCatchUpRoomReplaced, loadedSince). Here the load under way at the commit fails before the
// publish, the room recovers, and the publish waits for the next load, held past its bound.
func TestAPublishThatGivesUpOnALoadBegunAfterItsCommitLeavesThatLoadAlone(t *testing.T) {
	t.Parallel()
	fake, pair, release, loaded := loadHeldBeforeAWrite(t, errors.New("test: the load under way at the commit fails"))

	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	moved := (<-chan struct{})(nil)
	release2 := func() {}
	loadedAgain := make(chan error, 1)
	pair.taskA.beforePublish = func(*liveWrite) {
		release()
		if err := <-loaded; err == nil {
			t.Error("the load under way at the commit did not fail, so nothing here is tested")
		}
		ctx, cancel := context.WithTimeout(context.Background(), roomWait(t))
		defer cancel()
		if err := pair.taskA.awaitRoomRecovery(ctx, pair.artifactID); err != nil {
			t.Errorf("the room whose load failed never recovered: %v", err)
		}
		var enteredAgain <-chan struct{}
		enteredAgain, release2, _ = holdNextLoad(t, pair.taskA, pair.artifactID, nil)
		go func() { loadedAgain <- pair.taskA.warmLiveDocument(context.Background(), pair.artifactID) }()
		select {
		case <-enteredAgain:
		case <-time.After(roomWait(t)):
			t.Error("task A's second room load never read the store")
		}
		moved = moveAtArmed(t, fake, publishCatchUpTimeout)
	}
	writeWhileLoading(t, pair, func() { release2() })
	<-moved
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: it did not give up on the load", got)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("the room whose load began after the write's commit failed when the publish gave up: %v", err)
	}
	release2()
	if err := <-loadedAgain; err != nil {
		t.Fatalf("the load that began after the write's commit: %v, want it left to load", err)
	}
	requireRoomHolds(t, pair.taskA, pair.artifactID, "the load that began after the write's commit", "Bob's paragraph.", "Agent's paragraph.")
}

// A load the publish's own wait starts keeps its context when the publish gives up waiting for it
// at its bound (awaitRoomLoad): ygo runs a room's load on the context of the caller that starts it,
// and the wait starts it on context.Background(), not on the publish's bounded context, since the
// load is every waiter's. Here the room fails while its load is held from before the write. The
// publish finds the room held, and its wait waits for the failure's eviction (allowInject), which
// ends that load, and then starts the next load itself, which is held past the bound. That load
// began after the write's commit, so the give-up fails nothing (loadedSince), and once released it
// leaves a room holding both paragraphs.
func TestALoadAPublishsOwnWaitStartsOutlivesThePublishThatGivesUpOnIt(t *testing.T) {
	t.Parallel()
	fake, pair, release, loaded := loadHeldBeforeAWrite(t, nil)
	enteredOwn, releaseOwn, ownEnded := holdNextLoad(t, pair.taskA, pair.artifactID, nil)

	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	pair.taskA.beforePublish = func(*liveWrite) {
		pair.taskA.failRoom(pair.artifactID, errors.New("test: the room fails while its load is held"))
	}
	bound := fake.Now().Add(publishCatchUpTimeout)
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	// The publish arms its bound only once it has found the room held, as the held load keeps it.
	fake.AwaitArmedAt(t, "the publish's catch-up bound", bound)
	release()
	if err := <-loaded; err == nil {
		t.Fatal("the load under way when the room failed succeeded, so the publish had that load to wait for and nothing here is tested")
	}
	select {
	case <-enteredOwn:
	case <-time.After(roomWait(t)):
		t.Fatal("the publish's wait started no load of its own once the failed room was evicted")
	}
	fake.Set(bound)
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("the write whose publish gave up on the load its wait started: %v, want it answered as committed", err)
		}
	case <-time.After(roomWait(t)):
		releaseOwn()
		t.Fatal("the publish waited for the load its own wait started past its bound")
	}
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: it did not give up on the load", got)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("the room whose load began after the write's commit failed when the publish gave up: %v", err)
	}
	releaseOwn()
	waitFor(t, roomWait(t), "the load the publish's wait started to end", func() bool {
		return pair.taskA.srv.GetDoc(pair.artifactID) != nil || !slices.Contains(pair.taskA.srv.Rooms(), pair.artifactID)
	})
	if ownEnded() {
		t.Fatal("the load the publish's own wait started had its context ended by the publish that gave up waiting for it")
	}
	requireRoomHolds(t, pair.taskA, pair.artifactID, "the load the publish's wait started", "Bob's paragraph.", "Agent's paragraph.")
}

// A publish whose room stands at the version before its write's first reads nothing and waits for
// no catch-up (catchUpBeforePublish): a catch-up advances the cursor only once its batch is sent,
// so nothing the write was built on is applied and unsent, and a wait there would hold the write
// behind a follower catch-up with nothing to give it. Here a follower catch-up of the room holds
// the instance's catch-up mutex through the whole write.
func TestAPublishFromARoomAtItsWritesBaseWaitsForNoCatchUp(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	gate := holdCatchUps(service, artifactID)
	testcleanup.Add(t, gate.open)
	gate.hold()
	go service.catchUps.catchUp(context.Background(), artifactID)
	gate.awaitHeld(t, "the room's load")
	var refused atomic.Int64
	service.afterPublishRefused = func(string) { refused.Add(1) }
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "First."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("the write while a follower catch-up holds the room's mutex: %v", err)
		}
	case <-time.After(roomWait(t)):
		gate.open()
		t.Fatal("the publish waited for a held catch-up that had nothing to give it")
	}
	gate.open()
	if got := refused.Load(); got != 0 {
		t.Fatalf("the publish was refused %d times, want none", got)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, "Agent's paragraph.") {
		t.Fatalf("the room renders %q, want it to hold the write", markdown)
	}
}

// The follower, which runs every room's catch-ups on one lane, waits for no instance's catch-up
// mutex (tryCatchUpRoom): a publish's catch-up can hold it up to its bound, and every other room on
// the lane would wait as long. A room whose mutex is held is tried again shortly (deferBusy) and
// caught up once the mutex is free. Here the test holds task A's instance's mutex while task A's
// room stands behind a row task B stored.
func TestTheFollowerWaitsForNoHeldCatchUpAndTriesTheRoomAgain(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	instance := pair.taskA.instanceOf(pair.taskA.srv.GetDoc(pair.artifactID))
	if instance == nil {
		t.Fatal("task A's room has no instance")
	}
	instance.catchUp.Lock()
	unlock := sync.OnceFunc(instance.catchUp.Unlock)
	testcleanup.Add(t, unlock)
	caughtUp := func(what string) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			pair.taskA.catchUps.catchUp(context.Background(), pair.artifactID)
		}()
		select {
		case <-done:
		case <-time.After(roomWait(t)):
			unlock()
			t.Fatalf("the follower's catch-up %s waited for the room's held catch-up mutex", what)
		}
	}
	caughtUp("while the mutex is held")
	if !roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the room was caught up while its catch-up mutex was held")
	}
	if wake := pair.taskA.catchUps.wakeIn(); wake <= 0 || wake > catchUpBusyWait {
		t.Fatalf("the busy room is due again in %v, want within %v", wake, catchUpBusyWait)
	}
	unlock()
	waitFor(t, roomWait(t), "the busy room to be due again", func() bool {
		return slices.Contains(pair.taskA.catchUps.dueRooms(), pair.artifactID)
	})
	caughtUp("once the mutex is free")
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the room still stands behind the head after the follower tried it again")
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") {
		t.Fatalf("task A's room renders %q, want it to hold task B's paragraph", markdown)
	}
}

// A publish whose catch-up finds the stored history replaced under its room fails the room rather
// than publish into it (catchUpBeforePublish): no stored row leads from what the room holds to the
// write's base, so the write would name items the room lacks. The verdict is confirmed under the
// document's advisory lock (historyReplacedUnderLock) before the room is failed, and the write is
// kept and answered as committed. Here the history is replaced under task A's room, as a rebuild
// on the other process does, before an agent's write on task A.
func TestAPublishThatMeetsAReplacedHistoryFailsTheRoomAndKeepsTheWrite(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.taskA.settle = time.Hour
	pair.replaceTaskAsHistory(t)
	old := pair.taskA.srv.GetDoc(pair.artifactID)
	var refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("the write over a replaced history: %v, want it answered as committed", err)
	}
	if got := refused.Load(); got != 1 {
		t.Fatalf("the publish was refused %d times, want once: it published into the room whose history was replaced", got)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) == old && pair.taskA.roomFailure(pair.artifactID) == nil {
		t.Fatal("the room whose history was replaced under it still stands, unfailed, after the publish")
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, "Agent's paragraph.") {
		t.Fatalf("the stored document = %q, want it to hold the write", stored)
	}
}

// A catch-up's verdict that the stored history was replaced under the room, which the read under
// the document's advisory lock does not confirm, leaves the room short of the write's base: that
// catch-up applied nothing (catchUpLocked). So the publish catches the room up to the base once
// more before the write, and fails the room where that catch-up too finds the history replaced
// (catchUpBeforePublish). Here a prune's checkpoint below task A's cursor stands from the write's
// commit until the publish's first catch-up has read the store, or its second: a catch-up reads it
// as a head below the cursor, and the read under the lock, which takes no checkpoint, finds the
// rows. Without the second catch-up the write reaches the room, and its browser, before task B's
// paragraph it was built on.
func TestAPublishWhoseReplacedVerdictIsNotConfirmedCatchesTheRoomUpAgainOrFailsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// goneAfter is the publish's catch-up read after which the checkpoint goes.
		goneAfter int64
		fails     bool
	}{
		{name: "the second catch-up finds the history standing", goneAfter: 1},
		{name: "the second catch-up finds it replaced too", goneAfter: 2, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			pair.taskA.settle = time.Hour
			if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
				t.Fatalf("load task A's room: %v", err)
			}
			browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
			if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID), roomWait(t)); err != nil {
				t.Fatalf("the browser on task A never received the document: %v", err)
			}
			pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
			old := pair.taskA.srv.GetDoc(pair.artifactID)
			through := pair.taskA.cursorOf(old).heldThrough()

			exec := func(what, statement string, args ...any) {
				if _, err := pair.database.Pool.Exec(context.Background(), statement, args...); err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			var reads atomic.Int64
			pair.taskA.beforePublish = func(*liveWrite) {
				exec("stand a checkpoint below task A's cursor", `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, pair.artifactID, through-1)
			}
			pair.taskA.catchUps.afterRead = func(room string) {
				if room == pair.artifactID && reads.Add(1) == row.goneAfter {
					exec("take the checkpoint away", `delete from doc_checkpoints where artifact_id = $1`, pair.artifactID)
				}
			}
			var refused atomic.Int64
			pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
			if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
				{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
			}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
				t.Fatalf("an agent's insert on task A: %v, want it answered as committed", err)
			}
			if room := pair.taskA.srv.GetDoc(pair.artifactID); room == old && parks(room) {
				pending := room.PendingStats()
				t.Fatalf("task A's room holds %d items and %d delete ranges it cannot place after the publish: "+
					"it applied the write before task B's paragraph it was built on", pending.Items, pending.DeleteRanges)
			}
			stored := storedMarkdown(t, pair.database, pair.artifactID)
			for _, want := range []string{"Bob's paragraph.", "Agent's paragraph."} {
				if !strings.Contains(stored, want) {
					t.Fatalf("the stored document after the write = %q, want it to hold %q", stored, want)
				}
			}
			if row.fails {
				select {
				case <-browser.Ended:
				case <-time.After(roomWait(t)):
					t.Fatal("the browser's socket stayed open: the room whose catch-ups found the history replaced twice was not failed")
				}
			} else {
				waitFor(t, roomWait(t), "the browser on task A to render the stored document or to hold an update it cannot place", func() bool {
					return peerMarkdown(browser) == stored || parks(browser.Doc)
				})
			}
			if pending := browser.Doc.PendingStats(); parks(browser.Doc) {
				t.Fatalf("the browser on task A holds %d items and %d delete ranges it cannot place: "+
					"the write reached it before task B's paragraph it was built on; its copy renders %q",
					pending.Items, pending.DeleteRanges, peerMarkdown(browser))
			}
			if got := reads.Load(); got != 2 {
				t.Fatalf("the publish's catch-ups read the store %d times, want 2: one whose verdict the lock did not confirm, and the one after it", got)
			}
			want := int64(0)
			if row.fails {
				want = 1
			}
			if got := refused.Load(); got != want {
				t.Fatalf("the publish was refused %d times, want %d", got, want)
			}
		})
	}
}

// The retry after an unconfirmed replaced verdict can find the room already at the write's base:
// another catch-up sent the missing rows while the publish confirmed the verdict. A catch-up that
// then holds the mutex has nothing left to give this publish, so the retry must not wait for it.
// The advisory lock holds the confirmation here until that catch-up has sent its batch and the
// mutex is held again.
func TestAPublishWhoseRetryFindsItsRoomAtBaseWaitsForNoCatchUp(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.taskA.settle = time.Hour
	browser := pair.openReader(t, pair.serverA, "alice")
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	live := pair.taskA.srv.GetDoc(pair.artifactID)
	instance := pair.taskA.instanceOf(live)
	through := instance.cursor.heldThrough()
	held, release := make(chan struct{}), make(chan struct{})
	testcleanup.Add(t, sync.OnceFunc(func() { close(release) }))
	ctx, cancel := context.WithTimeout(context.Background(), roomWait(t))
	defer cancel()
	pair.taskA.beforePublish = func(*liveWrite) {
		if _, err := pair.database.Pool.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, pair.artifactID, through-1); err != nil {
			t.Fatalf("stand a checkpoint below task A's cursor: %v", err)
		}
	}
	var reads, refused atomic.Int64
	pair.taskA.afterPublishRefused = func(string) { refused.Add(1) }
	pair.taskA.catchUps.afterRead = func(room string) {
		if room != pair.artifactID || reads.Add(1) != 1 {
			return
		}
		if _, err := pair.database.Pool.Exec(ctx, `delete from doc_checkpoints where artifact_id = $1`, room); err != nil {
			t.Fatalf("take the checkpoint away: %v", err)
		}
		tx, err := pair.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding the confirmation: %v", err)
		}
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			_ = tx.Rollback(context.Background())
			t.Fatalf("hold the confirmation under the document's lock: %v", err)
		}
		go func() {
			defer tx.Rollback(context.Background())
			outcome, err := pair.taskA.catchUpRoom(ctx, pair.database.Pool, room, live)
			if err != nil || outcome != catchUpApplied {
				t.Errorf("the catch-up ahead of the publish's retry = %v, %v, want catchUpApplied", outcome, err)
				return
			}
			instance.catchUp.Lock()
			defer instance.catchUp.Unlock()
			close(held)
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("release the confirmation under the document's lock: %v", err)
			}
			<-release
		}()
	}
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Bob's paragraph."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("the write whose retry found its room at base: %v", err)
	}
	select {
	case <-held:
	default:
		t.Fatal("the catch-up ahead of the publish's retry did not leave the mutex held")
	}
	if got := refused.Load(); got != 0 {
		t.Fatalf("the publish was refused %d times, want none: its retry waited for a held catch-up at its base", got)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("the catch-ups read the store %d times, want 2: the replaced verdict and the batch sent ahead of the retry", got)
	}
	if err := browser.WaitForText(peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID), roomWait(t)); err != nil {
		t.Fatalf("the browser never received the write after the batch sent ahead of its retry: %v", err)
	}
}

// The load is where a room's cursor starts: the head its load read (keepInstance), including the
// update the other process appended before it. A load that recorded anything else would leave
// this room behind, refusing its derived writes until a catch-up.
func TestARoomLoadedAfterAnotherProcessesAppendStandsAtTheHead(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	// The room the seed left on task A would be the one behind the head; this test is about the
	// load that replaces it.
	if err := pair.taskA.Evict(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("evict the room task A seeded: %v", err)
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room after task B's append: %v", err)
	}
	if behind := roomBehind(t, pair.taskA, pair.artifactID); behind {
		t.Fatal("the loaded room stands behind the head it was loaded at")
	}
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 2)
}

// A browser append takes in the version it stored, so the room still stands at the head after it
// and its next edit is stored too. Without that advance the room's cursor falls behind its own
// appends, and its derived writes are refused until a catch-up reads them back.
func TestARoomWritesAgainAfterItsOwnBrowserAppend(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "Alice's paragraph.\n"))
	waitForLandedAppends(t, service, artifactID)
	requireRoomStillWrites(t, service, artifactID, 2)
}

// A committed live write is appended outside the room and published into it, so the publish is
// what takes its version in (publishLiveUpdate). Without that advance a room left behind by its
// own process's write refuses its derived writes until a catch-up reads that write back.
func TestARoomWritesAgainAfterACommittedWritePublishesIntoIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's edit into the resident room: %v", err)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own process's committed write was published into it")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
}

// A settlement that stamps block ids writes that repair into its own room and appends it in its
// transaction, so the room takes the version it is stored at there (settleRoomWithin). Without
// that advance every settlement that repairs anything would leave its own room behind the head.
func TestARoomWritesAgainAfterItsSettlementAppendsARepair(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "A paragraph with no block id."))
	before := storedHead(t, service.store, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if head := storedHead(t, service.store, artifactID); head <= before {
		t.Fatalf("the document's head is %d after the settlement, want one past %d: it stamped no block id, so no repair was appended", head, before)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own settlement's repair")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
}

// A settlement superseded after it wrote its repair commits that repair alone, on its own path,
// and the room takes that version in there too.
func TestARoomWritesAgainAfterASupersededSettlementAppendsItsRepair(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "A paragraph with no block id."))
	// The settlement is superseded between its read and its supersession check, as a write
	// opening on the room supersedes it: it then commits the repair it has already written into
	// the room and writes no version.
	superseded := false
	service.afterSettleRead = func(room string) {
		if room != artifactID || superseded {
			return
		}
		superseded = true
		state := service.lockState(room)
		state.roomGeneration = service.nextRoomGeneration()
		service.unlockState(room, state)
	}
	versions := latestVersionNumber(t, service, artifactID)
	before := storedHead(t, service.store, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleRead = nil
	if !superseded {
		t.Fatal("the settlement never reached the window its supersession was arranged in")
	}
	if head := storedHead(t, service.store, artifactID); head <= before {
		t.Fatalf("the document's head is %d after the superseded settlement, want one past %d: it appended no repair", head, before)
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Fatalf("the superseded settlement wrote version %d, want none past %d", now, versions)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own superseded settlement's repair")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
}

// A cold write is outside the gate: it holds no room, so nothing says the document it was made
// on is behind the head. A browser that opens the document behind the write's store read and
// types reaches a room the write did not read; the browser's append waits on the advisory lock the
// write holds from its read, so the head cannot move under the write, and the write's own append
// lands, then the browser's - its update is a Yjs update, which commutes with the browser's, and
// the room that holds the document after the publish holds both edits. Gated on that room, the
// write would answer 503 for a conflict Yjs resolves (coldFork, appendingCursor).
func TestAColdWriteAppendsUnderABrowserThatOpenedBehindItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	closeDocumentRoom(t, service, artifactID)
	read := storedHead(t, service.store, artifactID)

	// The browser opens the document behind the write's store read and types; its append queues
	// behind the write's lock.
	opened := false
	service.afterForkRead = func(room string) {
		if room != artifactID || opened || service.srv.GetDoc(artifactID) != nil {
			return
		}
		opened = true
		editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"},
			appendBlocks(t, "Alice's paragraph.\n"))
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("a cold write under a browser that opened behind its read: %v", err)
	}
	if !opened {
		t.Fatal("the write never read the store, so no browser opened behind it")
	}
	waitForLandedAppends(t, service, artifactID)
	if head := storedHead(t, service.store, artifactID); head <= read+1 {
		t.Fatalf("the document's head is %d, want it past %d: the write's append and the browser's", head, read+1)
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"Alice's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document after the cold write = %q, want it to hold %q", stored, want)
		}
	}
}

// A browser's append waits on the document's advisory lock while a transaction of this process
// writes the same document, and takes that lock the instant the commit drops it. The commit
// records its versions on the room's cursor before it commits (takeRoomCursors), so the append
// finds a cursor at the head that commit wrote, is stored, and leaves the room at the head.
// Recorded after the commit instead, they left the room one version behind the head it reads under
// that lock, and the room's derived writes were refused until something took that version in.
func TestABrowserAppendQueuedBehindThisProcessesWriteIsNotRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	appended := false
	service.afterLiveCommit = func(room string) {
		if room != artifactID || appended {
			return
		}
		appended = true
		// The lock's next holder, in the window it takes it in: the write's version is durable
		// and its publish has not run.
		requireRoomStillWrites(t, service, artifactID, 1)
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's edit into the resident room: %v", err)
	}
	if !appended {
		t.Fatal("nothing appended between the write's commit and its publish, so nothing here is tested")
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"Agent's paragraph.", "Writing again as peer 1."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document = %q, want it to hold %q", stored, want)
		}
	}
}

// A browser's append raises the document's head when it commits and takes that version into its
// room's cursor a moment later, both inside the document's advisory lock
// (PgVersioned.appendUpdate). A write that reads the cursor and the head without that lock lands
// between the two and reads a healthy room as one another process left behind, so it forks from
// the stored document rather than from the room (forkLive). The store of a room still writing
// holds less than that room - what its persistence worker has not appended yet - and takes what
// it does hold in the order the room's update observers fired, not the order the room applied
// them (consumeUpdateClass), so a write that forks it can read a state the document never held:
// an update whose deletes landed without the inserts they replaced leaves a tree with no block in
// it at all, which every write starting from it refuses (ErrDocOutsideSchema). That is the
// intermittent failure of TestTheUpdateObserverNeverRendersAWriteHalfWay. Here the room holds a
// second browser edit the store has not taken, so a fork of the store is one the write can see is
// not the whole document.
func TestAWriteDoesNotForkFromTheStoreInsideAnAppendsCursorWindow(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which holds no window between a commit and its cursor", service.persistence)
	}
	committed, release := make(chan struct{}), make(chan struct{})
	var opened, closed sync.Once
	releaseWindow := func() { closed.Do(func() { close(release) }) }
	// Before the service's own cleanup, which cannot shut down while an append is held here.
	testcleanup.Add(t, releaseWindow)
	appends.afterAppendCommit = func(room string, _ persistence.Version) {
		held := false
		if room == artifactID {
			opened.Do(func() { held = true })
		}
		if !held {
			return
		}
		close(committed)
		<-release
	}

	// The browser's first edit commits its append and holds the window open from inside it. Its
	// second reaches the room while that append is still there, so the room holds a paragraph the
	// store has not taken.
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Alpha paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's first edit: %v", err)
	}
	select {
	case <-committed:
	case <-time.After(roomWait(t)):
		t.Fatal("the browser's append never committed, so no window opened")
	}
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Bravo paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's second edit: %v", err)
	}

	var cold bool
	var forked string
	written := make(chan error, 1)
	go func() {
		written <- joinedWrite(service, func(ctx context.Context) error {
			if err := service.ProjectMark(ctx, artifactID, "mark-in-the-window", MarkRecord{
				Kind: "comment", By: "user:bob", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
			}, model.Actor{Kind: "user", ID: "bob"}); err != nil {
				return err
			}
			write := joinedLiveWrite(ctx, artifactID)
			cold = write.cold
			tree, err := treeOf(write.fork)
			if err != nil {
				return err
			}
			forked, err = documentMarkdown(tree)
			return err
		})
	}()
	// The write has made its fork's decision once it waits on the document's advisory lock: for
	// the confirmation that decision needs, or, having taken it without one, for its own append.
	waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", written)
	releaseWindow()
	if err := <-written; err != nil {
		t.Fatalf("a mark projection made inside the window: %v", err)
	}
	if cold {
		t.Error("the write forked the stored document while its room held every update the store did")
	}
	if !strings.Contains(forked, "Bravo paragraph.") {
		t.Errorf("the write forked %q, want it to hold the paragraph only its room held", forked)
	}
}

// A read made inside an append's cursor window answers with the room's own text, which the stored
// document at that head does not hold. The window is the same one a write must not fork the store
// in (the test above): a browser's append raises the head when it commits and takes that version
// into its room's cursor a moment later, and a read compares the head it reads without the
// document's lock against that cursor (heldTree, docTree), so inside the window it finds a healthy
// room one version behind the head. The store at that head holds less than the room - the
// keystroke the room took while the append was committing has not been appended yet - so a read
// that took the stored document alone would answer without text the room has already sent the
// browser that typed it. That is how TestDeleteColumnWithAListedColumnRemovesThatCell (package
// api) read a document holding only its intro paragraph after a browser peer had added a table
// the room answered its sync with (CI run 41548117572). The read merges what only the room holds
// into the stored document instead (storedWithUpdates), so it holds both, and once the room's
// appends have landed the stored document holds both by itself.
func TestAReadInsideAnAppendsCursorWindowHoldsTheRoomsKeystroke(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which holds no window between a commit and its cursor", service.persistence)
	}
	committed, release := make(chan struct{}), make(chan struct{})
	var opened, closed sync.Once
	releaseWindow := func() { closed.Do(func() { close(release) }) }
	// Before the service's own cleanup, which cannot shut down while an append is held here.
	testcleanup.Add(t, releaseWindow)
	appends.afterAppendCommit = func(room string, _ persistence.Version) {
		held := false
		if room == artifactID {
			opened.Do(func() { held = true })
		}
		if !held {
			return
		}
		close(committed)
		<-release
	}

	// The browser's first edit commits its append and holds the window open from inside it. Its
	// second reaches the room while that append is still there, so the room holds a paragraph the
	// store has not taken.
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Alpha paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's first edit: %v", err)
	}
	select {
	case <-committed:
	case <-time.After(roomWait(t)):
		t.Fatal("the browser's append never committed, so no window opened")
	}
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Bravo paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's second edit: %v", err)
	}
	if !roomBehind(t, service, artifactID) {
		t.Fatal("the room stands at the head inside its own append's cursor window, so nothing here is tested")
	}
	if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "Bravo paragraph.") {
		t.Fatalf("the stored document = %q, want it without the keystroke the room took inside the window", stored)
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("a read inside the window: %v", err)
	}
	for _, want := range []string{"Alpha paragraph.", "Bravo paragraph."} {
		if !strings.Contains(text, want) {
			t.Fatalf("a read inside the window = %q, want the room's own %q", text, want)
		}
	}
	if _, err := service.BlockForQuote(context.Background(), artifactID, "Bravo paragraph."); err != nil {
		t.Fatalf("docTree inside the window: %v; want the block the room holds", err)
	}

	releaseWindow()
	waitForLandedAppends(t, service, artifactID)
	if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "Bravo paragraph.") {
		t.Fatalf("a read once the room's appends landed = %q, %v; want both paragraphs", text, err)
	}
}

// recordedClasses holds what a service's room update observer recorded for each update its rooms
// applied (documentUpdateClass), read in the moment between that observer and ygo's persistence
// observer, which takes the record (consumeUpdateClass). An observer registered in
// OnLoadDocument after the service's own runs there: ygo fires a transaction's update observers in
// the order they were registered, and the room registers its persistence observer after
// OnLoadDocument returns. Only rooms loaded after recordClasses installs it are read.
type recordedClasses struct {
	mu      sync.Mutex
	classes []recordedClass
}

// recordedClass is what the room recorded for one update, kept as the six facts its readers
// decide on: origin, a label for the origin the room applied the update with -
// publishedWriteClass for a *liveWriteOrigin, the string itself for a string origin, and the
// origin's type otherwise; seq, the commit position the room recorded the update's class at;
// found, false when the room recorded no class for the update; and contentChanged, durable and
// credited (class.credit != nil) from the class it recorded.
//
// The record keeps no pointer into the write or the room. An origin kept would keep the write's
// forked document (liveWriteOrigin.shadow.doc), and a documentUpdateClass kept would keep two
// *UpdateCredit values, each of which holds a *Service, along with a cursor and the update's
// bytes. The slice grows for the whole life of each side's flows, so every pointer in it is
// memory the test binary never gives back (dispatch://INFRA-1085).
type recordedClass struct {
	origin         string
	seq            uint64
	found          bool
	contentChanged bool
	durable        bool
	credited       bool
}

// publishedWriteClass is the label recordedClass.origin carries for a *liveWriteOrigin, written
// by the recorder and read by every matcher that asks for a published write, so a rewording moves
// all of them at once. It is this wording rather than describeOrigin's "live write"
// (nil_origin_credit_test.go) because margin_equivalence_compare_test.go builds each class's text
// from recordedClass.origin, and that text is compared against fixtures this change leaves byte
// for byte unchanged.
const publishedWriteClass = "a published write"

// recordClasses installs the recorder on service and reloads artifactID's room, which a seed may
// have loaded before the recorder was there, so the room it returns is read.
func recordClasses(t *testing.T, service *Service, artifactID string) (*recordedClasses, *crdt.Doc) {
	t.Helper()
	ctx := context.Background()
	recorded := &recordedClasses{}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		doc.OnUpdate(func(update []byte, origin any) {
			var read recordedClass
			switch published := origin.(type) {
			case *liveWriteOrigin:
				read.origin = publishedWriteClass
			case string:
				read.origin = published
			default:
				read.origin = fmt.Sprintf("%T", origin)
			}
			if state := service.lockExistingState(room); state != nil {
				for _, class := range state.updateClasses {
					if bytes.Equal(class.update, update) {
						read.found, read.seq = true, class.seq
						read.contentChanged = class.contentChanged
						read.durable = class.durable
						read.credited = class.credit != nil
						break
					}
				}
				service.unlockState(room, state)
			}
			recorded.mu.Lock()
			recorded.classes = append(recorded.classes, read)
			recorded.mu.Unlock()
		})
		return nil
	}
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room loaded before the recorder: %v", err)
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the recorded room: %v", err)
	}
	return recorded, service.srv.GetDoc(artifactID)
}

// latest is the record the room left for the latest update it applied that matches accepts,
// failing the test when it applied none or recorded no class for it.
func (r *recordedClasses) latest(t *testing.T, what string, matches func(recordedClass) bool) recordedClass {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := len(r.classes) - 1; index >= 0; index-- {
		if !matches(r.classes[index]) {
			continue
		}
		if !r.classes[index].found {
			t.Fatalf("the room recorded no class for %s", what)
		}
		return r.classes[index]
	}
	t.Fatalf("the room never applied %s", what)
	return recordedClass{}
}

// keptAndFreshRendering is the markdown the resident room keeps for its latest commit - what its
// commit note measures the next commit against (roomRendering.note) - and a fresh render of the
// room's document, both read inside one read of the room's document, so both are of one commit.
func keptAndFreshRendering(t *testing.T, service *Service, artifactID string) (kept, fresh string) {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room is resident")
	}
	_, listed := listedRendering(t, service, artifactID)
	rendering := listed.Value()
	if rendering == nil {
		t.Fatal("the resident room's rendering state is gone")
	}
	held := false
	var renderErr error
	live.View(func(view *crdt.ApplyView) {
		if rendering.rendering != nil {
			kept, held = rendering.rendering.markdown, true
		}
		tree, err := pmdoc.ReadInView(view, rendering.fragment)
		if err != nil {
			renderErr = err
			return
		}
		fresh, renderErr = documentMarkdown(tree)
	})
	if renderErr != nil {
		t.Fatalf("render the room's document: %v", renderErr)
	}
	if !held {
		t.Fatal("the room keeps no rendering")
	}
	return kept, fresh
}

// A comment's margin write changes only the marks map, and the update it publishes carries only
// what its own transaction did: ygo encodes a transaction's update with that transaction's own
// deletions (reearth/ygo#350), as Yjs does, not with every deletion the fork holds. Here task A's
// room stands behind the head because task B, the other process, appended a browser's deletion of
// "Second." that the room never took, so the margin write - ProjectMark in a joined transaction, as
// a reply, a resolve, a reopen and a comment edit run it - forks the stored document (coldFork),
// which holds that deletion. The publish first catches the room up to the write's base
// (catchUpBeforePublish), which takes that deletion in as task B's own update; the write's update
// brings the margin record and nothing of the fork's text, so applied to the room as it stood
// before the write it leaves "Second." standing. A cold fork carries no rendering of the room, so
// the room's commit note renders the publish as it renders any other update: it records no
// content change, and the rendering the room keeps is the room's own. A note that took the fork's
// rendering for the room's would record the publish as a content change and then measure the next
// browser update against that rendering: a browser's margin note alone would count as a content
// change, credited to that browser's person and settled as their edit.
func TestAMarginWriteFromAColdForkIsRenderedByTheRoomItIsPublishedInto(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	classes, room := recordClasses(t, pair.taskA, pair.artifactID)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehindWith(t, 1, bob, withoutTopLevelBlock("Second."))
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	var cold bool
	var update []byte
	if err := joinedWrite(pair.taskA, func(ctx context.Context) error {
		if err := pair.taskA.ProjectMark(ctx, pair.artifactID, "comment-on-task-a", MarkRecord{
			Kind: "comment", By: "user:alice-on-task-a", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "a reply",
		}, alice); err != nil {
			return err
		}
		write := joinedLiveWrite(ctx, pair.artifactID)
		cold = write.cold
		if len(write.updates) == 1 {
			update = slices.Clone(write.updates[0])
		}
		return nil
	}); err != nil {
		t.Fatalf("a margin write on a room behind the head: %v", err)
	}
	if !cold {
		t.Fatal("the margin write forked task A's room rather than the stored document, so nothing here is tested")
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced, so the publish did not reach the room this test arranged")
	}

	published := classes.latest(t, "the published margin write", func(c recordedClass) bool {
		return c.origin == publishedWriteClass
	})
	if published.contentChanged {
		t.Error("the room recorded the margin write's publish as a content change, though it changed no text in the room")
	}
	if update == nil {
		t.Fatal("the margin write did not record exactly one update")
	}
	unwritten := crdt.New()
	if err := crdt.ApplyUpdateV1(unwritten, before, nil); err != nil {
		t.Fatalf("copy the room as it stood before the write: %v", err)
	}
	if err := crdt.ApplyUpdateV1(unwritten, update, nil); err != nil {
		t.Fatalf("apply the margin write's update to that copy: %v", err)
	}
	tree, err := pmdoc.Read(unwritten.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read that copy's tree: %v", err)
	}
	if written, err := renderTree(tree); err != nil || !strings.Contains(written, "Second.") {
		t.Fatalf("the room as it stood before the write, with the margin write's update = %q, %v; want it to keep \"Second.\": "+
			"the margin write's update carries only its own transaction", written, err)
	}
	kept, fresh := keptAndFreshRendering(t, pair.taskA, pair.artifactID)
	if kept != fresh {
		t.Errorf("the room keeps the rendering %q, want the room's %q", kept, fresh)
	}

	// A browser's margin note, made on a copy synced from the room as a browser's provider holds
	// it, changes no text.
	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	marks := browser.GetMap(marksMapName)
	note := docspeer.Transact(browser, func(txn *crdt.Transaction) {
		marks.Set(txn, "browser-note", map[string]any{"kind": "comment", "text": "a browser's note"})
	})
	if note == nil {
		t.Fatal("the browser's margin note made no update")
	}
	if err := crdt.ApplyUpdateV1(room, note, "peer"); err != nil {
		t.Fatalf("apply the browser's margin note to the room: %v", err)
	}
	if class := classes.latest(t, "the browser's margin note", func(c recordedClass) bool { return c.origin == "peer" }); class.contentChanged {
		t.Error("the room recorded a browser's margin note as a content change: it measured the note against a rendering that was not the room's")
	}
}

// A margin write a transaction makes after its own text edit, on a fork warm-built from the room,
// is published into that room right after the edit, at the next commit position. The edit's update
// carries its deletion of "Second." and the margin write's carries only its own transaction, the
// marks map, so the margin update changes no text there and its note renders nothing. The edit's
// publish is a content change: one classified as none - a margin write's class taken for every
// update of a warm-forked transaction - would record the edit as no change and keep "Second." in
// the rendering every later browser update is measured against. The test tells the two publishes
// by the positions they land at, the margin write's right after the edit's, the order it writes
// them in.
func TestAMarginWriteFromAWarmForkKeepsTheRenderingOfTheRoomItWasForkedFrom(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	classes, room := recordClasses(t, pair.taskA, pair.artifactID)
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	const goneAsk = "ask-block-the-document-does-not-hold"
	state := pair.taskA.lockState(pair.artifactID)
	if state.askAuthors == nil {
		state.askAuthors = make(map[string]model.Actor)
	}
	state.askAuthors[goneAsk] = alice
	pair.taskA.unlockState(pair.artifactID, state)
	var cold bool
	if err := joinedWrite(pair.taskA, func(ctx context.Context) error {
		precondition, err := replacementPrecondition(ctx, pair.taskA, pair.artifactID)
		if err != nil {
			return err
		}
		if _, err := pair.taskA.ReplaceText(ctx, pair.artifactID, "First.\n", alice, precondition); err != nil {
			return err
		}
		if err := pair.taskA.ProjectMark(ctx, pair.artifactID, "comment-on-task-a", MarkRecord{
			Kind: "comment", By: "user:alice-on-task-a", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "a reply",
		}, alice); err != nil {
			return err
		}
		cold = joinedLiveWrite(ctx, pair.artifactID).cold
		return nil
	}); err != nil {
		t.Fatalf("a text edit and a margin write in one transaction: %v", err)
	}
	if cold {
		t.Fatal("the transaction forked the stored document rather than task A's room, so nothing here is tested")
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced, so the publishes did not reach the room the fork was built from")
	}

	kept, fresh := keptAndFreshRendering(t, pair.taskA, pair.artifactID)
	if strings.Contains(fresh, "Second.") {
		t.Fatalf("the room after the publishes = %q, want the text edit's deletion of \"Second.\"", fresh)
	}
	state = pair.taskA.lockState(pair.artifactID)
	_, remembered := state.askAuthors[goneAsk]
	pair.taskA.unlockState(pair.artifactID, state)
	if remembered {
		t.Error("the ask-block observer retained an author for a block absent from the edited room")
	}
	if kept != fresh {
		t.Errorf("the room keeps the rendering %q, want the room's %q", kept, fresh)
	}
	margin := classes.latest(t, "the margin write's publish", func(c recordedClass) bool {
		return c.origin == publishedWriteClass
	})
	if margin.contentChanged {
		t.Error("the room recorded the margin write's publish as a content change")
	}
	edit := classes.latest(t, "the text edit's publish", func(c recordedClass) bool {
		return c.origin == publishedWriteClass && c.seq == margin.seq-1
	})
	if !edit.contentChanged {
		t.Error("the room recorded the text edit's publish, which deleted \"Second.\", as no content change")
	}
}

// A room that loads while this process's own write commits is not born behind the head. ygo
// publishes no document for a room that is still loading (Server.GetDoc), so the commit finds no
// cursor of that room to record its version on and the publish that would is behind the load: the
// version goes to the record the load leaves its instance (roomLoad, tookResidentVersions), and the
// room the load starts stands at the head. Born one behind, that room's derived writes would be
// refused until a catch-up read back from the store an update the room was about to receive.
func TestARoomLoadingWhileThisProcessesWriteCommitsStandsAtTheHead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	closeDocumentRoom(t, service, artifactID)

	// The load is held where the window is: ygo's LoadDoc has read the store and the head it
	// stands at, and the hook that starts the room's instance has not run.
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == artifactID {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return load(ctx, room, doc)
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	select {
	case <-entered:
	case <-time.After(roomWait(t)):
		t.Fatal("the room's load never reached the window it is held in")
	}

	read := storedHead(t, service.store, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock document owner: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("apply the write while the room loads: %v", err)
	}
	if write := joinedLiveWrite(joined, artifactID); write == nil || !write.cold {
		t.Fatal("the write forked the loading room, so nothing here is tested")
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatalf("commit the write while the room loads: %v", err)
	}
	if head := storedHead(t, service.store, artifactID); head != read+1 {
		t.Fatalf("the document's head is %d after the write, want %d: the load read %d", head, read+1, read)
	}

	close(release)
	if err := <-loaded; err != nil {
		t.Fatalf("load the room while the write committed: %v", err)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room that loaded while this process's write committed stands behind the head")
	}
	ledger.publish()
	// The browser's own append on that room, which is what standing at the head is for.
	requireRoomStillWrites(t, service, artifactID, 1)
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"Agent's paragraph.", "Writing again as peer 1."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document = %q, want it to hold %q", stored, want)
		}
	}
}

// A room that fails under a repair of this process's is not evicted and reloaded while that
// repair commits. A repair - the block-id backfill's stamp here, settlement's on the same
// shape - is written into one room instance before it is appended (applySuppressed), and nothing
// replays it into a room that loaded since but that room's own catch-up: such a room would hold
// none of the repair, stand behind the head, and have to be refused its derived writes, since
// crediting it with the version (tookResidentVersions, which a live write's commit does call
// because its publish then applies the update to the room it reaches) would let its catch-up skip
// the repair and this process version text it never saw.
//
// What keeps this process out of that case is the lock: the writer holds the document's advisory
// lock from before it reads the room's queue until it commits (backfillBlockIDs, settleRoomWithin),
// and a failed room's eviction compacts under that same lock (Compact), so the eviction stands
// there until the repair has committed and allowInject holds every loader behind that eviction.
// The room that loads next therefore reads the repair from the store and is born at the head.
//
// A room of the OTHER process does stand behind the head across such an append, and recovers
// through its catch-up: TestARoomBehindTheHeadKeepsWritingAndCatchesUp pins that case.
func TestAFailedRoomsEvictionWaitsForTheStampsCommitAndReloadsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	// failingBrowserAppendStore fails nothing here; it is the hook that runs just before the
	// backfill's append, inside the transaction that holds the document's advisory lock.
	appends := &failingBrowserAppendStore{VersionedStore: NewPgVersioned(database)}
	service := New(Deps{Store: database, Persistence: appends, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	alignLatestVersionWithUpdates(t, service, artifactID)

	var read int64
	recovered := make(chan error, 1)
	// The room the backfill stamped fails while the stamp's transaction holds the document's
	// lock. Its eviction cannot finish there: the compaction it ends with queues on that lock.
	failUnderTheStamp := func() {
		read = storedHead(t, service.store, artifactID)
		service.failRoom(artifactID, errors.New("test: the stamped room failed under the backfill"))
		go func() { recovered <- service.awaitRoomRecovery(context.Background(), artifactID) }()
		queued := false
		for deadline := time.Now().Add(roomWait(t)); !queued && time.Now().Before(deadline); {
			waits, err := storetest.CountLockWaits(context.Background(), service.store, "%pg_advisory_lock(hashtext%")
			if err != nil {
				t.Errorf("inspect the document's lock waits: %v", err)
				return
			}
			queued = waits > 0
			if !queued {
				time.Sleep(2 * time.Millisecond)
			}
		}
		if !queued {
			t.Error("the failed room's eviction never queued on the document's advisory lock")
			return
		}
		select {
		case err := <-recovered:
			t.Errorf("the failed room was evicted while the stamp's transaction held the document's lock: %v", err)
		default:
		}
	}
	appends.beforeTx.Store(&failUnderTheStamp)
	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill the document's block ids: %v", err)
	}
	if len(reports) != 1 || reports[0].Err != nil || reports[0].Stamped != 1 {
		t.Fatalf("backfill reports = %#v, want the one document, stamping one block", reports)
	}

	// The commit drops the lock, and the eviction the stamp held up finishes.
	select {
	case err := <-recovered:
		if err != nil {
			t.Fatalf("evict the room the backfill stamped: %v", err)
		}
	case <-time.After(roomWait(t)):
		t.Fatal("the failed room was never evicted once the stamp had committed")
	}
	head := storedHead(t, service.store, artifactID)
	if head != read+1 {
		t.Fatalf("the document's head is %d after the stamp, want %d: the stamped room read %d", head, read+1, read)
	}

	// The room that replaces the failed one reads the stamp from the store, so it is born at the
	// head and writes again with nothing refused.
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("reload the room the stamp's commit released: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the reloaded room holds %d unstamped block(s), want the stamp the backfill stored", repairs)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room that loaded once the stamp had committed stands behind the head")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Writing again as peer 1.") {
		t.Fatalf("the stored document = %q, want it to hold the reloaded room's edit", stored)
	}
}

// A room that does stand behind the head - the other process appended what this one's room has
// not caught up - keeps writing: its browser's append is stored at the head, the room is not
// failed or replaced, and once its catch-up takes the other process's row in it stands at the head
// with both edits. Recovery from behind used to be a refusal, a failure and a reload, and a room
// refused, failed, reloaded and refused again was the loop the two-process reproduction fell into.
func TestARoomBehindTheHeadKeepsWritingAndCatchesUp(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob"}, "Bob writes on the other process.\n")
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 2, model.Actor{Kind: "user", ID: "alice"},
		appendBlocks(t, "Alice types on the room behind the head.\n"))
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("the room behind the head failed on its browser's edit: %v", err)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("the room behind the head was replaced")
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	for _, want := range []string{"Bob writes on the other process.", "Alice types on the room behind the head."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document = %q, want it to hold %q", stored, want)
		}
	}
	if outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room); err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	if behind := roomBehind(t, pair.taskA, pair.artifactID); behind {
		t.Fatal("task A's room stands behind the head after its catch-up")
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); markdown != stored {
		t.Fatalf("task A's room renders %q after its catch-up, want the stored document %q", markdown, stored)
	}
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 3)
}

// A browser's append admitted on a history a compaction folded past its room's cursor
// (storedHistoryHolds) lands at the head, past a gap the cursor can never fill: no row at or below
// it is left for a catch-up to read. Left open, the room would send every later keystroke down that
// path again - the whole stored document decoded under the document's lock for each - until a
// notification or a settlement found the history replaced and closed it, which can take tens of
// seconds while the listener redials. So the room is closed once that append is stored, with no
// room sync running here, and the browser's next keystroke reaches a room loaded at the head.
func TestARoomIsReloadedOnceAKeystrokeLandsOnAHistoryACompactionFolded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no seam for the folded-history path", service.persistence)
	}
	var held atomic.Int32
	appends.storedHistoryHeld = func(room string) {
		if room == artifactID {
			held.Add(1)
		}
	}
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	// The connect stores nothing: alice's copy holds nothing the room lacks, and a transaction
	// that changes nothing commits no update (ygo calls no update observer for one,
	// reearth/ygo#350), so her first keystroke is the only append the fold below can meet.
	head := storedHead(t, database, artifactID)
	room := service.srv.GetDoc(artifactID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	typeOver(t, alice, "before", "first keystroke")
	storetest.WaitForLockWaiters(t, holder, 1)
	foldHistoryPastRoom(t, holder, artifactID, head)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}
	waitFor(t, roomWait(t), "alice's first keystroke to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "first keystroke")
	})
	if got := held.Load(); got != 1 {
		t.Fatalf("%d appends were admitted on the folded history, want alice's first keystroke's alone", got)
	}

	waitFor(t, roomWait(t), "the room whose history was folded under it to be closed", func() bool {
		return service.srv.GetDoc(artifactID) != room
	})
	requireEnds(t, alice, "the room whose history was folded under it left alice's browser connected")
	alice = connectWithScope(t, server.URL, artifactID, "alice", "read-write", "first keystroke\n")
	// The reload reads the folded history whole, so the room stands at the head it loaded, and
	// this browser's connect stores nothing to move that head on: the two meet. A room left on
	// the folded history would never meet the head: no stored row at or below its cursor
	// remains for a catch-up to read.
	waitFor(t, roomWait(t), "the reloaded room to stand at the document's stored head", func() bool {
		return !roomBehind(t, service, artifactID)
	})
	typeOver(t, alice, "first keystroke", "second keystroke")
	waitFor(t, roomWait(t), "alice's second keystroke to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "second keystroke")
	})
	if got := held.Load(); got != 1 {
		t.Fatalf("%d appends were admitted on the folded history, want alice's first keystroke's alone: the second went that way too", got)
	}
}
