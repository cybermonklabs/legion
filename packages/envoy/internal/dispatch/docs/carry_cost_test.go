package docs

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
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
// TestTypedUpdatesBesideAStructuralEditCostWhatTheyCostAtMain run at a commit of main with this
// file laid over that checkout: main's counts for each row there. A run without it holds each
// typed update to the counts measured at the merge base (carryCostStatementsAtMain).
const carryCostAtMainEnv = "DISPATCH_CARRY_COST_AT_MAIN"

// carryCostStatementsAtMain is the statements every row's typed update sent, before its structural
// edit and after it, measured at the merge base of the change with main with this file laid over
// it, where each row's typed update rendered as many documents as its renders says.
const carryCostStatementsAtMain = 8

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
		ctx = c.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (*carryCostStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*carryCostStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

//nolint:paralleltest // countRenders records every document render the process makes, in the package variable documentRenders.
func TestTypedUpdatesBesideAStructuralEditCostWhatTheyCostAtMain(t *testing.T) {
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
					if statements > carryCostStatementsAtMain {
						t.Errorf("%s typing %s the structural edit sent %d statements, want at most the %d main sent at the merge base",
							row.name, phase, statements, carryCostStatementsAtMain)
					}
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
