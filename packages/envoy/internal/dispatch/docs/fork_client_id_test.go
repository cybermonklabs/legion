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
	update     []byte
	generation int64
}

func (p *forkHistoryStore) Load(context.Context, string) (persistence.LoadResult, error) {
	return persistence.LoadResult{Update: p.update, Version: 1}, nil
}

func (p *forkHistoryStore) LoadRoom(context.Context, string) (StoredLoad, error) {
	return StoredLoad{Update: p.update, Version: 1, Generation: p.generation}, nil
}

func (p *forkHistoryStore) LoadForEdit(context.Context, string, crdt.ClientID) (LoadedDocument, error) {
	return LoadedDocument{}, nil
}

type forkHistoryEditStore struct {
	forkHistoryStore
}

func (p *forkHistoryEditStore) LoadForEdit(ctx context.Context, _ string, client crdt.ClientID) (LoadedDocument, error) {
	doc, err := editDocument(ctx, memoryUpdates([][]byte{p.update}), client, maxUpdateItems)
	return LoadedDocument{Doc: doc, Stamp: DocumentStamp{Version: 1}, Generation: p.generation}, err
}

func TestAFirstForkTracksTheClientIDItsHistoryLeavesIt(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"warm", "cold", "cold one decode"} {
		t.Run(source, func(t *testing.T) {
			room := newDocumentCopy(crdt.WithClientID(7))
			room.Transact(typeParagraph(room, "old"))
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			write := &liveWrite{artifactID: "r", clientID: 7, state: newRoomState()}
			authored := room
			if source != "warm" {
				history := forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(room, nil), generation: 3}
				service.persistence = &history
				if source == "cold one decode" {
					service.persistence = &forkHistoryEditStore{forkHistoryStore: history}
				}
				if err := service.coldFork(context.Background(), write, historyHead{head: 1, generation: history.generation}, 0); err != nil {
					t.Fatal(err)
				}
				if write.generation != history.generation {
					t.Fatalf("the cold write's history generation = %d, want its load's %d", write.generation, history.generation)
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

func TestAStoredStateKeepsTheWritesClientExceptAfterAbandonOrAnExternalCollision(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		abandoned bool
		external  bool
	}{
		{name: "own update"},
		{name: "abandoned operation", abandoned: true},
		{name: "external collision", external: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const client crdt.ClientID = 23
			baseClient := crdt.ClientID(17)
			if test.external {
				baseClient = client
			}
			base := newDocumentCopy(crdt.WithClientID(baseClient))
			defer base.Destroy()
			base.Transact(typeParagraph(base, "old"))
			state := crdt.EncodeStateAsUpdateV1(base, nil)
			write := &liveWrite{artifactID: "r", clientID: client}
			if !test.external {
				own, err := buildFork(client, state)
				if err != nil {
					t.Fatal(err)
				}
				defer own.Destroy()
				own.Transact(typeParagraph(own, "new"))
				write.updates = [][]byte{crdt.EncodeStateAsUpdateV1(own, base.StateVector())}
				if test.abandoned {
					write.replayed = len(write.updates)
				}
			}
			service := &Service{persistence: &forkHistoryStore{update: state}}
			stored, err := service.writeStoredState(context.Background(), write)
			if err != nil {
				t.Fatal(err)
			}
			defer stored.Destroy()
			rotate := test.abandoned || test.external
			if (write.clientID != client) != rotate {
				t.Fatalf("the stored state left client %d, want rotation=%t from %d", write.clientID, rotate, client)
			}
			if rotate && write.clientID != stored.ClientID() {
				t.Fatalf("the rotated write's client = %d, want its stored state's client %d", write.clientID, stored.ClientID())
			}
			if !test.external {
				if tree, err := treeOf(stored); err != nil || pmdoc.TextContent(tree) != "newold" {
					t.Fatalf("the stored state lost its own update: tree=%v error=%v", tree, err)
				}
			}
			typeLater := typeParagraph(stored, "later")
			since := stored.StateVector()[write.clientID]
			update, _, err := service.speculateOperation(write, stored, func(txn *crdt.Transaction) error {
				typeLater(txn)
				return nil
			})
			if err != nil || len(update) == 0 {
				t.Fatalf("the later operation produced %d bytes and %v, want an update", len(update), err)
			}
			applied := newDocumentCopy()
			defer applied.Destroy()
			if err := crdt.ApplyUpdateV1(applied, crdt.EncodeStateAsUpdateV1(stored, nil), nil); err != nil {
				t.Fatal(err)
			}
			if err := crdt.ApplyUpdateV1(applied, update, nil); err != nil {
				t.Fatal(err)
			}
			authored, err := pmdoc.AuthoredTextRuns(applied.GetXmlFragment(fragmentName), write.clientID, since, nil)
			if err != nil || len(authored) == 0 {
				t.Fatalf("the later operation authored no tracked text: %v, %v", authored, err)
			}
		})
	}
}
