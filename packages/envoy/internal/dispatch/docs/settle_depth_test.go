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
			state.mu.Lock()
			defer state.mu.Unlock()
			if state.failed != nil {
				t.Fatalf("settlement failed the live room: %v", state.failed)
			}
			if state.settleFailures != 0 {
				t.Fatalf("settlement recorded %d failures for a document outside the schema", state.settleFailures)
			}
			if !state.unsettled {
				t.Fatal("settlement that stopped at ErrDocSchema released the document's unsettled state")
			}
			if _, held := service.rooms.Load(artifactID); !held {
				t.Fatal("settlement that stopped at ErrDocSchema removed the document's state")
			}
		})
	}
}

func TestMarkWalksTellATreeDeepenedSinceTheirReadAsOutsideTheSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, test := range []struct {
		name  string
		setUp func(t *testing.T, service *Service, artifactID string)
		write func(service *Service, artifactID string) error
	}{
		{
			name: "sweeping an unrecorded mark",
			setUp: func(t *testing.T, service *Service, artifactID string) {
				browserMark(t, service, artifactID, "proofComment", "dangling", "brown")
			},
			write: func(service *Service, artifactID string) error {
				return service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: "proofComment", ID: "dangling"}})
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox")
			test.setUp(t, service, artifactID)
			var fragment *crdt.YXmlFragment
			if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
				fragment = doc.GetXmlFragment(fragmentName)
			}); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
				t.Fatalf("warm the live document: %v", err)
			}
			deepened := false
			service.inServiceTransaction = func(txn *crdt.Transaction) {
				if !deepened {
					deepened = true
					crafted.WriteDeepChain(txn, fragment, pmdoc.MaxTreeDepth+1, "deep")
				}
			}
			if err := test.write(service, artifactID); !errors.Is(err, ErrDocSchema) {
				t.Fatalf("%s once a peer deepened the tree past the bound: %v, want ErrDocSchema", test.name, err)
			}
			if !deepened {
				t.Fatalf("%s made no service transaction to deepen the tree in", test.name)
			}
		})
	}
}
