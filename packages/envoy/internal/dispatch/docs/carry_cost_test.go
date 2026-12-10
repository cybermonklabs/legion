package docs

import (
	"context"
	"slices"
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

// mainTypedUpdateStatements counts the statements of one credited browser append in
// appendRoomTx: lock, begin and gate read; update insert, owed settlement, pending author and
// commit; then unlock. Measured at main 4bbe69c2761a69b2aec34d1b392f63c0504a25d2 across all 10
// cases before and after each structural edit: renders=0 and statements=8 in every row.
const mainTypedUpdateStatements = 8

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
	const flatList = "- Alpha\n- Bravo\n- Charlie\n- Delta\n"
	const nestedList = "- Alpha\n  - Bravo\n- Charlie\n- Delta\n"
	const orderedList = "1. Alpha\n2. Bravo\n3. Charlie\n4. Delta\n"

	for _, row := range []struct {
		name, seed, want string
		// moved is the item whose blockId a browser's move, or the API move, must keep.
		moved string
		edit  func(*testing.T, *roomPeer)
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
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				table := carryCostBlock(t, tree, "table")
				if _, err := joinedApplyOps(page.service, page.artifactID, []model.EditOp{{
					Op: "delete_row", Block: table.ID(), Index: []byte("0"),
				}}, reuseAgent, nil); err != nil {
					t.Fatalf("delete header row through the API: %v", err)
				}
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
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := joinedApplyOps(page.service, page.artifactID, []model.EditOp{{
					Op: "move", Block: listItemBlockID(t, tree, "Bravo"), After: "Delta",
				}}, reuseAgent, nil); err != nil {
					t.Fatalf("move the list item through the API: %v", err)
				}
			},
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
				if rendered != 0 {
					t.Errorf("%s typing %s the structural edit rendered %d documents, want 0", row.name, phase, rendered)
				}
				if statements > mainTypedUpdateStatements {
					t.Errorf("%s typing %s the structural edit sent %d statements, want at most %d at main",
						row.name, phase, statements, mainTypedUpdateStatements)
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
				movedID = listItemBlockID(t, tree, row.moved)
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
				if got := listItemBlockID(t, tree, row.moved); got != movedID {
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
