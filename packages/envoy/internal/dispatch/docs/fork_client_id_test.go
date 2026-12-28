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

type forkHistoryEditStore struct {
	forkHistoryStore
}

func (p *forkHistoryEditStore) loadForEdit(ctx context.Context, _ string, client crdt.ClientID) (LoadedDocument, error) {
	doc, err := editDocument(memoryUpdates(ctx, [][]byte{p.update}), client, maxUpdateItems)
	return LoadedDocument{Doc: doc, Stamp: DocumentStamp{Version: 1}}, err
}

func TestAFirstForkTracksTheClientIDItsHistoryLeavesIt(t *testing.T) {
	t.Parallel()
	for _, fork := range []string{"warm", "cold", "cold one decode"} {
		t.Run(fork, func(t *testing.T) {
			room := newDocumentCopy(crdt.WithClientID(7))
			room.Transact(typeParagraph(room, "old"))
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			write := &liveWrite{artifactID: "r", clientID: 7, state: newRoomState()}
			history := forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(room, nil)}
			var forked *crdt.Doc
			var err error
			switch fork {
			case "warm":
				forked, err = service.warmFork(write, room)
			case "cold":
				service.persistence = &history
				forked, err = service.coldFork(context.Background(), write, 1, 0)
			default:
				service.persistence = &forkHistoryEditStore{forkHistoryStore: history}
				forked, err = service.coldFork(context.Background(), write, 1, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			if forked.ClientID() == 7 {
				t.Fatal("the fixture did not rotate the colliding client ID")
			}
			if write.clientID != forked.ClientID() {
				t.Fatalf("write client ID = %d, fork client ID = %d", write.clientID, forked.ClientID())
			}
			forked.Transact(typeParagraph(forked, "new"))
			tracked, err := pmdoc.AuthoredTextRuns(forked.GetXmlFragment(fragmentName), write.clientID, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tracked) == 0 {
				t.Fatal("the write's client ID tracks none of its inserted text")
			}
		})
	}
}
