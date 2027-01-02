//go:build testhooks

package docs

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBlockPathAnswersAResidentRoomFromItsReadWithoutWalkingItsTree(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	service, id := newResidentReadService(t, proseFixture100KiB(t))
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	settleCurrentGeneration(t, service, id)
	peer.sync()
	for _, moved := range []bool{false, true} {
		if moved {
			peer.send(func(tx *crdt.Transaction) {
				block := crdt.NewYXmlElement("paragraph")
				block.SetAttribute(tx, pmdoc.BlockIDAttr, "block-path-inserted")
				peer.fragment.InsertElement(tx, 0, block)
			})
			settleCurrentGeneration(t, service, id)
			peer.sync()
		}
		tree, err := treeOf(peer.doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Blocks(ctx, id); err != nil {
			t.Fatalf("moved=%t: prime the room's read through Blocks: %v", moved, err)
		}
		for _, shape := range []string{"top-level block", "table cell"} {
			target := blockPathTarget(t, tree, shape)
			want, err := pmdoc.BlockPathOf(tree, target.ID())
			if err != nil {
				t.Fatal(err)
			}
			if want.Path[0].Index < len(tree.Children)-5 || (shape == "table cell") != (want.Table != nil) {
				t.Fatalf("moved=%t: want a late %s, got path %+v", moved, shape, want)
			}
			builds, walks := service.ResidentReadBuildsForTest(), service.BlockPathWalksForTest()
			got, err := service.BlockPath(ctx, id, target.ID())
			if err != nil || !reflect.DeepEqual(got, modelBlockPath(want)) {
				t.Fatalf("moved=%t %s: BlockPath = %+v (%v), want %+v", moved, shape, got, err, want)
			}
			if built, walked := service.ResidentReadBuildsForTest()-builds, service.BlockPathWalksForTest()-walks; built != 0 || walked != 0 {
				t.Errorf("moved=%t %s: BlockPath built %d reads and walked the tree %d times, want 0 and 0: the room's read holds the path", moved, shape, built, walked)
			}
		}
	}
}

func blockPathTarget(t *testing.T, tree *pmdoc.Node, shape string) *pmdoc.Node {
	t.Helper()
	switch shape {
	case "top-level block":
		return tree.Children[len(tree.Children)-1]
	case "table cell":
		for i := len(tree.Children) - 1; i >= 0; i-- {
			if table := tree.Children[i]; table.Type == "table" {
				row := table.Children[len(table.Children)-1]
				return row.Children[len(row.Children)-1]
			}
		}
	}
	t.Fatalf("the fixture has no %s", shape)
	return nil
}

func shortParagraphs(blocks, size int) string {
	var text strings.Builder
	for block := range blocks {
		line := fmt.Sprintf("Entry %05d says what is done here", block)
		text.WriteString(line + strings.Repeat(" and on", size)[:size-2-len(line)] + "\n\n")
	}
	return text.String()
}

func alongThePath(doc *pmdoc.Node, path []pmdoc.BlockPathEntry) *pmdoc.Node {
	pruned := &pmdoc.Node{Type: doc.Type, Children: make([]*pmdoc.Node, len(doc.Children))}
	from, to := doc, pruned
	for _, entry := range path {
		from = from.Children[entry.Index]
		node := &pmdoc.Node{Type: from.Type, Attrs: from.Attrs, Children: make([]*pmdoc.Node, len(from.Children))}
		to.Children[entry.Index] = node
		to = node
	}
	return pruned
}

// TestThePathOfABlockReadsOnlyTheNodesOnIt asks for the path of the first, a middle and the last block
// of two long documents, after a read of the blocks, after an agent's edit and after a typed letter. Only
// the first question after a change reads the document. For each later one the test puts a tree of the
// nodes on the path alone in place of the room's, so a question that read any other node would fail.
func TestThePathOfABlockReadsOnlyTheNodesOnIt(t *testing.T) {
	t.Parallel()
	for _, document := range []struct{ name, markdown, edited, typed string }{
		{"1 MiB of prose", proseMarkdown(t, 1<<20), "Paragraph 1 holds", "Paragraph 2 holds"},
		{"11,000 short paragraphs", shortParagraphs(11_000, 52), "Entry 00001 says", "Entry 00002 says"},
	} {
		t.Run(document.name, func(t *testing.T) {
			t.Parallel()
			service, id := newResidentReadService(t, document.markdown)
			bob := newRoomPeer(t, service, id, 1, reuseBob, nil)
			rendering := service.renderingOf(service.srv.GetDoc(id))
			hold := func(entry *documentRead) {
				rendering.resident.mu.Lock()
				defer rendering.resident.mu.Unlock()
				rendering.resident.entry = entry
			}
			listed, err := service.Blocks(t.Context(), id)
			if err != nil {
				t.Fatalf("read the blocks: %v", err)
			}
			for _, change := range []struct {
				when   string
				write  func()
				builds int64
			}{
				{"after a read of the blocks", func() {}, 0},
				{"after an agent's edit", func() {
					editAndVersion(t, service, id, model.EditOp{Op: "replace", Find: document.edited, With: document.edited + " now"})
				}, 1},
				{"after a typed letter", func() {
					text := bob.text(document.typed)
					bob.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "N", nil) })
				}, 1},
			} {
				change.write()
				builds, walks := service.ResidentReadBuildsForTest(), service.BlockPathWalksForTest()
				if _, err := service.BlockPath(t.Context(), id, listed[len(listed)-1].ID); err != nil {
					t.Fatalf("%s: %v", change.when, err)
				}
				if built := service.ResidentReadBuildsForTest() - builds; built != change.builds {
					t.Errorf("%s: the first question for a path read the document %d times, want %d", change.when, built, change.builds)
				}
				rendering.resident.mu.Lock()
				entry := rendering.resident.entry
				rendering.resident.mu.Unlock()
				blocks := entry.tree.Children
				for place, block := range map[string]*pmdoc.Node{"first": blocks[0], "middle": blocks[len(blocks)/2], "last": blocks[len(blocks)-1]} {
					target := block.ID()
					for len(block.Children) > 0 && block.Type != "table" {
						block = block.Children[0]
						if block.ID() != "" {
							target = block.ID()
						}
					}
					want, err := pmdoc.BlockPathOf(entry.tree, target)
					if err != nil {
						t.Fatal(err)
					}
					pruned := *entry
					pruned.tree = alongThePath(entry.tree, want.Path)
					hold(&pruned)
					got, err := service.BlockPath(t.Context(), id, target)
					hold(entry)
					if err != nil || !reflect.DeepEqual(got, modelBlockPath(want)) {
						t.Errorf("%s: the path of the %s block in a tree of its %d nodes is %+v (%v), want %+v", change.when, place, len(want.Path)+1, got, err, want)
					}
					t.Logf("PATH|%s|%s|%s block|at most %d nodes read of a document of %d blocks", document.name, change.when, place, len(want.Path)+1, len(blocks))
				}
				if built, walked := service.ResidentReadBuildsForTest()-builds, service.BlockPathWalksForTest()-walks; built != change.builds || walked != 0 {
					t.Errorf("%s: four questions for a path read the document %d times and walked its tree %d times, want %d and 0", change.when, built, walked, change.builds)
				}
			}
		})
	}
}
