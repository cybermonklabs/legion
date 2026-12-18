//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALoadedRoomKeepsNoLogBase holds that a loaded room drops the base its update log records at
// the first transaction after the log opens: a room loaded from the store, and one loaded from a
// socket admission's preload, each left idle after a read-only peer's connection, after
// warmLiveDocument, and after a peer's update refused over the item cap, with no edit. In each, the
// room's own drain hands over no base (RoomLogHoldsBaseForTest, head only: a base run fails naming
// the method, since the base's replica takes the base at its first drain, which an idle room never
// runs), and the room's first edit afterwards is position 1 with the class the replay gives it
// (bootstrapRow, checked in both trees).
func TestALoadedRoomKeepsNoLogBase(t *testing.T) {
	t.Parallel()
	for _, preload := range []bool{false, true} {
		loaded := "loaded from the store"
		if preload {
			loaded = "loaded from a socket admission's preload"
		}
		for _, idle := range []logBaseIdle{idleAfterReadOnlyPeer, idleAfterWarm, idleAfterRefusedUpdate} {
			t.Run(loaded+", idle after "+idle.String(), func(t *testing.T) {
				t.Parallel()
				loadedRoomKeepsNoLogBase(t, preload, idle)
			})
		}
	}
}

func loadedRoomKeepsNoLogBase(t *testing.T, preload bool, idle logBaseIdle) {
	ctx := context.Background()
	fixture := identifiedFixture(t, classifiedProse)
	ids := topBlockIDs(fixture)
	text, err := pmdoc.Render(fixture)
	if err != nil {
		t.Fatalf("render the fixture: %v", err)
	}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	var refused *atomic.Int64
	if idle == idleAfterRefusedUpdate {
		refused = watchRefusedPeerUpdates(room.service, room.artifactID)
	}
	var renders atomic.Int64
	room.service.admissionRendered = func(name string) {
		if name == room.artifactID {
			renders.Add(1)
		}
	}
	room.server = newTestServer(t, room.service)

	var peer *docstest.Peer
	connect := func() {
		if idle == idleAfterReadOnlyPeer {
			peer = connectReadOnlyPeer(t, room.server.URL, room.artifactID, "alice", text)
			return
		}
		peer = connectWriter(t, room.server.URL, room.artifactID, "alice")
		if err := peer.AwaitText(t, peerMarkdown, text); err != nil {
			t.Fatalf("the browser never held the room's document: %v", err)
		}
	}
	if preload {
		// The socket's admission reads and renders the cold room, and offers both to the room's
		// load, which takes them (takePreload) and renders nothing itself.
		connect()
		room.attach(t)
		if got := renders.Load(); got != 1 {
			t.Errorf("the socket's open rendered the document %d times, want once: the load took the admission's preload", got)
		}
	} else {
		room.load(t)
		if idle != idleAfterWarm {
			connect()
		}
	}

	switch idle {
	case idleAfterWarm:
		if err := room.service.warmLiveDocument(ctx, room.artifactID); err != nil {
			t.Fatalf("warmLiveDocument on the loaded room: %v", err)
		}
	case idleAfterRefusedUpdate:
		sendRaw(t, peer, overTheItemCap())
		testwait.Until(t, "the room's apply to refuse the update over the item cap", func() (int64, bool) {
			count := refused.Load()
			return count, count > 0
		})
	}
	if live := room.live(t); live.PendingStats().Items != 0 || live.PendingStats().DeleteRanges != 0 {
		t.Errorf("the idle room parks %+v, want nothing", live.PendingStats())
	}

	holdsBase, holdsBaseErr := roomLogHoldsBase(room.service, room.artifactID)
	row := bootstrapRow(t, room, ids, nil)
	t.Run("both trees: the first edit is position 1 with the replay's class", row.checkBothTrees)
	t.Run("head only: the idle room's own drain hands over no base", func(t *testing.T) {
		if holdsBaseErr != nil {
			t.Error(holdsBaseErr)
			return
		}
		if holdsBase {
			t.Errorf("the room's own drain handed over a base after %s with no edit, want none: the load drops it", idle)
		}
	})
}
