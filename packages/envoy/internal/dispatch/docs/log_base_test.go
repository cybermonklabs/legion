package docs

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roomLogHoldsBase is what the head's RoomLogHoldsBaseForTest answers for artifactID's resident
// room: it runs the room's own drain of its update log under deliver and answers whether that
// drain handed over a base.
func roomLogHoldsBase(service *Service, artifactID string) (bool, error) {
	method, err := headMethod(service, "RoomLogHoldsBaseForTest")
	if err != nil {
		return false, err
	}
	if want := reflect.TypeOf(func(string) (bool, error) { return false, nil }); method.Type() != want {
		return false, fmt.Errorf("RoomLogHoldsBaseForTest is %s, want %s", method.Type(), want)
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(artifactID)})
	if failed, _ := out[1].Interface().(error); failed != nil {
		return false, failed
	}
	return out[0].Bool(), nil
}

// overTheItemCap is a peer's update whose header declares one item more than one document update
// may carry (maxUpdateItems): ygo's apply refuses it as it decodes it, before it integrates
// anything.
func overTheItemCap() []byte {
	update := encoding.NewEncoder()
	update.WriteVarUint(1)
	update.WriteVarUint(maxUpdateItems + 1)
	return update.Bytes()
}

// watchRefusedPeerUpdates wraps the service's peer update hook (ygo's Server.OnPeerUpdate, which
// ygo reads for each update it applies) so that each update of artifactID's room the apply refuses
// is counted. It must run before the test's server starts.
func watchRefusedPeerUpdates(service *Service, artifactID string) *atomic.Int64 {
	refused := &atomic.Int64{}
	hook := service.srv.OnPeerUpdate
	service.srv.OnPeerUpdate = func(info ygws.PeerUpdateInfo, apply func() error) error {
		err := hook(info, apply)
		if err != nil && info.Room == artifactID {
			refused.Add(1)
		}
		return err
	}
	return refused
}

// connectReadOnlyPeer connects login's browser to artifactID's room through the document server at
// serverURL as a page that presents no schema version, which the live fleet does not admit
// (schemaFleet.admits), so the room admits it read-only on an open issue's document, and fails
// unless the room granted it "readonly" and it holds text, the stored document's. Unlike a closed
// issue's reader, it leaves the room taking edits, which a closed issue's room refuses until it
// reloads.
func connectReadOnlyPeer(t *testing.T, serverURL, artifactID, login, text string) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID
	peer := docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
	return requireScopeAndText(t, peer, login, "readonly", text)
}

// logBaseIdle is what leaves a loaded room idle in TestALoadedRoomKeepsNoLogBase, with no edit.
type logBaseIdle int

const (
	// idleAfterReadOnlyPeer: a read-only peer's connection (connectReadOnlyPeer).
	idleAfterReadOnlyPeer logBaseIdle = iota
	// idleAfterWarm: warmLiveDocument, a call of Server.Apply that commits nothing.
	idleAfterWarm
	// idleAfterRefusedUpdate: a peer's update that ygo's bounded apply refuses, one over the room's
	// item cap (overTheItemCap).
	idleAfterRefusedUpdate
)

func (idle logBaseIdle) String() string {
	switch idle {
	case idleAfterReadOnlyPeer:
		return "a read-only peer's connection"
	case idleAfterWarm:
		return "warmLiveDocument"
	}
	return "a peer's update refused over the item cap"
}

// TestALoadedRoomKeepsNoLogBase holds that a loaded room drops the base its update log records at
// the first transaction after the log opens: a room loaded from the store, and one loaded from a
// socket admission's preload, each left idle after a read-only peer's connection, after
// warmLiveDocument, and after a peer's update refused over the item cap, with no edit. In each, the
// room's own drain hands over no base (RoomLogHoldsBaseForTest, head only: a base run fails naming
// the method, since the base's replica takes the base at its first drain, which an idle room never
// runs), and the room's first edit afterwards is position 1 with the class the replay gives it
// (bootstrapRow, checked in both trees). The room loaded from the preload is handed the document
// the admission decoded (requireHandedLoad, head only), so its load decodes nothing.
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
	if preload {
		t.Run("head only: the load was handed the document the socket's admission decoded", func(t *testing.T) {
			requireHandedLoad(t, room)
		})
	}
}
