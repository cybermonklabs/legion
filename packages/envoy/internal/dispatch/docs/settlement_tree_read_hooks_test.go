//go:build testhooks

package docs

import (
	"errors"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestTheSettlementTreeReadOfARoomOutsideTheSchemaRefusesItAsTheReadPointDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		element string
		check   func(t *testing.T, what string, err error)
	}{
		{
			name:    "outside the schema",
			element: "callout",
			check: func(t *testing.T, what string, err error) {
				var outside *OutsideSchemaError
				if !errors.As(err, &outside) {
					t.Fatalf("%s answered %s, want OutsideSchemaError", what, describeError(err))
				}
			},
		},
		{
			name:    "newer content",
			element: UnknownElementForTest,
			check: func(t *testing.T, what string, err error) {
				var newer *NewerContentError
				if !errors.As(err, &newer) {
					t.Fatalf("%s answered %s, want NewerContentError", what, describeError(err))
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := &Service{}
			live := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(live, newProofHistory(t, 1).write("## Heading\n\nA paragraph.\n"), nil); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			rendering := benchmarkRendering(t, service, "room", live)
			fragment := live.GetXmlFragment(fragmentName)
			live.Transact(func(txn *crdt.Transaction) {
				fragment.InsertElement(txn, 0, crdt.NewYXmlElement(row.element))
			})
			rendering.observe()

			err := settlementTreeReads(t, corpusRoom{service, rendering, "room", live, "a room " + row.name})
			row.check(t, "treePointSource and readPoint", err)

			tree, liveErr := service.liveTree(live)
			if tree != nil {
				t.Fatalf("liveTree returned a tree for a room %s, want a refusal", row.name)
			}
			row.check(t, "liveTree", liveErr)
			if describeError(liveErr) != describeError(err) {
				t.Fatalf("liveTree answered %s, want treePointSource's %s", describeError(liveErr), describeError(err))
			}
		})
	}
}
