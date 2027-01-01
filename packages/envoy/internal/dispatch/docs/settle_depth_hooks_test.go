//go:build testhooks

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
