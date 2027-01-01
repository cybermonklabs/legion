//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A forced close of a document's room used to throw the room's record away, so the next access
// loaded the document afresh. ygo takes the closed room out of its map before the close returns,
// so a browser that opens the document in between registers on that record (authorize registers a
// browser before its room is loaded or joined), the room that browser's connect loads registers on
// it too, and an edit typed in that room is credited and recorded on it. Throwing the record away
// lost all three: the person's keystrokes were credited to nobody, and the version that carried
// them listed no author for them.
//
// Each path but Quiesce, which only the browser-test hook calls, that closes a room and settles
// its record itself has a row. The first two are closeReservedRoom's (a settlement whose room's
// stored history was replaced, and the catch-up's close of such a room); the last two are
// evictRoom's (Evict and a failed room's eviction).
func TestAForcedCloseKeepsTheBrowserThatJoinedWhileItRan(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	const connection = 7
	for _, closer := range []struct {
		name  string
		loads bool
		force func(t *testing.T, service *Service, artifactID string, live *crdt.Doc)
	}{
		{"a settlement on a replaced history", true, func(t *testing.T, service *Service, artifactID string, live *crdt.Doc) {
			state := service.room(artifactID)
			state.mu.Lock()
			generation := state.roomGeneration
			state.mu.Unlock()
			service.reloadReplacedRoom(context.Background(), artifactID, state, generation, live,
				errors.New("the document's stored history was replaced under its room"))
		}},
		{"the catch-up's close of a replaced history", true, func(t *testing.T, service *Service, artifactID string, live *crdt.Doc) {
			closed, err := awaitCatchUpClose(t, service, artifactID, live)
			if err != nil {
				t.Fatalf("close the room the catch-up found on a replaced history: %v", err)
			}
			if !closed {
				t.Fatal("the catch-up's close closed no room")
			}
		}},
		{"Evict", true, func(t *testing.T, service *Service, artifactID string, _ *crdt.Doc) {
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict the document's room: %v", err)
			}
		}},
		{"a failed room's eviction", false, func(t *testing.T, service *Service, artifactID string, _ *crdt.Doc) {
			service.failRoom(artifactID, errors.New("the room failed"))
			testwait.Until(t, "the failed room's eviction to settle its record", func() (error, bool) {
				failure := service.roomFailure(artifactID)
				return failure, failure == nil
			})
		}},
	} {
		t.Run(closer.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatal("the document's room is not resident")
			}

			var joined atomic.Bool
			waits := testwait.Context(t)
			service.afterRoomClosed = func(room string) {
				if room != artifactID || !joined.CompareAndSwap(false, true) {
					return
				}
				service.addConnection(artifactID, connection, bob)
				if !closer.loads {
					return
				}
				if err := service.warmLiveDocument(waits, artifactID); err != nil {
					t.Errorf("load the room that replaces the closed one: %v", err)
					return
				}
				if err := editHandoverRoomAsPeer(service, artifactID, replaceRun("before", "before, typed by bob")); err != nil {
					t.Errorf("type as bob in the room that replaces the closed one: %v", err)
				}
			}
			closer.force(t, service, artifactID, live)
			if !joined.Load() {
				t.Fatal("the close never reached the window a browser joins the record in")
			}

			state := service.room(artifactID)
			state.mu.Lock()
			actor, connected := state.connected[connection]
			state.mu.Unlock()
			if !connected {
				t.Fatal("the record the service holds lists no browser; the close dropped the one that joined while it ran")
			}
			if actor.Kind != bob.Kind || actor.ID != bob.ID {
				t.Fatalf("the record lists %+v for the browser that joined while the room closed, want %+v", actor, bob)
			}

			if !closer.loads {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("reload the document's room: %v", err)
				}
				editAsPeer(t, service, artifactID, replaceRun("before", "before, typed by bob"))
			}
			settleCurrentGeneration(t, service, artifactID)
			number := latestVersionNumber(t, service, artifactID)
			authors := versionAuthors(t, service.store, artifactID, number)
			if len(authors) != 1 || authors[0].ID != bob.ID {
				t.Fatalf("version %d lists %+v, want the browser that was connected for the edit: %+v",
					number, authors, []model.Actor{bob})
			}
			if markdown, _ := latestVersionOf(t, service.store, artifactID); markdown != "before, typed by bob\n" {
				t.Fatalf("version %d holds %q, want the browser's edit", number, markdown)
			}
		})
	}
}

func awaitCatchUpClose(t *testing.T, service *Service, artifactID string, live *crdt.Doc) (bool, error) {
	t.Helper()
	ctx := testwait.Context(t)
	var closed bool
	var err error
	testwait.Returns(t, "the catch-up's close of a room on a replaced history", func() {
		closed, err = service.closeRoomBehindHead(ctx, artifactID, live)
	})
	return closed, err
}

func editHandoverRoomAsPeer(service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) error {
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		return errors.New("document room is not resident")
	}
	_, update, err := peerEditUpdate(room, edit)
	if err != nil {
		return err
	}
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		return fmt.Errorf("apply the peer's edit to the room: %w", err)
	}
	return nil
}

// If this test fails because it is brittle, delete it.
func TestAForcedCloseKeepsWhatTheRoomThatReplacedItLoaded(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#transport urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n"
	bob := model.Actor{Kind: "user", ID: "bob"}
	closeWithABrowserJoining := func(t *testing.T, service *Service, artifactID string) *roomState {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, server.Close)
		var joined atomic.Bool
		service.afterRoomClosed = func(room string) {
			if room != artifactID || !joined.CompareAndSwap(false, true) {
				return
			}
			connectPeer(t, server.URL, artifactID, "bob")
			testwait.Until(t, "the browser's room to load onto the record the close is settling", func() (string, bool) {
				if service.srv.GetDoc(artifactID) == nil {
					return "document room is not resident", false
				}
				return "document room is resident", true
			})
		}
		if err := service.Evict(context.Background(), artifactID); err != nil {
			t.Fatalf("evict the document's room: %v", err)
		}
		if !joined.Load() {
			t.Fatal("the close never reached the window a room loads in")
		}
		return service.room(artifactID)
	}

	t.Run("the closed issue its load read", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "before")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		if _, err := service.store.Pool.Exec(context.Background(),
			`update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
			t.Fatalf("close the issue: %v", err)
		}

		state := closeWithABrowserJoining(t, service, artifactID)
		state.mu.Lock()
		closed := state.closed
		browsers := len(state.connected)
		state.mu.Unlock()
		if browsers != 1 {
			t.Fatalf("the record the service holds lists %d browsers, want the one that joined while the room closed", browsers)
		}
		if !closed {
			t.Fatal("the record the service holds forgot that the document's issue is closed")
		}
	})

	t.Run("the ask blocks and settlement its load read", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, ask)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		service.addConnection(artifactID, 1, bob)
		editAsPeer(t, service, artifactID, replaceRun("Which transport?", "Which transport, bob?"))
		service.removeConnection(artifactID, 1)
		waitForLandedAppends(t, service, artifactID)
		waitForSettlementOwed(t, service, artifactID)

		state := closeWithABrowserJoining(t, service, artifactID)
		state.mu.Lock()
		_, held := state.askBlocks["transport"]
		blocks := state.askBlocks
		armed := service.isSettleTimerArmed(state.settle)
		state.mu.Unlock()
		if !held {
			t.Fatalf("the record the service holds knows the ask blocks %v, want the one the document holds", blocks)
		}
		if source := pendingSettlementActor(t, service, artifactID); source == nil || source.ID != bob.ID {
			t.Fatalf("the pending settlement names %+v as the document's latest edit source, want %+v", source, bob)
		}
		if !armed {
			t.Fatal("the record carries no armed settlement; the one the replacement room's load armed went with the record")
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAReloadedRoomsSettlementTakesTheStoredEditSource(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	service.recordActor(t, artifactID, alice)
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into doc_settlements_pending (artifact_id, last_actor) values ($1, null)
		on conflict (artifact_id) do update set last_actor = null
	`, artifactID); err != nil {
		t.Fatalf("record the other process's edit as naming no source: %v", err)
	}
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("reload the document's room: %v", err)
	}

	recorded := pendingSettlementActor(t, service, artifactID)
	state := service.room(artifactID)
	state.mu.Lock()
	credit := settlementAuthors(state, map[string]model.Actor{actorKey(alice): alice}, recorded, false, nil, everyCredit)
	state.mu.Unlock()
	if recorded != nil {
		t.Fatalf("the reload left the stored row naming %+v as the latest edit source, want none, as the other process wrote it", recorded)
	}
	if credit.actor != SettlementActor {
		t.Fatalf("the settlement would name %+v on its version, want %+v", credit.actor, SettlementActor)
	}
}

// The record a forced close keeps can hold the failures of the room that replaced the closed one
// by the time the close returns: that room loaded onto it and its settlement ran. The close counts
// none of them as the closed room's, so a third failure of the replacement still fails it.
// If this test fails because it is brittle, delete it.
func TestAForcedCloseKeepsTheFailuresOfTheRoomThatReplacedIt(t *testing.T) {
	t.Parallel()
	for _, closer := range []struct {
		name  string
		force func(t *testing.T, service *Service, artifactID string, live *crdt.Doc)
	}{
		{"the catch-up's close of a replaced history", func(t *testing.T, service *Service, artifactID string, live *crdt.Doc) {
			if _, err := awaitCatchUpClose(t, service, artifactID, live); err != nil {
				t.Fatalf("close the room the catch-up found on a replaced history: %v", err)
			}
		}},
		{"Evict", func(t *testing.T, service *Service, artifactID string, _ *crdt.Doc) {
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict the document's room: %v", err)
			}
		}},
	} {
		t.Run(closer.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			state := service.room(artifactID)
			state.mu.Lock()
			state.settleFailures = 2
			state.mu.Unlock()
			service.afterRoomClosed = func(room string) {
				if room != artifactID {
					return
				}
				state.mu.Lock()
				state.settleFailures++
				state.mu.Unlock()
			}
			closer.force(t, service, artifactID, live)
			state.mu.Lock()
			failures := state.settleFailures
			state.mu.Unlock()
			if failures != 1 {
				t.Fatalf("the kept record counts %d settlement failures, want the replacement's one: the closed room's two end with it, the replacement's stand", failures)
			}
		})
	}
}

// An issue's close moves its rooms' generation, as a forced close does, and the record of a room
// it closes can outlive the close. The failures the closed room's settlements counted end there,
// so the room of a reopened issue starts its own count, as the room that replaces a force-closed
// one does.
// If this test fails because it is brittle, delete it.
func TestAnIssueCloseEndsItsRoomsSettlementFailures(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	state := service.room(artifactID)
	state.mu.Lock()
	state.settleFailures = 2
	state.mu.Unlock()

	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the document's issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")

	state.mu.Lock()
	failures := state.settleFailures
	closed := state.closed
	state.mu.Unlock()
	if !closed {
		t.Fatal("the issue's close did not reach the document's record, so nothing here is tested")
	}
	if failures != 0 {
		t.Fatalf("the record counts %d settlement failures after its issue closed, want none: the closed room's end with it", failures)
	}
}

// The two shapes of a failed room's update, through the persistence adapter itself.
//
// One is handed on while the failure stands: the service drops it, the browser resends it to the
// room that replaces this one, and the work the record counts for it ends there. Left counted, it
// is an append no callback can ever finish, and the record - or the one registered in its place,
// which carries what the room's persistence never took - waits on it for ever: its settlement
// retries without end, and the record is never released (unusedLocked).
//
// The other is handed on after the hand-over, by ygo's stranded persistence once the eviction has
// cleared the failure. That one is stored, and it must still carry the class and the credit its
// observer recorded, or the person who typed it is on no version and in no pending row.
func TestAFailedRoomsUpdatesEndOrMoveWithTheRecordThatReplacesIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
	state := service.room(artifactID)

	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 11, bob)
	hold := &roomHold{}
	browser := &struct{ name string }{"bob's browser"}
	service.keepOpen(state)
	dropped := []byte("the update the failure dropped")
	droppedCredit := service.creditContentChange(artifactID, browser, hold, nil)
	service.queueUpdateClass(artifactID, dropped,
		documentUpdateClass{seq: 1, contentChanged: true, durable: true, credit: droppedCredit}, false)
	_, stranded := peerEdit(t, service.srv.GetDoc(artifactID), appendBlocks(t, "typed while the room was failing.\n"))
	service.queueUpdateClass(artifactID, stranded,
		documentUpdateClass{seq: 2, contentChanged: true, durable: true, credit: service.creditContentChange(artifactID, browser, hold, nil)}, false)
	state.mu.Lock()
	state.failed = errors.New("the room failed on an append")
	state.mu.Unlock()
	if err := adapter.StoreUpdate(artifactID, dropped); err != nil {
		t.Fatalf("hand the failed room's update to its persistence: %v", err)
	}
	state.mu.Lock()
	pending, appends := state.pendingUpdates, state.durableAppends.Load()
	inflight := len(state.inflight)
	state.failed = nil
	service.handOverFailedRoomLocked(artifactID, state)
	state.mu.Unlock()
	if pending != 1 || appends != 1 {
		t.Fatalf("the failed room's record counts %d pending updates and %d appends after an update it dropped, want 1 and 1: the dropped update's own count must end with it",
			pending, appends)
	}
	if inflight != 1 {
		t.Fatalf("the failed room's record holds %d in-flight credits after an update it dropped, want 1: the dropped update's own credit must land with it", inflight)
	}

	successor := service.room(artifactID)
	if successor == state {
		t.Fatal("the failed room's record was kept, so nothing here is tested")
	}
	successor.mu.Lock()
	pending, appends = successor.pendingUpdates, successor.durableAppends.Load()
	keeps := successor.keptAtLocked(service.roomIdleClock.Now())
	successor.mu.Unlock()
	if !keeps {
		t.Error("the record that replaced the failed room lets its document close with its last use, want the document open for 30 minutes after the agent's edit")
	}
	if pending != 1 || appends != 1 {
		t.Fatalf("the record that replaced the failed room counts %d pending updates and %d appends, want 1 and 1: the update the room's persistence never took, and no other", pending, appends)
	}
	if err := adapter.StoreUpdate(artifactID, stranded); err != nil {
		t.Fatalf("hand the stranded update on after the hand-over: %v", err)
	}
	if _, _, droppedFound := service.consumeUpdateClass(artifactID, dropped); droppedFound {
		t.Fatal("the update the failure dropped was carried to the record that replaced the failed room")
	}
	successor.mu.Lock()
	pending, appends = successor.pendingUpdates, successor.durableAppends.Load()
	successor.mu.Unlock()
	if pending != 0 || appends != 0 {
		t.Fatalf("the record counts %d pending updates and %d appends once its carried append was stored, want none", pending, appends)
	}
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "typed while the room was failing.") {
		t.Fatalf("the stored document after the stranded append = %q, want the paragraph it carried", stored)
	}
	if authors := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("the document's pending authors after the stranded append = %v, want %v among them: that keystroke's author is credited to nobody otherwise", authors, bob)
	}
}
