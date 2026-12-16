package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// carryCostAtMainEnv names a file holding the `go test -v` output of
// TestTypedUpdatesBesideAStructuralEditCostWhatTheyCostAtMain run at the merge base of the change
// with main, with this file laid over that checkout: main's counts for each row, measured where
// the change starts. A run without it holds each typed update to the rows' own checks alone.
const carryCostAtMainEnv = "DISPATCH_CARRY_COST_AT_MAIN"

var (
	carryCostLine       = regexp.MustCompile(`COST case=(\S+) phase=(\S+) renders=(\d+) statements=(\d+)`)
	carryCostListMarker = regexp.MustCompile(`(?m)^(?:[-*+]|\d+[.)]) `)
)

const carryCostTypedParagraph = "The page types here."

// carryCostStatements counts the pipeline statements too: StatementCounter alone sees only
// standalone queries, not SendBatch's statements. The room-appends pool inherits this tracer
// from the traced store's configuration, just as the shared pool does.
type carryCostStatements struct {
	storetest.StatementCounter
}

func (c *carryCostStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = c.StatementCounter.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (*carryCostStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*carryCostStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestTypedUpdatesBesideAStructuralEditCostWhatTheyCostAtMain(t *testing.T) {
	// Not parallel: countRenders installs documentRenders
	const table = "| Header A | Header B |\n| --- | --- |\n| Promoted A | Promoted B |\n| Body A | Body B |\n"
	const promotedTable = "| Promoted A | Promoted B |\n| --- | --- |\n| Body A | Body B |\n"
	const withoutBodyRow = "| Header A | Header B |\n| --- | --- |\n| Promoted A | Promoted B |\n"
	const flatList = "- Alpha\n- Bravo\n- Charlie\n- Delta\n"
	const withoutDelta = "- Alpha\n- Bravo\n- Charlie\n"
	const nestedList = "- Alpha\n  - Bravo\n- Charlie\n- Delta\n"
	const orderedList = "1. Alpha\n2. Bravo\n3. Charlie\n4. Delta\n"
	const paragraphs = "PFIRST\n\nPTARGET\n\nPLAST\n"
	// closing stands after the table or the list a whole delete takes, so the document keeps a
	// second block: the room renders a document of one block whole on each typed update, whatever
	// edit came before (the one-block-paragraph row), and the row would count that render rather
	// than the delete's cost.
	const closing = "Closing paragraph.\n"
	atMain := carryCostAtMain(t)

	for _, row := range []struct {
		name, seed, want string
		// moved is the text of the list item, or of the top-level paragraph, whose blockId a
		// browser's move, or the API move, must keep.
		moved string
		// renders is the document renders each typed update makes.
		renders int
		edit    func(*testing.T, *roomPeer)
	}{
		{
			name: "table-menu-delete-header-row", seed: table, want: promotedTable,
			edit: func(t *testing.T, page *roomPeer) {
				page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					table := carryCostBlock(t, tree, "table")
					// The menu keeps header row 0 and its header cells, promotes row 1's
					// contents into them, and deletes row 1 in the same peer update.
					for column, cell := range table.Children[1].Children {
						table.Children[0].Children[column].Children = cell.Children
					}
					table.Children = slices.Delete(table.Children, 1, 2)
					return tree
				})
			},
		},
		{
			name: "api-delete-header-row", seed: table, want: promotedTable,
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "delete header row", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "delete_row", Block: carryCostBlock(t, tree, "table").ID(), Index: []byte("0")}
				})
			},
		},
		{
			name: "tab-list-item", seed: flatList, want: nestedList, moved: "Bravo",
			edit: func(t *testing.T, page *roomPeer) {
				page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					list := carryCostBlock(t, tree, "bullet_list")
					item := list.Children[1]
					list.Children = slices.Delete(list.Children, 1, 2)
					list.Children[0].Children = append(list.Children[0].Children, &pmdoc.Node{
						Type: "bullet_list", Children: []*pmdoc.Node{item},
					})
					return tree
				})
			},
		},
		{
			name: "shift-tab-list-item", seed: nestedList, want: flatList, moved: "Bravo",
			edit: func(t *testing.T, page *roomPeer) {
				page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					list := carryCostBlock(t, tree, "bullet_list")
					parent := list.Children[0]
					item := parent.Children[1].Children[0]
					parent.Children = slices.Delete(parent.Children, 1, 2)
					list.Children = slices.Insert(list.Children, 1, item)
					return tree
				})
			},
		},
		{
			name: "api-retype-bullet-to-ordered", seed: flatList, want: orderedList,
			edit: func(t *testing.T, page *roomPeer) {
				if _, err := joinedReplaceText(page.service, page.artifactID,
					page.text(carryCostTypedParagraph).ToString()+"\n\n"+orderedList, reuseAgent); err != nil {
					t.Fatalf("retype the list as ordered through the API: %v", err)
				}
			},
		},
		{
			name: "api-retype-ordered-to-bullet", seed: orderedList, want: flatList,
			edit: func(t *testing.T, page *roomPeer) {
				if _, err := joinedReplaceText(page.service, page.artifactID,
					page.text(carryCostTypedParagraph).ToString()+"\n\n"+flatList, reuseAgent); err != nil {
					t.Fatalf("retype the list as bullet through the API: %v", err)
				}
			},
		},
		{
			name: "outliner-drag", seed: flatList, want: "- Alpha\n- Charlie\n- Delta\n- Bravo\n", moved: "Bravo",
			edit: func(t *testing.T, page *roomPeer) { carryCostCutAndPaste(t, page, 1, 3) },
		},
		{
			name: "outliner-alt-up", seed: flatList, want: "- Alpha\n- Charlie\n- Bravo\n- Delta\n", moved: "Charlie",
			edit: func(t *testing.T, page *roomPeer) { carryCostCutAndPaste(t, page, 2, 1) },
		},
		{
			name: "outliner-alt-down", seed: flatList, want: "- Alpha\n- Charlie\n- Bravo\n- Delta\n", moved: "Bravo",
			edit: func(t *testing.T, page *roomPeer) { carryCostCutAndPaste(t, page, 1, 2) },
		},
		{
			name: "api-move", seed: flatList, want: "- Alpha\n- Charlie\n- Delta\n- Bravo\n", moved: "Bravo",
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "move the list item", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "move", Block: listItemBlockID(t, tree, "Bravo"), After: "Delta"}
				})
			},
		},
		{
			name: "api-move-paragraph", seed: paragraphs, want: "PFIRST\n\nPLAST\n\nPTARGET\n", moved: "PTARGET",
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "move the paragraph", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{
						Op: "move", Block: blockIDOfText(t, tree, "PTARGET"), After: "block:" + blockIDOfText(t, tree, "PLAST"),
					}
				})
			},
		},
		{
			name: "table-menu-delete-body-row", seed: table, want: withoutBodyRow,
			edit: func(t *testing.T, page *roomPeer) {
				page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					table := carryCostBlock(t, tree, "table")
					table.Children = slices.Delete(table.Children, 2, 3)
					return tree
				})
			},
		},
		{
			name: "api-delete-body-row", seed: table, want: withoutBodyRow,
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "delete the body row", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "delete_row", Block: carryCostBlock(t, tree, "table").ID(), Index: []byte("2")}
				})
			},
		},
		{
			name: "page-delete-list-item", seed: flatList, want: withoutDelta,
			edit: func(t *testing.T, page *roomPeer) {
				page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					list := carryCostBlock(t, tree, "bullet_list")
					list.Children = slices.Delete(list.Children, 3, 4)
					return tree
				})
			},
		},
		{
			name: "api-delete-list-item", seed: flatList, want: withoutDelta,
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "delete the list item", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "delete", Block: listItemBlockID(t, tree, "Delta")}
				})
			},
		},
		{
			name: "page-delete-table", seed: table + "\n" + closing, want: closing,
			edit: func(t *testing.T, page *roomPeer) { carryCostPageDelete(t, page, "table") },
		},
		{
			name: "api-delete-table", seed: table + "\n" + closing, want: closing,
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "delete the table", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "delete", Block: carryCostBlock(t, tree, "table").ID()}
				})
			},
		},
		{
			name: "page-delete-list", seed: flatList + "\n" + closing, want: closing,
			edit: func(t *testing.T, page *roomPeer) { carryCostPageDelete(t, page, "bullet_list") },
		},
		{
			name: "api-delete-list", seed: flatList + "\n" + closing, want: closing,
			edit: func(t *testing.T, page *roomPeer) {
				carryCostApplyOp(t, page, "delete the list", func(tree *pmdoc.Node) model.EditOp {
					return model.EditOp{Op: "delete", Block: carryCostBlock(t, tree, "bullet_list").ID()}
				})
			},
		},
		{
			name: "page-retype-bullet-to-ordered", seed: flatList, want: orderedList,
			edit: func(t *testing.T, page *roomPeer) { carryCostPageRetype(t, page, "bullet_list", "ordered_list") },
		},
		{
			name: "page-retype-ordered-to-bullet", seed: orderedList, want: flatList,
			edit: func(t *testing.T, page *roomPeer) { carryCostPageRetype(t, page, "ordered_list", "bullet_list") },
		},
		{
			name: "api-markers-bullet-to-ordered", seed: flatList, want: orderedList,
			edit: func(t *testing.T, page *roomPeer) { carryCostMarkerRetype(t, page, true) },
		},
		{
			name: "api-markers-ordered-to-bullet", seed: orderedList, want: flatList,
			edit: func(t *testing.T, page *roomPeer) { carryCostMarkerRetype(t, page, false) },
		},
		{
			// A document of the typed paragraph alone, beside no structural edit: the room renders
			// a document of one block whole on each typed update, and main renders it as often.
			name: "one-block-paragraph", renders: 1,
			edit: func(*testing.T, *roomPeer) {},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			counter := &carryCostStatements{}
			counted := storetest.TracedStore(t, database, counter)
			deps := testServiceDeps(counted)
			deps.Settle = time.Hour
			// A periodic compaction check is not part of a keystroke's append. Keep it out
			// of the counted pool even on a runner that takes longer than compactTail.
			deps.NoCompactionQueue = true
			service := New(deps)
			testcleanup.Add(t, func() {
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			holdRoomsResident(t, service)
			artifactID := createDocument(t, database, "# First")
			seedServiceText(t, service, artifactID, carryCostTypedParagraph+"\n\n"+row.seed)
			page := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
			settleCurrentGeneration(t, service, artifactID)
			page.sync()
			waitForLandedAppends(t, service, artifactID)
			renders := countRenders(t)

			typeAndMeasure := func(phase, typed string) {
				t.Helper()
				// Own reads use the untraced database, outside the measurement. Awaiting
				// each append prevents it from sharing a batch with the structural edit.
				head := storedHead(t, database, artifactID)
				text := page.text(carryCostTypedParagraph)
				beforeRenders, beforeStatements := len(renders()), counter.Count()
				page.send(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), typed, nil) })
				waitForLandedAppends(t, service, artifactID)
				rendered, statements := len(renders())-beforeRenders, counter.Count()-beforeStatements
				t.Logf("COST case=%s phase=%s renders=%d statements=%d", row.name, phase, rendered, statements)
				if rendered != row.renders {
					t.Errorf("%s typing %s the structural edit rendered %d documents, want %d", row.name, phase, rendered, row.renders)
				}
				count, measured := atMain[row.name+" "+phase]
				switch {
				case atMain == nil:
				case !measured:
					t.Errorf("%s typing %s the structural edit has no count at main in %s",
						row.name, phase, os.Getenv(carryCostAtMainEnv))
				default:
					if rendered != count.renders {
						t.Errorf("%s typing %s the structural edit rendered %d documents, main rendered %d",
							row.name, phase, rendered, count.renders)
					}
					if statements > count.statements {
						t.Errorf("%s typing %s the structural edit sent %d statements, want at most the %d main sent",
							row.name, phase, statements, count.statements)
					}
				}
				if got := storedHead(t, database, artifactID); got != head+1 {
					t.Fatalf("%s typed update advanced the durable head from %d to %d, want one append", phase, head, got)
				}
				if statements == 0 || !storedHoldsPeerEdit(t, database, artifactID, page.doc) {
					t.Fatalf("%s typed update was not counted and stored: statements=%d", phase, statements)
				}
			}

			typeAndMeasure("before", "b")
			var movedID string
			if row.moved != "" {
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				movedID = carryCostMovedID(t, tree, row.moved)
			}
			row.edit(t, page)
			waitForLandedAppends(t, service, artifactID)
			page.sync()
			carryCostRequireDocument(t, page, carryCostTypedParagraph+"b\n\n"+row.want)
			if movedID != "" {
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				if got := carryCostMovedID(t, tree, row.moved); got != movedID {
					t.Fatalf("the moved item %q carries blockId %q, want its original %q", row.moved, got, movedID)
				}
			}
			typeAndMeasure("after", "a")
			carryCostRequireDocument(t, page, carryCostTypedParagraph+"ba\n\n"+row.want)
		})
	}
}

func carryCostBlock(t *testing.T, tree *pmdoc.Node, typ string) *pmdoc.Node {
	t.Helper()
	for _, node := range tree.Children {
		if node.Type == typ {
			return node
		}
	}
	t.Fatalf("the document holds no top-level %s", typ)
	return nil
}

// carryCostCount is what one row's typed update cost at main.
type carryCostCount struct {
	renders    int
	statements int64
}

// carryCostAtMain is what each row's typed update cost at main, keyed "<case> <phase>", read from
// the file carryCostAtMainEnv names, and nil where it names none.
func carryCostAtMain(t *testing.T) map[string]carryCostCount {
	t.Helper()
	path := os.Getenv(carryCostAtMainEnv)
	if path == "" {
		return nil
	}
	output, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read main's counts: %v", err)
	}
	counts := map[string]carryCostCount{}
	for _, match := range carryCostLine.FindAllStringSubmatch(string(output), -1) {
		renders, err := strconv.Atoi(match[3])
		if err != nil {
			t.Fatalf("main's count %q: %v", match[0], err)
		}
		statements, err := strconv.ParseInt(match[4], 10, 64)
		if err != nil {
			t.Fatalf("main's count %q: %v", match[0], err)
		}
		counts[match[1]+" "+match[2]] = carryCostCount{renders: renders, statements: statements}
	}
	if len(counts) == 0 {
		t.Fatalf("%s names %s, which holds no COST line", carryCostAtMainEnv, path)
	}
	t.Logf("COST-MAIN counts=%d from %s", len(counts), path)
	return counts
}

// carryCostMovedID is the block ID a move must keep: the list item holding text, or the top-level
// paragraph that is text where no item holds it.
func carryCostMovedID(t *testing.T, tree *pmdoc.Node, text string) string {
	t.Helper()
	paragraph := blockIDOfText(t, tree, text)
	for _, node := range tree.Children {
		if node.ID() == paragraph {
			return paragraph
		}
	}
	return listItemBlockID(t, tree, text)
}

// carryCostApplyOp writes the operation op reads off the page's tree through the API, as an agent.
func carryCostApplyOp(t *testing.T, page *roomPeer, what string, op func(*pmdoc.Node) model.EditOp) {
	t.Helper()
	tree, err := treeOf(page.doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := joinedApplyOps(page.service, page.artifactID, []model.EditOp{op(tree)}, reuseAgent, nil); err != nil {
		t.Fatalf("%s through the API: %v", what, err)
	}
}

// carryCostPageDelete is a page's delete of the document's whole top-level block of type typ.
func carryCostPageDelete(t *testing.T, page *roomPeer, typ string) {
	t.Helper()
	page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		block := carryCostBlock(t, tree, typ)
		tree.Children = slices.DeleteFunc(tree.Children, func(node *pmdoc.Node) bool { return node == block })
		return tree
	})
}

// carryCostPageRetype is a page's retype of the document's list in one transaction, as a
// setNodeMarkup and the list-order plugin's appended transaction write it: the list takes type to
// and keeps its blockId and spread, and each item takes that type's label and listType.
func carryCostPageRetype(t *testing.T, page *roomPeer, from, to string) {
	t.Helper()
	page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		list := carryCostBlock(t, tree, from)
		var spread pmdoc.Attr[bool]
		switch core := list.Attrs.Core.(type) {
		case pmdoc.BulletListAttrs:
			spread = core.Spread
		case pmdoc.OrderedListAttrs:
			spread = core.Spread
		}
		list.Type = to
		list.Attrs.Core = pmdoc.BulletListAttrs{Spread: spread}
		if to == "ordered_list" {
			list.Attrs.Core = pmdoc.OrderedListAttrs{Order: pmdoc.Some(1.0), Spread: spread}
		}
		for index, item := range list.Children {
			core, _ := item.Attrs.Core.(pmdoc.ListItemAttrs)
			core.Label, core.ListType = pmdoc.Some("•"), pmdoc.Some("bullet")
			if to == "ordered_list" {
				core.Label, core.ListType = pmdoc.Some(fmt.Sprintf("%d.", index+1)), pmdoc.Some("ordered")
			}
			item.Attrs.Core = core
		}
		return tree
	})
}

// carryCostMarkerRetype is an agent's retype of the document's list by its markers alone: it reads
// the document's text and token, and writes that text back with only the list's markers changed,
// naming the token it read.
func carryCostMarkerRetype(t *testing.T, page *roomPeer, ordered bool) {
	t.Helper()
	read, token, err := page.service.TextWithToken(context.Background(), page.artifactID)
	if err != nil {
		t.Fatalf("read the document's text and token: %v", err)
	}
	number := 0
	retyped := carryCostListMarker.ReplaceAllStringFunc(read, func(string) string {
		if !ordered {
			return "- "
		}
		number++
		return fmt.Sprintf("%d. ", number)
	})
	if retyped == read {
		t.Fatalf("the document's text %q holds no list marker the retype changes", read)
	}
	if _, err := joinedReplaceTextNaming(page.service, page.artifactID, retyped, reuseAgent,
		&model.EditPrecondition{Document: token}); err != nil {
		t.Fatalf("retype the list by its markers through the API: %v", err)
	}
}

// carryCostCutAndPaste sends the outliner's two updates, keeping the item's blockId while
// replacing its CRDT elements. to is its index in the list after the cut.
func carryCostCutAndPaste(t *testing.T, page *roomPeer, from, to int) {
	t.Helper()
	var item *pmdoc.Node
	page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		list := carryCostBlock(t, tree, "bullet_list")
		item = list.Children[from]
		list.Children = slices.Delete(list.Children, from, from+1)
		return tree
	})
	waitForLandedAppends(t, page.service, page.artifactID)
	page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		list := carryCostBlock(t, tree, "bullet_list")
		list.Children = slices.Insert(list.Children, to, item)
		return tree
	})
	waitForLandedAppends(t, page.service, page.artifactID)
}

// These independent renders check the edit's result outside either measured keystroke. Comparing
// canonical markdown avoids depending on table padding or the renderer's choice of list labels.
func carryCostRequireDocument(t *testing.T, page *roomPeer, markdown string) {
	t.Helper()
	tree, err := treeOf(page.room())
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
		t.Fatalf("the structural edit and typing left %q, want %q", got, want)
	}
}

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
// list item: a cut and a paste where the item stays a list item, and the final-tree diff where its
// only paragraph lands in no list.
func TestAPIMoveOfAListItemTheBatchInsertedIsDecidedByWhereItLands(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator, which every parse in the process draws from
	// (pmdoc.SetBlockIDGenerator).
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
		name, block, after string
		cut                bool
	}{
		{name: "the item, into a list", block: item, after: "KLAST", cut: true},
		{name: "its only paragraph, into a list", block: paragraph, after: "KLAST", cut: true},
		{name: "its only paragraph, to a place in no list", block: paragraph, after: "End.", cut: false},
	} {
		batch, err := applyOperations(parse(), []model.EditOp{
			insert,
			{Op: "move", Block: row.block, After: row.after},
		})
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if cut := len(batch.moves) == 1; cut != row.cut {
			t.Errorf("%s: cut and paste = %t, want %t", row.name, cut, row.cut)
		}
	}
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

func TestAPIMoveKeepsTheOnlyStagedElement(t *testing.T) {
	// Not parallel: the node and mark rows replace pmdoc's process-wide schema manifest.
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
