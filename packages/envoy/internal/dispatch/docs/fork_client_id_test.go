package docs

import (
	"context"
	"strings"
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

func TestAFirstForkTracksTheClientIDItsHistoryLeavesIt(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		name := "warm"
		if cold {
			name = "cold"
		}
		t.Run(name, func(t *testing.T) {
			room := newDocumentCopy(crdt.WithClientID(7))
			room.Transact(typeParagraph("old"))
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			write := service.newLiveWrite("r", pmdoc.CurrentSchemaContext())
			write.clientID, write.state = 7, newRoomState()
			authored := room
			if cold {
				service.persistence = &forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(room, nil)}
				if err := service.coldFork(context.Background(), write, 1, 0); err != nil {
					t.Fatal(err)
				}
				authored = write.private
				if write.clientID != authored.ClientID() {
					t.Fatalf("write client ID = %d, private document client ID = %d", write.clientID, authored.ClientID())
				}
			} else {
				// A warm write speculates on the room itself, and the room already holds the
				// client the write was opened with, so the first speculation draws another
				// before it writes anything (speculateOperation).
				if _, _, err := service.speculateOperation(write, room, func(*crdt.Transaction) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if write.clientID == 7 {
				t.Fatal("the fixture did not rotate the colliding client ID")
			}
			before := crdt.EncodeStateAsUpdateV1(authored, nil)
			update, _, err := service.speculateOperation(write, authored, func(txn *crdt.Transaction) error {
				typeParagraph("new")(txn)
				return nil
			})
			if err != nil || len(update) == 0 {
				t.Fatalf("the write's own speculation answered %d bytes and %v, want an update authored by its client", len(update), err)
			}
			if tracked, err := pmdoc.AuthoredTextRuns(authored.GetXmlFragment(fragmentName), write.clientID, 0, nil); err != nil {
				t.Fatal(err)
			} else if len(tracked) != 0 {
				t.Fatal("the speculation left its text in the document it ran on")
			}
			applied := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(applied, before, nil); err != nil {
				t.Fatalf("apply base state: %v", err)
			}
			if err := crdt.ApplyUpdateV1(applied, update, nil); err != nil {
				t.Fatalf("apply speculated update: %v", err)
			}
			runs, err := pmdoc.AuthoredTextRuns(applied.GetXmlFragment(fragmentName), write.clientID, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			var authoredLen uint64
			for _, blockRuns := range runs {
				for _, run := range blockRuns {
					authoredLen += run.To - run.From
				}
			}
			if authoredLen != uint64(len("new")) {
				t.Fatalf("applied update authored %d runes for rotated client %d (%+v), want %d", authoredLen, write.clientID, runs, len("new"))
			}
			tree, err := pmdoc.Read(applied.GetXmlFragment(fragmentName))
			if err != nil {
				t.Fatalf("read applied document: %v", err)
			}
			if got := pmdoc.TextContent(tree); !strings.Contains(got, "new") {
				t.Fatalf("applied document text = %q, want %q", got, "new")
			}
		})
	}
}
