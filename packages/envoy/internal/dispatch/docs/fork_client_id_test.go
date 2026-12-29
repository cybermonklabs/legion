package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type forkHistoryStore struct {
	VersionedStore
	update []byte
}

func (p *forkHistoryStore) Load(context.Context, string) (persistence.LoadResult, error) {
	return persistence.LoadResult{Update: p.update, Version: 1}, nil
}

func (p *forkHistoryStore) LoadRoom(context.Context, string) (StoredLoad, error) {
	return StoredLoad{Update: p.update, Version: 1}, nil
}

func TestAFirstForkTracksTheClientIDItsHistoryLeavesIt(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		name := "warm"
		if cold {
			name = "cold"
		}
		t.Run(name, func(t *testing.T) {
			room := newDocumentCopy(crdt.WithClientID(7))
			room.Transact(typeParagraph(room, "old"))
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			write := &liveWrite{artifactID: "r", clientID: 7, state: newRoomState()}
			authored := room
			if cold {
				service.persistence = &forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(room, nil)}
				if err := service.coldFork(context.Background(), write, historyHead{head: 1}, 0); err != nil {
					t.Fatal(err)
				}
				authored = write.private
				if write.clientID != authored.ClientID() {
					t.Fatalf("write client ID = %d, its document's client ID = %d", write.clientID, authored.ClientID())
				}
			} else if _, _, err := service.speculateOperation(write, room, func(*crdt.Transaction) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if write.clientID == 7 {
				t.Fatal("the fixture did not rotate the colliding client ID")
			}
			base := crdt.EncodeStateAsUpdateV1(authored, nil)
			typeNew := typeParagraph(authored, "new")
			update, _, err := service.speculateOperation(write, authored, func(txn *crdt.Transaction) error {
				typeNew(txn)
				return nil
			})
			if err != nil || len(update) == 0 {
				t.Fatalf("the write's speculation answered %d bytes and %v, want an update its client authored", len(update), err)
			}
			applied := newDocumentCopy()
			for _, state := range [][]byte{base, update} {
				if err := crdt.ApplyUpdateV1(applied, state, nil); err != nil {
					t.Fatal(err)
				}
			}
			tracked, err := pmdoc.AuthoredTextRuns(applied.GetXmlFragment(fragmentName), write.clientID, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tracked) == 0 {
				t.Fatal("the write's client ID tracks none of its inserted text")
			}
		})
	}
}
