package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type blockIDWant struct {
	path []int
	typ  string
	text string
	id   string
}

const newBlockID = "new"

func TestASuggestionsWriteGivesTheBlocksItMakesAnIDAtOnce(t *testing.T) {
	t.Parallel()
	const tail = "Tail A.\n\nTail B.\n"
	for _, test := range []struct {
		name, markdown string
		ids            []string
		quote, with    string
		inserts        []string
		want           []blockIDWant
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
				{path: []int{0, 0, 0}, typ: "paragraph", text: "a", id: "i1p"},
				{path: []int{0, 1}, typ: "list_item", id: newBlockID},
				{path: []int{0, 1, 0}, typ: "paragraph", text: "b", id: newBlockID},
				{path: []int{1}, typ: "paragraph", text: "Tail A.", id: "dup"},
				{path: []int{2}, typ: "paragraph", text: "Tail B.", id: "dup"},
			},
		},
		{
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
					browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("ins", "user:bob"))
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
			block.node.SetID(ids[index])
		}
		return tree
	})
	if broke != "" {
		t.Fatal(broke)
	}
}

func checkWrittenBlockIDs(t *testing.T, ids []string, want []blockIDWant, tree *pmdoc.Node) {
	t.Helper()
	blocks := blocksInDocumentOrder(tree)
	t.Logf("the write left %s", blockIDShapes(blocks))
	if len(blocks) != len(want) {
		t.Fatalf("the document holds %d blocks, want the %d the case names", len(blocks), len(want))
	}
	held := map[string]int{}
	for _, block := range blocks {
		held[block.node.ID()]++
	}
	for index, block := range blocks {
		if !slices.Equal(block.path, want[index].path) || block.node.Type != want[index].typ ||
			trimmedBlockText(block.node) != want[index].text {
			t.Fatalf("block %d is %v %s %q, and the case names %v %s %q", index,
				block.path, block.node.Type, trimmedBlockText(block.node), want[index].path, want[index].typ, want[index].text)
		}
		id := block.node.ID()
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

func blockIDShapes(blocks []blockAt) string {
	shapes := make([]string, 0, len(blocks))
	for _, block := range blocks {
		shapes = append(shapes, fmt.Sprintf("%v %s %q: %s", block.path, block.node.Type, trimmedBlockText(block.node), block.node.ID()))
	}
	return fmt.Sprintf("%d blocks [%s]", len(blocks), strings.Join(shapes, ", "))
}
