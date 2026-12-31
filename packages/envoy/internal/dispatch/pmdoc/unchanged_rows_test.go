package pmdoc_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate(t *testing.T) {
	t.Parallel()
	const tables, editsOfEach = 300, 2
	for seed := range uint64(tables) {
		random := pmdoctest.NewTables(seed)
		doc, err := pmdoc.Parse("A paragraph.\n\nAnother.\n")
		if err != nil {
			t.Fatal(err)
		}
		table := random.Table()
		doc.Children = []*pmdoc.Node{doc.Children[0], table, doc.Children[1]}
		stored := crdt.New(crdt.WithClientID(1))
		storedFragment := stored.GetXmlFragment("prosemirror")
		store := func() {
			if err := stored.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, storedFragment, doc) }); err != nil {
				t.Fatalf("seed %d: store the table: %v", seed, err)
			}
		}
		store()
		if seed%2 == 1 {
			for index, row := range table.Children[1:] {
				if index%5 == 0 && len(row.Children) > 0 {
					row.Children[0].Children[0].Children = nil
				}
			}
			store()
		}

		update := crdt.EncodeStateAsUpdateV1(stored, nil)
		whole, skipping := crdt.New(crdt.WithClientID(2)), crdt.New(crdt.WithClientID(2))
		for _, twin := range []*crdt.Doc{whole, skipping} {
			if err := crdt.ApplyUpdateV1(twin, update, nil); err != nil {
				t.Fatalf("seed %d: copy the stored table: %v", seed, err)
			}
		}
		wholeFragment, skippingFragment := whole.GetXmlFragment("prosemirror"), skipping.GetXmlFragment("prosemirror")
		for turn := range editsOfEach {
			before, err := pmdoc.ReadUnshared(skippingFragment)
			if err != nil {
				t.Fatalf("seed %d: read the stored table: %v", seed, err)
			}
			held := before.Node()
			edited, edit := random.Edit(held.Children[1])
			name := fmt.Sprintf("seed %d, edit %d, %s", seed, turn, edit)
			after := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{held.Children[0], edited, held.Children[2]}}
			want, err := pmdoc.ValidateDocument(after, "a test's edit")
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			runs := (&pmdoc.RenderedDocument{Tree: held}).RunsTo(after)
			if err := whole.TransactE(func(txn *crdt.Transaction) error {
				return pmdoc.UpdateDocument(txn, wholeFragment, want, held)
			}); err != nil {
				t.Fatalf("%s: write with the whole compare: %v", name, err)
			}
			if err := skipping.TransactE(func(txn *crdt.Transaction) error {
				return pmdoc.UpdateEditedDocument(txn, skippingFragment, before, runs, want, held)
			}); err != nil {
				t.Fatalf("%s: write without the unchanged rows: %v", name, err)
			}
			if !bytes.Equal(crdt.EncodeStateAsUpdateV1(whole, nil), crdt.EncodeStateAsUpdateV1(skipping, nil)) {
				t.Fatalf("%s: the write without the unchanged rows stores another update than the whole compare", name)
			}
		}
	}
}
