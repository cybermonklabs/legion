package pmdoc_test

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func paragraphOf(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
}

func TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate(t *testing.T) {
	t.Parallel()
	const tables, editsOfEach = 300, 2
	for seed := range uint64(tables) {
		random := pmdoctest.NewTables(seed)
		table := random.Table()
		doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraphOf("A paragraph."), table, paragraphOf("Another.")}}
		pmdoc.EnsureBlockIDs(doc)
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

		twins := pmdoc.NewTwinDocuments(t, stored)
		for turn := range editsOfEach {
			name, edit := fmt.Sprintf("seed %d, edit %d", seed, turn), ""
			want, _ := twins.Write(name, func(held *pmdoc.Node) *pmdoc.Node {
				var edited *pmdoc.Node
				edited, edit = random.Edit(held.Children[1])
				return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{held.Children[0], edited, held.Children[2]}}
			})
			if want == nil || t.Failed() {
				t.Fatalf("%s, %s: the edited document is refused: %t", name, edit, want == nil)
			}
		}
	}
}
