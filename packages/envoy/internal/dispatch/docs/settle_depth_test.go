package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

func TestSettlementSkipsACraftedTreeOutsideTheSchema(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) error
	}{
		{"a tree over the depth bound", func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) error {
			fragment := doc.GetXmlFragment(fragmentName)
			transact(func(txn *crdt.Transaction) {
				crafted.WriteDeepChain(txn, fragment, pmdoc.MaxTreeDepth+1, "a")
			})
			return nil
		}},
		{"a mark nested past the bound", func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) error {
			peer := crdt.New()
			if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
				return err
			}
			update, err := crafted.NestedLinkUpdate(peer, crafted.NestedValue(100))
			if err != nil {
				return err
			}
			return crdt.ApplyUpdateV1(doc, update, "peer")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")

			var writeErr error
			if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
				writeErr = test.write(doc, transact)
			}); (err != nil && !errors.Is(err, websocket.ErrNoChanges)) || writeErr != nil {
				t.Fatalf("write crafted CRDT tree: %v %v", err, writeErr)
			}

			state := service.room(artifactID)
			state.mu.Lock()
			generation := state.roomGeneration
			state.mu.Unlock()
			service.settleRoom(artifactID, generation)

			var versions int
			if err := service.store.Pool.QueryRow(context.Background(), `
				select count(*) from artifact_versions where artifact_id = $1
			`, artifactID).Scan(&versions); err != nil {
				t.Fatalf("count document versions: %v", err)
			}
			if versions != 1 {
				t.Fatalf("settlement wrote %d versions for a document outside the schema, want 1", versions)
			}
			if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
				t.Fatalf("read the document: %v, want ErrDocSchema", err)
			}
			waitForSettlementOwed(t, service, artifactID)
			state.mu.Lock()
			defer state.mu.Unlock()
			if state.failed != nil {
				t.Fatalf("settlement failed the live room: %v", state.failed)
			}
			if state.settleFailures != 0 {
				t.Fatalf("settlement recorded %d failures for a document outside the schema", state.settleFailures)
			}
			if _, held := service.rooms.Load(artifactID); !held {
				t.Fatal("settlement that stopped at ErrDocSchema removed the document's state")
			}
		})
	}
}
