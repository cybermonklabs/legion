package docs

import (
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
