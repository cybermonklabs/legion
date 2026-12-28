package docs

import (
	"maps"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func touchParagraph(id, text string) *pmdoc.Node {
	paragraph := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	if id != "" {
		paragraph.Attrs = pmdoc.Attrs{BlockID: pmdoc.Some(id)}
	}
	return paragraph
}

func touchDocument(blocks ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: blocks}
}

// TestAWholeReadOperationRenamesOnlyABlockItReminted holds touchedTopLevel to its rule for a
// top-level block whose id changed: a block the operation left as it was but for an id it minted
// in place - of no id, of a repeated id or of one the operation dropped - is renamed and not
// touched, and every block the operation deleted, inserted or edited is touched, among them one
// whose place a block equal to it takes with its own id.
func TestAWholeReadOperationRenamesOnlyABlockItReminted(t *testing.T) {
	t.Parallel()
	item := crdt.ID{Client: 7, Clock: 3}
	for _, row := range []struct {
		name          string
		before, after *pmdoc.Node
		idless        idlessBlocks
		ids           []string
		items         []crdt.ID
		renamed       map[string]roomName
	}{
		{
			name:    "a block with no id the stamp gave one",
			before:  touchDocument(touchParagraph("", "Typed.")),
			after:   touchDocument(touchParagraph("minted", "Typed.")),
			idless:  idlessBlocks{indexes: []int{0}, items: []crdt.ID{item}, placed: true},
			renamed: map[string]roomName{"minted": {item: item, placed: true}},
		},
		{
			name:    "a block an in-place edit re-minted",
			before:  touchDocument(touchParagraph("second", "Second.")),
			after:   touchDocument(touchParagraph("minted", "Second.")),
			renamed: map[string]roomName{"minted": {id: "second"}},
		},
		{
			name:    "the later holder of a repeated id re-minted",
			before:  touchDocument(touchParagraph("shared", "Kept."), touchParagraph("shared", "Typed.")),
			after:   touchDocument(touchParagraph("shared", "Kept."), touchParagraph("minted", "Typed.")),
			renamed: map[string]roomName{"minted": {id: "shared"}},
		},
		{
			name:   "a re-minted block whose text changed",
			before: touchDocument(touchParagraph("second", "Second.")),
			after:  touchDocument(touchParagraph("minted", "Second, agent.")),
			ids:    []string{"minted", "second"},
		},
		{
			name:   "the first of two equal paragraphs deleted",
			before: touchDocument(touchParagraph("first", "Twin."), touchParagraph("second", "Twin.")),
			after:  touchDocument(touchParagraph("second", "Twin.")),
			ids:    []string{"first"},
		},
		{
			name:   "the first of two equal paragraphs deleted, it carrying no id",
			before: touchDocument(touchParagraph("", "Twin."), touchParagraph("second", "Twin.")),
			after:  touchDocument(touchParagraph("second", "Twin.")),
			idless: idlessBlocks{indexes: []int{0}, items: []crdt.ID{item}, placed: true},
			items:  []crdt.ID{item},
		},
		{
			name:   "a paragraph inserted before one equal to it",
			before: touchDocument(touchParagraph("first", "Twin.")),
			after:  touchDocument(touchParagraph("minted", "Twin."), touchParagraph("first", "Twin.")),
			ids:    []string{"minted"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			touched := touchedTopLevel(row.before, row.after, row.idless, false)
			if ids := slices.Sorted(maps.Keys(touched.ids)); !slices.Equal(ids, row.ids) {
				t.Errorf("the operation touches the ids %q, want %q", ids, row.ids)
			}
			items := slices.Collect(maps.Keys(touched.items))
			if !slices.Equal(items, row.items) {
				t.Errorf("the operation touches the items %v, want %v", items, row.items)
			}
			if touched.unplaced {
				t.Error("the operation touches every block with no id, want only those it names")
			}
			if !maps.Equal(touched.renamed, row.renamed) {
				t.Errorf("the operation renames %v, want %v", touched.renamed, row.renamed)
			}
		})
	}
}
