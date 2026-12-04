package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// blockIDWant is one block of the document a suggestion's write left: where it stands, what it
// holds, and the id it carries - one the seed wrote, or "new" for an id of its own, which must be
// non-empty and held by no other block.
type blockIDWant struct {
	path []int
	typ  string
	text string
	id   string
}

// newBlockID is the id of a block the write made, which is no id the seed wrote and no other
// block's.
const newBlockID = "new"

// A write of an accepted or rejected suggestion gives every block it made an id at once, not at
// the settlement: the splice can make a block of its own to fit a replacement (the leading
// paragraph of a list item an accept of a rule writes into), a reject's padding makes a cell and
// a paragraph, and a list fit wraps each block of the replacement in an item of its own. Each is
// a block the edit made, which R1 gives a new id. The ids are read from the room's tree right
// after the write, with the settlement an hour away, so what the write itself wrote is what they
// show. Every other block keeps the id it held, and a repeat the live document carried elsewhere
// - the seed's last two paragraphs, written under one id as a peer's edit leaves one - still
// stands: a repeat is the settlement's to repair and a write's to leave as it found it.
//
// At the base the made paragraph holds no id, the padded cell and its paragraph hold none, the
// two wrappers of a list fit hold one id, and where part of the opening item survives, that item
// and the first wrapper hold one id.
func TestASuggestionsWriteGivesTheBlocksItMakesAnIDAtOnce(t *testing.T) {
	t.Parallel()
	// Two paragraphs under one id, which no suggestion below touches.
	const tail = "Tail A.\n\nTail B.\n"
	for _, test := range []struct {
		name, markdown string
		// ids are the ids written over the seeded document, one for each of its blocks in
		// document order.
		ids []string
		// quote and with drive an accepted suggestion; inserts drive a browser's insert, which
		// the case rejects.
		quote, with string
		inserts     []string
		want        []blockIDWant
	}{
		{
			name:     "a rule in a list item",
			markdown: "Intro.\n\n- one\n- two\n\n" + tail,
			ids:      []string{"intro", "l", "i1", "i1p", "i2", "i2p", "dup", "dup"},
			quote:    "one",
			with:     "***",
			want: []blockIDWant{
				{path: []int{0}, typ: "paragraph", text: "Intro.", id: "intro"},
				{path: []int{1}, typ: "bullet_list", id: "l"},
				{path: []int{1, 0}, typ: "list_item", id: "i1"},
				{path: []int{1, 0, 0}, typ: "paragraph", id: newBlockID},
				{path: []int{1, 0, 1}, typ: "hr", id: newBlockID},
				{path: []int{1, 1}, typ: "list_item", id: "i2"},
				{path: []int{1, 1, 0}, typ: "paragraph", text: "two", id: "i2p"},
				{path: []int{2}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{3}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
		{
			name:     "two paragraphs over two list items",
			markdown: "- one\n- two\n\n" + tail,
			ids:      []string{"l", "i1", "i1p", "i2", "i2p", "dup", "dup"},
			quote:    "one two",
			with:     "a\n\nb",
			want: []blockIDWant{
				{path: []int{0}, typ: "bullet_list", id: "l"},
				{path: []int{0, 0}, typ: "list_item", id: "i1"},
				// The accept replaced the whole text of the item's paragraph, so that
				// paragraph's id goes to the paragraph written first, as it does over any
				// paragraph's whole text (carryReplacedBlockIDs).
				{path: []int{0, 0, 0}, typ: "paragraph", text: "a", id: "i1p"},
				{path: []int{0, 1}, typ: "list_item", id: newBlockID},
				{path: []int{0, 1, 0}, typ: "paragraph", text: "b", id: newBlockID},
				{path: []int{1}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{2}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
		{
			// The opening item's id stands on the paragraph inside the second item too, a repeat
			// as a peer's edit leaves one. The accept replaces that paragraph, and the first
			// wrapper keeps the opening item's id all the same: the write repairs no repeat.
			name:     "two paragraphs over two list items, the opening item's id repeated inside the second",
			markdown: "- one\n- two\n\n" + tail,
			ids:      []string{"l", "x", "i1p", "i2", "x", "dup", "dup"},
			quote:    "one two",
			with:     "a\n\nb",
			want: []blockIDWant{
				{path: []int{0}, typ: "bullet_list", id: "l"},
				{path: []int{0, 0}, typ: "list_item", id: "x"},
				{path: []int{0, 0, 0}, typ: "paragraph", text: "a", id: "i1p"},
				{path: []int{0, 1}, typ: "list_item", id: newBlockID},
				{path: []int{0, 1, 0}, typ: "paragraph", text: "b", id: newBlockID},
				{path: []int{1}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{2}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
		{
			// The insert runs from the paragraph into the first header cell, so rejecting it
			// joins the two and leaves the row a cell short, which the reject pads as the
			// browser's table plugin does.
			name:     "a reject that pads a table row",
			markdown: "Intro QQ\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n\n" + tail,
			ids: []string{
				"intro", "table", "head", "h1", "h1p", "h2", "h2p",
				"body", "c1", "c1p", "c2", "c2p", "dup", "dup",
			},
			inserts: []string{"QQ", "ZZ"},
			want: []blockIDWant{
				{path: []int{0}, typ: "paragraph", text: "Intro Next", id: "intro"},
				{path: []int{1}, typ: "table", id: "table"},
				{path: []int{1, 0}, typ: "table_header_row", id: "head"},
				{path: []int{1, 0, 0}, typ: "table_header", id: newBlockID},
				{path: []int{1, 0, 0, 0}, typ: "paragraph", id: newBlockID},
				{path: []int{1, 0, 1}, typ: "table_header", id: "h2"},
				{path: []int{1, 0, 1, 0}, typ: "paragraph", text: "b", id: "h2p"},
				{path: []int{1, 1}, typ: "table_row", id: "body"},
				{path: []int{1, 1, 0}, typ: "table_cell", id: "c1"},
				{path: []int{1, 1, 0, 0}, typ: "paragraph", text: "c", id: "c1p"},
				{path: []int{1, 1, 1}, typ: "table_cell", id: "c2"},
				{path: []int{1, 1, 1, 0}, typ: "paragraph", text: "d", id: "c2p"},
				{path: []int{2}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{3}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
		{
			// Part of the opening item survives the splice, so that item keeps its id and every
			// wrapper the fit made takes one of its own.
			name:     "a part of the opening item and the next item",
			markdown: "- redONE\n- TWO\n\n" + tail,
			ids:      []string{"l", "i1", "i1p", "i2", "i2p", "dup", "dup"},
			quote:    "ONE TWO",
			with:     "a\n\nb",
			want: []blockIDWant{
				{path: []int{0}, typ: "bullet_list", id: "l"},
				{path: []int{0, 0}, typ: "list_item", id: "i1"},
				{path: []int{0, 0, 0}, typ: "paragraph", text: "red", id: "i1p"},
				{path: []int{0, 1}, typ: "list_item", id: newBlockID},
				{path: []int{0, 1, 0}, typ: "paragraph", text: "a", id: newBlockID},
				{path: []int{0, 2}, typ: "list_item", id: newBlockID},
				{path: []int{0, 2, 0}, typ: "paragraph", text: "b", id: newBlockID},
				{path: []int{1}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{2}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.markdown)
			writeBlockIDs(t, service, artifactID, test.ids)
			actor := model.Actor{Kind: "user", ID: "alice"}
			if len(test.inserts) > 0 {
				for _, run := range test.inserts {
					browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, pmdoc.Attrs{
						"id": "ins", "by": "user:bob", "kind": "insert",
					})
				}
				if err := joinedRejectSuggestion(service, artifactID, "ins", actor); err != nil {
					t.Fatalf("reject the insert: %v", err)
				}
			} else {
				spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
				if _, err := joinedMarkQuote(service, artifactID, spec, test.quote, nil); err != nil {
					t.Fatalf("mark the suggestion on %q: %v", test.quote, err)
				}
				if err := joinedAcceptSuggestion(service, artifactID, "s1", test.with, actor); err != nil {
					t.Fatalf("accept %q: %v", test.with, err)
				}
			}

			checkWrittenBlockIDs(t, test.ids, test.want, liveTree(t, service, artifactID))
		})
	}
}

// writeBlockIDs gives each block of the seeded document, in document order, the id ids names for
// it, through the live room as a browser's own edit writes ids. Two blocks take one id where ids
// names it twice, which is the live repeat the write must leave alone.
func writeBlockIDs(t *testing.T, service *Service, artifactID string, ids []string) {
	t.Helper()
	var broke string
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		blocks := blocksInDocumentOrder(tree)
		if len(blocks) != len(ids) {
			broke = fmt.Sprintf("the seeded document holds %s, and the case names %d ids", blockShapes(blocks), len(ids))
			return tree
		}
		for index, block := range blocks {
			if block.node.Attrs == nil {
				block.node.Attrs = pmdoc.Attrs{}
			}
			block.node.Attrs[pmdoc.BlockIDAttr] = ids[index]
		}
		return tree
	})
	if broke != "" {
		t.Fatal(broke)
	}
}

// checkWrittenBlockIDs holds the document the write left against want: the same blocks in the
// same places, each under the id the case names. A block the case gives a new id must hold a
// non-empty one that the seed wrote on none and that no other block holds; a block the case
// names by a written id must hold exactly that one, whether or not another block holds it too.
func checkWrittenBlockIDs(t *testing.T, ids []string, want []blockIDWant, tree *pmdoc.Node) {
	t.Helper()
	blocks := blocksInDocumentOrder(tree)
	t.Logf("the write left %s", blockIDShapes(blocks))
	if len(blocks) != len(want) {
		t.Fatalf("the document holds %d blocks, want the %d the case names", len(blocks), len(want))
	}
	held := map[string]int{}
	for _, block := range blocks {
		held[blockID(block.node)]++
	}
	for index, block := range blocks {
		if !slices.Equal(block.path, want[index].path) || block.node.Type != want[index].typ ||
			trimmedBlockText(block.node) != want[index].text {
			t.Fatalf("block %d is %v %s %q, and the case names %v %s %q", index,
				block.path, block.node.Type, trimmedBlockText(block.node), want[index].path, want[index].typ, want[index].text)
		}
		id := blockID(block.node)
		if id == "" {
			t.Fatalf("block %d, %v %s %q, holds no id, want every block the write left under one",
				index, block.path, block.node.Type, trimmedBlockText(block.node))
		}
		if want[index].id != newBlockID {
			if id != want[index].id {
				t.Fatalf("block %d, %v %s %q, holds %q, want the %q it held before the write",
					index, block.path, block.node.Type, trimmedBlockText(block.node), id, want[index].id)
			}
			continue
		}
		if slices.Contains(ids, id) {
			t.Fatalf("block %d, %v %s %q, holds %q, which the seed wrote: the write made this block, so it takes an id of its own",
				index, block.path, block.node.Type, trimmedBlockText(block.node), id)
		}
		if held[id] > 1 {
			t.Fatalf("block %d, %v %s %q, holds %q, which %d blocks hold",
				index, block.path, block.node.Type, trimmedBlockText(block.node), id, held[id])
		}
	}
}

// blockIDShapes says what each block of a document holds and which id it carries, so a failure
// prints the write's whole answer.
func blockIDShapes(blocks []blockAt) string {
	shapes := make([]string, 0, len(blocks))
	for _, block := range blocks {
		shapes = append(shapes, fmt.Sprintf("%v %s %q: %s", block.path, block.node.Type, trimmedBlockText(block.node), blockID(block.node)))
	}
	return fmt.Sprintf("%d blocks [%s]", len(blocks), strings.Join(shapes, ", "))
}
