package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The raw peer has no page carry plugin. Its held KEPT keystroke must be deleted with the old
// moved type, not left live in a type relabeled as KLAST. The browser row checks the subsequent
// carry into the fresh KTARGET type; this test checks the real API writer's prerequisite for it.
func TestAPIMoveReplacesOnlyMovedYjsTypes(t *testing.T) {
	t.Parallel()
	const list = "- KFIRST\n- KTARGET\n- KLAST\n"
	const paragraphs = "Alpha.\n\nBravo.\n\nCharlie.\n"
	const seed = "Intro.\n\n" + list + "\n" + paragraphs + "\n- Only\n"
	type subtree struct{ text, kind string }
	for _, conditional := range []bool{false, true} {
		mode := "unconditional"
		if conditional {
			mode = "conditional"
		}
		t.Run(mode, func(t *testing.T) {
			for _, row := range []struct {
				name     string
				ops      func(*testing.T, *pmdoc.Node) []model.EditOp
				want     string
				replaced []subtree
				removed  []subtree
				// inPlace names the blocks a move that keeps no list item a list item
				// rewrites in place, as main's final-tree diff does: each keeps a live id on one
				// of the elements the seed held, so text a page typed into one stays in it.
				inPlace    []subtree
				emptyList  bool
				concurrent bool
				unchanged  bool
				// typedKept is the text of an untouched item's paragraph the page types HELD into
				// before the batch: that paragraph keeps its element, which still holds the
				// keystroke under the paragraph's own block id.
				typedKept string
			}{
				{
					name: "forward-item-id",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"}}
					},
					want:     "Intro.\n\n- KFIRST\n- KLAST\n- KTARGET\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}}, concurrent: true,
				},
				{
					name: "backward-item-id",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: listItemBlockID(t, tree, "KLAST"), Before: "KFIRST"}}
					},
					want:     "Intro.\n\n- KLAST\n- KFIRST\n- KTARGET\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KLAST", "list_item"}},
				},
				{
					name: "only-child-paragraph-address",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "KTARGET"), After: "KLAST"}}
					},
					want:     "Intro.\n\n- KFIRST\n- KLAST\n- KTARGET\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}},
				},
				{
					name: "document-paragraph",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "Alpha."), After: "Charlie."}}
					},
					want:    "Intro.\n\n" + list + "\nBravo.\n\nCharlie.\n\nAlpha.\n\n- Only\n",
					inPlace: []subtree{{"Alpha.", "paragraph"}, {"Bravo.", "paragraph"}, {"Charlie.", "paragraph"}},
				},
				{
					name: "delete-before-move",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "delete", Block: listItemBlockID(t, tree, "KFIRST")},
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
						}
					},
					want:     "Intro.\n\n- KLAST\n- KTARGET\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}}, removed: []subtree{{"KFIRST", "list_item"}},
				},
				{
					name: "delete-after-move",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
							{Op: "delete", Block: listItemBlockID(t, tree, "KLAST")},
						}
					},
					want:     "Intro.\n\n- KFIRST\n- KTARGET\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}}, removed: []subtree{{"KLAST", "list_item"}},
				},
				{
					name: "two-sequential-moves",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
							{Op: "move", Block: listItemBlockID(t, tree, "KFIRST"), After: "KTARGET"},
						}
					},
					want:     "Intro.\n\n- KLAST\n- KTARGET\n- KFIRST\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}, {"KFIRST", "list_item"}},
				},
				{
					name: "items-moved-past-each-other",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "move", Block: listItemBlockID(t, tree, "KFIRST"), After: "KLAST"},
							{Op: "move", Block: listItemBlockID(t, tree, "KLAST"), Before: "KTARGET"},
						}
					},
					want:     "Intro.\n\n- KLAST\n- KTARGET\n- KFIRST\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KFIRST", "list_item"}, {"KLAST", "list_item"}}, typedKept: "KTARGET",
				},
				{
					name: "one-item-moved-twice",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), Before: "KFIRST"},
						}
					},
					want:     "Intro.\n\n- KTARGET\n- KFIRST\n- KLAST\n\n" + paragraphs + "\n- Only\n",
					replaced: []subtree{{"KTARGET", "list_item"}}, concurrent: true, typedKept: "KFIRST",
				},
				{
					name: "move-empties-source-list",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "Only"), After: "KLAST"}}
					},
					want:     "Intro.\n\n- KFIRST\n- KTARGET\n- KLAST\n- Only\n\n" + paragraphs,
					replaced: []subtree{{"Only", "list_item"}}, emptyList: true,
				},
				{
					name: "move-earlier-insert",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "insert", After: "Charlie.", Markdown: ":::requirement{#fresh}\nFresh.\n:::\n"},
							{Op: "move", Block: "fresh", After: "Alpha."},
						}
					},
					want: "Intro.\n\n" + list + "\nAlpha.\n\n:::requirement{#fresh}\nFresh.\n:::\n\nBravo.\n\nCharlie.\n\n- Only\n",
				},
				{
					name: "move-already-in-place",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KFIRST"}}
					},
					want: seed, unchanged: true,
				},
				{
					name: "moves-cancel",
					ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
						return []model.EditOp{
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
							{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KFIRST"},
						}
					},
					want: seed, unchanged: true,
				},
			} {
				t.Run(row.name, func(t *testing.T) {
					service, artifactID := newTestService(t)
					service.settle = stagedAhead
					holdRoomsResident(t, service)
					seedServiceText(t, service, artifactID, seed)
					page := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
					waitForLandedAppends(t, service, artifactID)
					tree, err := treeOf(page.doc)
					if err != nil {
						t.Fatal(err)
					}
					before := carryMoveYjsTypes(page.fragment)
					oldTypes := map[crdt.XMLNode]bool{}
					for _, node := range before {
						oldTypes[node.element] = true
						if node.text != nil {
							oldTypes[node.text] = true
						}
					}
					idsOf := func(subtrees []subtree) map[string]bool {
						ids := map[string]bool{}
						for _, root := range subtrees {
							id := blockIDOfText(t, tree, root.text)
							if root.kind == "list_item" {
								id = listItemBlockID(t, tree, root.text)
							}
							node := blockWithID(tree, id, root.kind)
							if node == nil {
								t.Fatalf("no %s holds %q", root.kind, root.text)
							}
							pmdoc.Walk(node, func(child *pmdoc.Node) bool {
								if id := child.ID(); id != "" {
									ids[id] = true
								}
								return true
							})
						}
						return ids
					}
					replaced, removed, inPlace := idsOf(row.replaced), idsOf(row.removed), idsOf(row.inPlace)
					if row.emptyList {
						removed[tree.Children[len(tree.Children)-1].ID()] = true
					}
					var precondition *model.EditPrecondition
					if conditional {
						precondition = liveDocumentToken(t, service, artifactID)
					}
					if row.concurrent {
						text := page.text("KTARGET")
						page.edit(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "KEPT", nil) })
					}
					if row.typedKept != "" {
						text := page.text(row.typedKept)
						page.edit(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "HELD", nil) })
					}
					head := storedHead(t, service.store, artifactID)
					outcome, err := joinedApplyOps(service, artifactID, row.ops(t, tree), reuseAgent, precondition)
					if err != nil {
						t.Fatalf("move through the joined API writer: %v", err)
					}
					waitForLandedAppends(t, service, artifactID)
					wantHead := head + 1
					if row.unchanged {
						wantHead = head
					}
					if got := storedHead(t, service.store, artifactID); got != wantHead {
						t.Fatalf("the atomic batch advanced head from %d to %d, want %d", head, got, wantHead)
					}
					if outcome.Changed == row.unchanged {
						t.Fatalf("Changed = %t, want %t", outcome.Changed, !row.unchanged)
					}
					page.sync()
					carryCostRequireDocument(t, page, row.want)
					after := carryMoveYjsTypes(page.fragment)
					for id, original := range before {
						current, live := after[id]
						switch {
						case removed[id]:
							if live {
								t.Errorf("removed block %q is still live", id)
							}
						case !live:
							t.Errorf("block %q lost its logical id", id)
						case replaced[id]:
							if oldTypes[current.element] || current.text != nil && oldTypes[current.text] {
								t.Errorf("moved block %q reused or relabeled an old Yjs type", id)
							}
						case inPlace[id]:
							if !oldTypes[current.element] || current.text == nil || !oldTypes[current.text] {
								t.Errorf("block %q, rewritten in place, took a new Yjs type", id)
							}
						default:
							if current != original {
								t.Errorf("untouched block %q changed its element or text identity", id)
							}
						}
					}
					if row.concurrent && page.text("KLAST").ToString() != "KLAST" {
						t.Fatal("the concurrent keystroke was stranded in KLAST instead of cut with KTARGET")
					}
					if row.typedKept != "" {
						var got string
						if kept := after[blockIDOfText(t, tree, row.typedKept)]; kept.text != nil {
							got = kept.text.ToString()
						}
						if got != row.typedKept+"HELD" {
							t.Errorf("the untouched paragraph %q holds %q under its own block id, want the page's keystroke still in it", row.typedKept, got)
						}
					}
				})
			}
		})
	}
}

// An API move of an item's only paragraph to a place in no list takes the paragraph out of its
// item, so no element keeps the item's block id and a page has nothing to carry its typing into.
// The writer keeps the final-tree diff for that move, as main does, which rewrites the emptied
// list in place with the next list's item: the keystroke the raw peer held in the paragraph stays
// in that rewritten item, where a cut of the item would delete it with the item.
func TestAPIMoveOfAnItemsOnlyParagraphOutOfEveryListKeepsTheFinalTreeDiff(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "- PTWO\n\n* QONE\n\nEnd.\n")
	page := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, artifactID)
	tree, err := treeOf(page.doc)
	if err != nil {
		t.Fatal(err)
	}
	text := page.text("PTWO")
	page.edit(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "KEPT", nil) })
	ops := []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "PTWO"), After: "End."}}
	if _, err := joinedApplyOps(service, artifactID, ops, reuseAgent, nil); err != nil {
		t.Fatalf("move through the joined API writer: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	carryCostRequireDocument(t, page, "- QONE\n\nEnd.\n\nPTWO\n")
	page.sync()
	merged, err := treeOf(page.doc)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := pmdoc.Render(merged)
	if err != nil {
		t.Fatal(err)
	}
	var holders []string
	for line := range strings.SplitSeq(rendered, "\n") {
		if strings.Contains(line, "KEPT") {
			holders = append(holders, line)
		}
	}
	if len(holders) != 1 || strings.Count(rendered, "KEPT") != 1 ||
		!strings.HasSuffix(strings.Replace(holders[0], "KEPT", "", 1), "QONE") {
		t.Fatalf("the held keystroke should stand once, in the rewritten item QONE; the page reads %q", rendered)
	}
}

// An insert's parse gives every block it adds a block id (pmdoc.EnsureBlockIDs), so a batch that
// inserts a list holds its item by an id from then on; no caller knows that id in advance, and the
// test fixes the minted ids to name it. The move of that item is decided as any other move of a
// list item. Where the item stays a list item, the write cuts and pastes it: it writes the tree the
// insert left, cuts the item out of it and writes the batch's tree, so it deletes Yjs items it
// wrote itself. Where the item's only paragraph lands in no list, the final-tree diff writes the
// batch's tree alone and deletes nothing it wrote. Either way every element the document held
// keeps its block id and its text.
//
//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator).
func TestAPIMoveOfAListItemTheBatchInsertedIsDecidedByWhereItLands(t *testing.T) {
	minted := 0
	pmdoc.SetBlockIDGenerator(func() string { minted++; return fmt.Sprintf("minted-%d", minted) })
	testcleanup.Add(t, func() { pmdoc.SetBlockIDGenerator(nil) })
	const seed = "- KFIRST\n- KLAST\n\nEnd.\n"
	insert := model.EditOp{Op: "insert", After: "End.", Markdown: "- NEW\n"}
	parse := func() *pmdoc.Node {
		minted = 0
		tree, err := pmdoc.Parse(seed)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	inserted, err := applyOperations(parse(), []model.EditOp{insert})
	if err != nil {
		t.Fatalf("insert the list: %v", err)
	}
	item, paragraph := listItemBlockID(t, inserted.tree, "NEW"), blockIDOfText(t, inserted.tree, "NEW")
	for _, row := range []struct {
		name, block, after, want string
		cut                      bool
	}{
		{name: "the item, into a list", block: item, after: "KLAST", want: "- KFIRST\n- KLAST\n- NEW\n\nEnd.\n", cut: true},
		{name: "its only paragraph, into a list", block: paragraph, after: "KLAST", want: "- KFIRST\n- KLAST\n- NEW\n\nEnd.\n", cut: true},
		{name: "its only paragraph, to a place in no list", block: paragraph, after: "End.", want: "- KFIRST\n- KLAST\n\nEnd.\n\nNEW\n", cut: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			written := writeBatchAlone(t, parse(), []model.EditOp{insert, {Op: "move", Block: row.block, After: row.after}})
			written.requireDocument(t, row.want)
			after := carryMoveYjsTypes(written.fragment)
			for id, original := range written.before {
				if after[id] != original {
					t.Errorf("block %q, which the document held, changed its element or text identity", id)
				}
			}
			if cut := written.deletedWhatItWrote(); cut != row.cut {
				t.Errorf("the write deleted Yjs items it wrote itself = %t, want %t", cut, row.cut)
			}
		})
	}
}

// A list item carrying no block id is one a batch made around a block it spliced into a list,
// which no page holds, so a move of it keeps the final-tree diff (movesAListItem): the write
// rewrites the items it passes in place rather than cutting the item and pasting it. The document
// here holds such an item before the batch, so every block it held, the item's own paragraph among
// them, keeps a live id on an element and a text the document held.
func TestAPIMoveOfAnItemWithNoBlockIDKeepsTheFinalTreeDiff(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("- KFIRST\n- KTARGET\n- KLAST\n")
	if err != nil {
		t.Fatal(err)
	}
	blockWithID(tree, listItemBlockID(t, tree, "KTARGET"), "list_item").Attrs.BlockID = pmdoc.Attr[string]{}
	written := writeBatchAlone(t, tree, []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "KTARGET"), After: "KLAST"}})
	written.requireDocument(t, "- KFIRST\n- KLAST\n- KTARGET\n")
	after := carryMoveYjsTypes(written.fragment)
	for id := range written.before {
		current, live := after[id]
		switch {
		case !live:
			t.Errorf("block %q, which the document held, is gone", id)
		case !written.held[current.element] || current.text != nil && !written.held[current.text]:
			t.Errorf("block %q stands on an element or a text the document did not hold: the write cut and pasted the item", id)
		}
	}
}

// A batch's write runs it again over the tree it started from (editBatch.rerun) for the trees on
// either side of each move it cuts and pastes, and that run makes every tree the first run made,
// block ids included: a block an operation mints takes the id the first run's operation minted for
// it, whether an insert's parse minted it or a delete that keeps the blocks an earlier insert wrote
// into the list it deletes, in a list of their own (keptBlocks).
func TestARerunOfABatchMakesEveryTreeItsFirstRunMade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, seed string
		ops        func(*testing.T, *pmdoc.Node) []model.EditOp
	}{
		{
			name: "an insert, a move of a list item past it and an edit of the moved item",
			seed: "- KFIRST\n- KTARGET\n- KLAST\n\nEnd.\n",
			ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
				return []model.EditOp{
					{Op: "insert", After: "KLAST", Markdown: "- NEW\n"},
					{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "NEW"},
					{Op: "replace", Find: "KTARGET", With: "KTARGET edited"},
				}
			},
		},
		{
			name: "a delete that keeps a list before a move of a list item",
			seed: "- KFIRST\n- KTARGET\n\nMiddle.\n\n* LFIRST\n* LLAST\n",
			ops: func(t *testing.T, tree *pmdoc.Node) []model.EditOp {
				return []model.EditOp{
					{Op: "insert", After: "KTARGET", Markdown: "- NEW\n"},
					{Op: "delete", Block: tree.Children[0].ID()},
					{Op: "move", Block: listItemBlockID(t, tree, "LFIRST"), After: "LLAST"},
					{Op: "replace", Find: "LFIRST", With: "LFIRST edited"},
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.Parse(row.seed)
			if err != nil {
				t.Fatal(err)
			}
			var trees []*pmdoc.Node
			batch, err := applyBatch(newBatchTree(tree), row.ops(t, tree), func(current *batchTree, _ model.EditOp) error {
				trees = append(trees, current.node)
				return nil
			}, "")
			if err != nil {
				t.Fatalf("apply the batch: %v", err)
			}
			trees = append(trees, batch.tree)
			if len(batch.moves) == 0 {
				t.Fatal("the batch cuts and pastes no move, so its write runs it no second time")
			}
			var rerun []*pmdoc.Node
			if err := batch.rerun(func(index int, prior, next *batchTree) (bool, error) {
				if index == 0 {
					rerun = append(rerun, prior.node)
				}
				rerun = append(rerun, next.node)
				return true, nil
			}); err != nil {
				t.Fatalf("run the batch again: %v", err)
			}
			if len(rerun) != len(trees) {
				t.Fatalf("the rerun made %d trees, the first run %d", len(rerun), len(trees))
			}
			for index, want := range trees {
				if !rerun[index].EqualWithBlockIDs(want) {
					t.Errorf("the rerun's tree before operation %d is not the first run's, block ids included", index)
				}
			}
		})
	}
}

// A rerun whose operation mints another count of block ids than the first run's did, or holds an
// id the first run holds at another place, makes trees the first run did not make, so the write
// fails naming that operation before it writes anything, rather than writing those trees.
func TestAWriteWhoseRerunMintsOtherBlockIDsFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		minted func(first []string) []string
	}{
		{name: "one id fewer", minted: func(first []string) []string { return first[1:] }},
		{name: "the named id at another place", minted: func(first []string) []string { return []string{first[1], first[0]} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.Parse("- KFIRST\n- KTARGET\n- KLAST\n\nEnd.\n")
			if err != nil {
				t.Fatal(err)
			}
			document := aloneDocumentOf(t, tree)
			batch, err := applyOperations(tree, []model.EditOp{
				{Op: "insert", After: "End.", Markdown: ":::requirement{#fresh}\nFresh.\n:::\n"},
				{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
				{Op: "replace", Find: "KTARGET", With: "KTARGET edited"},
			})
			if err != nil {
				t.Fatalf("apply the batch: %v", err)
			}
			if len(batch.minted) == 0 || len(batch.minted[0]) != 2 || batch.minted[0][0] != "fresh" {
				t.Fatalf("the insert minted %q, want the requirement's named id and its paragraph's", batch.minted)
			}
			batch.minted[0] = row.minted(batch.minted[0])
			err = document.write(batch)
			if err == nil || isEditRefusal(err) || !strings.Contains(err.Error(), "operation 0") {
				t.Fatalf("the write answered %v, want an internal error naming operation 0", err)
			}
			if clock := document.doc.StateVector()[document.doc.ClientID()]; clock != document.clock {
				t.Fatalf("the failed write moved the document's clock from %d to %d", document.clock, clock)
			}
		})
	}
}

// aloneDocument is a Yjs document of its own that a batch is written into, as an edit route
// writes a judged batch into its fork (editBatch.write), with what it held before the write: its
// elements by block id, every element and text, an element carrying no block id among them, and
// its client's clock.
type aloneDocument struct {
	doc      *crdt.Doc
	fragment *crdt.YXmlFragment
	before   map[string]carryMoveYjsType
	held     map[crdt.XMLNode]bool
	clock    uint64
}

// aloneDocumentOf is a new Yjs document holding tree.
func aloneDocumentOf(t *testing.T, tree *pmdoc.Node) *aloneDocument {
	t.Helper()
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	held := map[crdt.XMLNode]bool{}
	var walk func(*crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		parent.EachChild(func(_ int, child crdt.XMLNode) bool {
			held[child] = true
			if element, ok := child.(*crdt.YXmlElement); ok {
				walk(&element.YXmlFragment)
			}
			return true
		})
	}
	walk(fragment)
	return &aloneDocument{
		doc: doc, fragment: fragment, before: carryMoveYjsTypes(fragment), held: held, clock: doc.StateVector()[doc.ClientID()],
	}
}

// write writes batch into the document as an edit route does once it has judged it: the batch's
// tree takes the block ids it still lacks (finishBatch) and is written judged against the tree the
// batch started from.
func (d *aloneDocument) write(batch editBatch) error {
	pmdoc.EnsureBlockIDs(batch.tree)
	written, err := pmdoc.ValidateDocument(batch.tree, "write")
	if err != nil {
		return err
	}
	return d.doc.TransactE(func(txn *crdt.Transaction) error { return batch.write(txn, d.fragment, written) })
}

// writeBatchAlone writes ops over tree into a Yjs document of its own (aloneDocument).
func writeBatchAlone(t *testing.T, tree *pmdoc.Node, ops []model.EditOp) *aloneDocument {
	t.Helper()
	document := aloneDocumentOf(t, tree)
	batch, err := applyOperations(tree, ops)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	if err := document.write(batch); err != nil {
		t.Fatalf("write the batch: %v", err)
	}
	return document
}

// requireDocument fails t unless the document renders as markdown does.
func (d *aloneDocument) requireDocument(t *testing.T, markdown string) {
	t.Helper()
	tree, err := treeOf(d.doc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	wantTree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pmdoc.Render(wantTree)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the write left %q, want %q", got, want)
	}
}

// deletedWhatItWrote says whether the write deleted a Yjs item it made itself: an element or a
// text it wrote and took away again, as a cut and paste does with the tree a move starts from.
func (d *aloneDocument) deletedWhatItWrote() bool {
	for _, deleted := range crdt.DeleteSetFromDoc(d.doc).Ranges(d.doc.ClientID()) {
		if deleted.Clock+deleted.Len > d.clock {
			return true
		}
	}
	return false
}

type carryMoveYjsType struct {
	element *crdt.YXmlElement
	text    *crdt.YXmlText
}

// carryMoveYjsTypes indexes the live elements by logical id and keeps each element's own text,
// not a descendant's. Pointer equality then detects both replacement and block-id relabeling.
func carryMoveYjsTypes(fragment *crdt.YXmlFragment) map[string]carryMoveYjsType {
	found := map[string]carryMoveYjsType{}
	var walk func(*crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		parent.EachChild(func(_ int, child crdt.XMLNode) bool {
			if element, ok := child.(*crdt.YXmlElement); ok {
				id, _ := element.GetAttributeValue(pmdoc.BlockIDAttr)
				node := carryMoveYjsType{element: element}
				element.EachChild(func(_ int, child crdt.XMLNode) bool {
					if text, ok := child.(*crdt.YXmlText); ok {
						node.text = text
						return false
					}
					return true
				})
				if id, ok := id.(string); ok {
					found[id] = node
				}
				walk(&element.YXmlFragment)
			}
			return true
		})
	}
	walk(fragment)
	return found
}

//nolint:paralleltest // the node and mark rows replace pmdoc's process-wide schema manifest (pmdoc.UseStagedBlockForTest, pmdoc.UseManifestForTest).
func TestAPIMoveKeepsTheOnlyStagedElement(t *testing.T) {
	for _, kind := range []string{"node", "mark"} {
		for _, conditional := range []bool{false, true} {
			mode := "unconditional"
			if conditional {
				mode = "conditional"
			}
			t.Run(kind+"/"+mode, func(t *testing.T) {
				seed := "- First\n- **Only staged.**\n- Last\n"
				want := "- First\n- Last\n- **Only staged.**\n"
				if kind == "node" {
					restore, err := pmdoc.UseStagedBlockForTest("future", true)
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, restore)
					seed = "Intro.\n\n:::future{#future-1}\nOnly staged.\n:::\n\nLast\n"
					want = "Intro.\n\nLast\n\n:::future{#future-1}\nOnly staged.\n:::\n"
				}
				database := storetest.Open(t)
				artifactID := createDocument(t, database, "# First")
				seeding := New(testServiceDeps(database))
				seedServiceText(t, seeding, artifactID, seed)
				if err := docstest.Shutdown(t, context.Background(), seeding); err != nil {
					t.Fatalf("shut down before replacing the manifest: %v", err)
				}
				var restore func()
				var err error
				if kind == "node" {
					restore, err = pmdoc.UseStagedBlockForTest("future", false)
				} else {
					var manifest pmdoc.BlockSchema
					if err := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); err != nil {
						t.Fatal(err)
					}
					found := false
					for index := range manifest.Marks {
						if manifest.Marks[index].Name == "strong" {
							manifest.Marks[index].CreatableSince = manifest.Version + 1
							found = true
						}
					}
					if !found {
						t.Fatal("the manifest declares no strong mark to stage")
					}
					var encoded []byte
					encoded, err = json.Marshal(manifest)
					if err != nil {
						t.Fatal(err)
					}
					restore, err = pmdoc.UseManifestForTest(encoded)
				}
				if err != nil {
					t.Fatalf("make the held element readable but not creatable: %v", err)
				}
				testcleanup.Add(t, restore)
				if _, err := pmdoc.ParseForWrite(seed, nil); !errors.Is(err, pmdoc.ErrSchema) {
					t.Fatalf("writing a new staged %s answered %v, want its existing creation refusal", kind, err)
				}
				service := newTestServiceOn(t, database)
				service.settle = stagedAhead
				holdRoomsResident(t, service)
				page := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
				waitForLandedAppends(t, service, artifactID)
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				id, typ := "future-1", "future"
				if kind == "mark" {
					id, typ = listItemBlockID(t, tree, "Only staged."), "list_item"
				}
				original := blockWithID(tree, id, typ)
				if original == nil {
					t.Fatalf("the seed holds no %s %q", typ, id)
				}
				before := carryMoveYjsTypes(page.fragment)
				var precondition *model.EditPrecondition
				if conditional {
					precondition = liveDocumentToken(t, service, artifactID)
				}
				head := storedHead(t, database, artifactID)
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
					Op: "move", Block: id, After: "Last",
				}}, reuseAgent, precondition); err != nil {
					t.Fatalf("move the only held staged %s: %v", kind, err)
				}
				waitForLandedAppends(t, service, artifactID)
				if got := storedHead(t, database, artifactID); got != head+1 {
					t.Fatalf("the staged move advanced head from %d to %d, want one update", head, got)
				}
				page.sync()
				carryCostRequireDocument(t, page, want)
				afterTree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				if current := blockWithID(afterTree, id, typ); current == nil || !current.EqualWithBlockIDs(original) {
					t.Fatal("the moved staged subtree changed its block ids, attributes, text or marks")
				}
				after := carryMoveYjsTypes(page.fragment)
				pmdoc.Walk(original, func(node *pmdoc.Node) bool {
					if id := node.ID(); id != "" && before[id].element == after[id].element {
						t.Errorf("staged move reused the old Yjs element for %q", id)
					}
					return true
				})
			})
		}
	}
}

func TestAPIMoveBatchRefusalLeavesYjsTypesUntouched(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		mode := "unconditional"
		if conditional {
			mode = "conditional"
		}
		t.Run(mode, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			holdRoomsResident(t, service)
			const seed = "- KFIRST\n- KTARGET\n- KLAST\n"
			seedServiceText(t, service, artifactID, seed)
			page := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
			waitForLandedAppends(t, service, artifactID)
			tree, err := treeOf(page.doc)
			if err != nil {
				t.Fatal(err)
			}
			var precondition *model.EditPrecondition
			if conditional {
				precondition = liveDocumentToken(t, service, artifactID)
			}
			before := carryMoveYjsTypes(page.fragment)
			head := storedHead(t, service.store, artifactID)
			_, err = joinedApplyOps(service, artifactID, []model.EditOp{
				{Op: "move", Block: listItemBlockID(t, tree, "KTARGET"), After: "KLAST"},
				{Op: "replace", Find: "absent words", With: "refused"},
			}, reuseAgent, precondition)
			var missing *ErrQuoteNotFound
			if !errors.As(err, &missing) {
				t.Fatalf("the later invalid operation answered %v, want ErrQuoteNotFound", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if got := storedHead(t, service.store, artifactID); got != head {
				t.Fatalf("the refused batch advanced head from %d to %d", head, got)
			}
			page.sync()
			carryCostRequireDocument(t, page, seed)
			after := carryMoveYjsTypes(page.fragment)
			for id, original := range before {
				if after[id] != original {
					t.Errorf("the refused batch replaced or relabeled block %q", id)
				}
			}
		})
	}
}
