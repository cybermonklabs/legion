//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const tableBatchTable = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n"

func deleteFirstRow(tree *pmdoc.Node) model.EditOp {
	for _, block := range tree.Children {
		if block.Type == "table" {
			return model.EditOp{Op: "delete_row", Block: block.ID(), Index: []byte("1")}
		}
	}
	panic("the document holds no table")
}

func guardOfTheDocument(t *testing.T, service *Service, artifactID string) model.EditPrecondition {
	t.Helper()
	token, err := nodeToken(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatal(err)
	}
	return model.EditPrecondition{Document: token}
}

func guardOfItsBlocks(t *testing.T, service *Service, artifactID string) model.EditPrecondition {
	t.Helper()
	blocks, err := service.Blocks(t.Context(), artifactID)
	if err != nil {
		t.Fatalf("read the blocks' tokens: %v", err)
	}
	guard := model.EditPrecondition{}
	for _, block := range blocks {
		guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
	}
	return guard
}

const tableBatchParagraphs = 30

func tableBatchDocument() string {
	var text strings.Builder
	for index := range tableBatchParagraphs {
		fmt.Fprintf(&text, "Paragraph %d holds first.\n\n", index)
	}
	return text.String() + tableBatchTable
}

func changeEachParagraph(from, to string) []model.EditOp {
	ops := make([]model.EditOp, 0, tableBatchParagraphs+1)
	for index := range tableBatchParagraphs {
		ops = append(ops, model.EditOp{Op: "replace", Find: fmt.Sprintf("Paragraph %d holds %s.", index, from), With: fmt.Sprintf("Paragraph %d holds %s.", index, to)})
	}
	return ops
}

func TestABatchThatDeletesATableRowRunsOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		guard func(*testing.T, *Service, string) model.EditPrecondition
	}{
		{"under the document's token", guardOfTheDocument},
		{"under the token of each block", guardOfItsBlocks},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newResidentReadService(t, tableBatchDocument())
			var steps atomic.Int64
			service.whileComputing = func() { steps.Add(1) }
			run := func(ops []model.EditOp) int64 {
				t.Helper()
				guard := row.guard(t, service, artifactID)
				steps.Store(0)
				if _, err := joinedApplyOps(service, artifactID, ops, editingSession, &guard); err != nil {
					t.Fatalf("apply a batch of %d operations: %v", len(ops), err)
				}
				return steps.Load()
			}
			without := run(changeEachParagraph("first", "second"))
			with := run(append(changeEachParagraph("second", "third"), deleteFirstRow(liveTree(t, service, artifactID))))
			if without < tableBatchParagraphs || with-without >= tableBatchParagraphs {
				t.Fatalf("a batch of %d replacements took %d steps, and with one row deletion %d: want less than another run of the batch between them", tableBatchParagraphs, without, with)
			}
			if stored := roomMarkdown(t, service, artifactID); strings.Contains(stored, "delete") || strings.Count(stored, "holds third.") != tableBatchParagraphs {
				t.Fatalf("the document after both batches holds %q", stored)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARowDeletionRunsAgainUnderASchemaThatIsInstalledDuringItsCheck(t *testing.T) {
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	service, artifactID := newResidentReadService(t, tableBatchDocument())
	guard := guardOfTheDocument(t, service, artifactID)
	ops := append(changeEachParagraph("first", "second"), deleteFirstRow(liveTree(t, service, artifactID)))
	var steps atomic.Int64
	service.whileComputing = func() {
		if steps.Add(1) == 1 {
			if err := pmdoc.Install(installed); err != nil {
				t.Errorf("install a schema during the batch's check: %v", err)
			}
		}
	}
	if _, err := joinedApplyOps(service, artifactID, ops, editingSession, &guard); err != nil {
		t.Fatalf("the edit over an install: %v", err)
	}
	if steps.Load() < 2*tableBatchParagraphs {
		t.Fatalf("the batch took %d steps, want a second run of its %d operations under the installed schema", steps.Load(), len(ops))
	}
	if stored := roomMarkdown(t, service, artifactID); strings.Contains(stored, "delete") || strings.Count(stored, "holds second.") != tableBatchParagraphs {
		t.Fatalf("the document after the batch holds %q", stored)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARowDeletionWritesTheDefaultOfASchemaInstalledDuringARefusedAttempt(t *testing.T) {
	installed := pmdoctest.CalloutKindDefault(t, 1, "warning")
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindDefault(t, 1, "note"))
	service, artifactID := newResidentReadService(t, "Alpha.\n\n"+tableBatchTable+"\nBravo.\n")
	tree := liveTree(t, service, artifactID)
	guard := guardOfTheDocument(t, service, artifactID)
	peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	write := func(text string) {
		peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[2].Children[0].Text = text
			return tree
		})
	}
	var changed, undone atomic.Bool
	service.whileComputing = func() {
		if changed.CompareAndSwap(false, true) {
			write("Bravo grew longer.")
		}
	}
	service.afterForkRead = func(string) {
		if changed.Load() && undone.CompareAndSwap(false, true) {
			write("Bravo.")
			if err := pmdoc.Install(installed); err != nil {
				t.Errorf("install a schema during the write's first attempt: %v", err)
			}
		}
	}
	ops := []model.EditOp{{Op: "retype", Block: tree.Children[0].ID(), Type: "callout"}, deleteFirstRow(tree)}
	if _, err := joinedApplyOps(service, artifactID, ops, editingSession, &guard); err != nil {
		t.Fatalf("the edit over an install: %v", err)
	}
	if !undone.Load() {
		t.Fatal("no attempt of the write read the document that the browser had changed")
	}
	if stored := roomMarkdown(t, service, artifactID); !strings.Contains(stored, `kind="warning"`) || strings.Contains(stored, "delete") {
		t.Fatalf("the document holds %q, want the callout with the installed schema's kind and the table without its row", stored)
	}
}

func markTableCell(tree *pmdoc.Node, id string) *pmdoc.Node {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && node.Text == "delete" {
			node.Marks = append(node.Marks, pmdoc.Mark{
				Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(id), By: pmdoc.Some("user:alice")}},
			})
		}
		return true
	})
	return tree
}

func TestARowDeletionWritesTheDocumentThatABrowserChangedAfterItsCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		guard   func(*testing.T, *Service, string) model.EditPrecondition
		covers  int
		arrives func(*pmdoc.Node) *pmdoc.Node
		refused string
		want    string
		last    string
	}{
		{
			name: "newer text of another paragraph is kept", guard: guardOfItsBlocks, covers: 2,
			arrives: func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[2].Children[0].Text = "Bravo grew longer."
				return tree
			},
			want: "Delta.\n\n| Key | Value |\n| --- | --- |\n| retain | row |\n\nBravo grew longer.\n",
		},
		{
			name: "a paragraph made again with the same text keeps its new id", guard: guardOfItsBlocks, covers: 2,
			arrives: func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[2].SetID("made-again")
				return tree
			},
			want: "Delta.\n\n| Key | Value |\n| --- | --- |\n| retain | row |\n\nBravo.\n",
			last: "made-again",
		},
		{
			name: "an anchor on the row refuses a batch whose guard leaves the table out", guard: guardOfItsBlocks, covers: 1,
			arrives: func(tree *pmdoc.Node) *pmdoc.Node { return markTableCell(tree, uuid.NewString()) },
			refused: `operation 1: invalid document operation field "index": table anchors changed during validation; retry`,
		},
		{
			name: "an anchor on the row changes the token of a guarded table", guard: guardOfItsBlocks, covers: 2,
			arrives: func(tree *pmdoc.Node) *pmdoc.Node { return markTableCell(tree, uuid.NewString()) },
			refused: `apply live document operations: document edit precondition failed: block "TABLE" changed`,
		},
		{
			name: "an anchor on the row changes the document's token", guard: guardOfTheDocument,
			arrives: func(tree *pmdoc.Node) *pmdoc.Node { return markTableCell(tree, uuid.NewString()) },
			refused: "apply live document operations: document edit precondition failed: document changed",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const text = "Alpha.\n\n" + tableBatchTable + "\nBravo.\n"
			service, artifactID := newResidentReadService(t, text)
			tree := liveTree(t, service, artifactID)
			guard := row.guard(t, service, artifactID)
			guard.Blocks = guardOnly(guard.Blocks, tree.Children[:row.covers]...)
			peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			var arrived atomic.Bool
			service.whileComputing = func() {
				if arrived.CompareAndSwap(false, true) {
					peer.editTree(row.arrives)
				}
			}
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha.", With: "Delta."}, deleteFirstRow(tree)}, editingSession, &guard)
			if !arrived.Load() {
				t.Fatal("the edit was checked before the browser changed the document")
			}
			if row.refused != "" {
				refused := strings.Replace(row.refused, "TABLE", tree.Children[1].ID(), 1)
				if err == nil || err.Error() != refused {
					t.Fatalf("the edit = %v, want the write itself to refuse it: %s", err, refused)
				}
				if stored := roomMarkdown(t, service, artifactID); stored != text {
					t.Fatalf("the refused edit left %q, want %q", stored, text)
				}
				return
			}
			if err != nil {
				t.Fatalf("the edit beside a browser's text: %v", err)
			}
			if stored := roomMarkdown(t, service, artifactID); stored != row.want {
				t.Fatalf("the document holds %q, want %q", stored, row.want)
			}
			if stored := liveTree(t, service, artifactID).Children[2].ID(); row.last != "" && stored != row.last {
				t.Fatalf("the last paragraph is stored as block %q, want %q", stored, row.last)
			}
		})
	}
}

func TestAnInsertThatNoLongerFitsBesideARowDeletionIsOfferedThePlaceBesideItsTarget(t *testing.T) {
	t.Parallel()
	const rule = "\n:::requirement{#r1}\nBravo.\n:::\n"
	service, artifactID := newResidentReadService(t, "Alpha.\n\n"+tableBatchTable+"\nBravo.\n"+rule)
	tree := liveTree(t, service, artifactID)
	guard := guardOfItsBlocks(t, service, artifactID)
	guard.Blocks = guardOnly(guard.Blocks, tree.Children[0], tree.Children[1], tree.Children[3])
	peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	var arrived atomic.Bool
	service.whileComputing = func() {
		if arrived.CompareAndSwap(false, true) {
			peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[2].Children[0].Text = "Charlie."
				return tree
			})
		}
	}
	first := 0
	ops := []model.EditOp{deleteFirstRow(tree), {Op: "insert", After: "Bravo.", Occurrence: &first, Markdown: "## H"}}
	_, err := joinedApplyOps(service, artifactID, ops, editingSession, &guard)
	if !arrived.Load() {
		t.Fatal("the edit was checked before the browser changed the document")
	}
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.HasPrefix(err.Error(), "operation 1: ") || namedAnchor.FindString(err.Error()) != `(after: "block:r1")` {
		t.Fatalf("the edit = %v, want the write itself to refuse operation 1 and to offer the place after the requirement", err)
	}
	if stored, want := roomMarkdown(t, service, artifactID), "Alpha.\n\n"+tableBatchTable+"\nCharlie.\n"+rule; stored != want {
		t.Fatalf("the refused edit left %q, want %q", stored, want)
	}
}

func guardOnly(blocks []model.EditBlockPrecondition, named ...*pmdoc.Node) []model.EditBlockPrecondition {
	return slices.DeleteFunc(blocks, func(block model.EditBlockPrecondition) bool {
		return !slices.ContainsFunc(named, func(node *pmdoc.Node) bool { return node.ID() == block.ID })
	})
}

func TestARowDeletionRefusesItsOperationsBeforeItsPrecondition(t *testing.T) {
	t.Parallel()
	missing := model.EditOp{Op: "replace", Find: "Nowhere.", With: "Anywhere."}
	replace := model.EditOp{Op: "replace", Find: "Alpha.", With: "Delta."}
	stale := func(*testing.T, *Service, string) model.EditPrecondition {
		return model.EditPrecondition{Document: "sha256:stale"}
	}
	tableAlone := func(t *testing.T, service *Service, artifactID string) model.EditPrecondition {
		guard := guardOfItsBlocks(t, service, artifactID)
		guard.Blocks = guardOnly(guard.Blocks, liveTree(t, service, artifactID).Children[1])
		return guard
	}
	operation := func(err error) bool { return errors.Is(err, pmdoc.ErrTargetNotFound) }
	precondition := func(err error) bool {
		var failed *ErrPreconditionFailed
		return errors.As(err, &failed)
	}
	uncovered := func(err error) bool {
		var invalid *ErrInvalidPrecondition
		return errors.As(err, &invalid)
	}
	anchored := func(err error) bool {
		var invalid *ErrInvalidOp
		return errors.As(err, &invalid) && strings.Contains(invalid.Reason, "anchor")
	}
	for _, row := range []struct {
		name     string
		guard    func(*testing.T, *Service, string) model.EditPrecondition
		op       model.EditOp
		anchor   bool
		refused  func(error) bool
		firstRun bool
	}{
		{name: "a stale token and an operation that finds nothing", guard: stale, op: missing, refused: operation, firstRun: true},
		{name: "a stale token and an anchored row", guard: stale, op: replace, anchor: true, refused: anchored, firstRun: true},
		{name: "a stale token alone", guard: stale, op: replace, refused: precondition},
		{name: "a block without a token and an operation that finds nothing", guard: tableAlone, op: missing, refused: operation, firstRun: true},
		{name: "a block without a token and an anchored row", guard: tableAlone, op: replace, anchor: true, refused: anchored, firstRun: true},
		{name: "a block without a token alone", guard: tableAlone, op: replace, refused: uncovered},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newResidentReadService(t, "Alpha.\n\n"+tableBatchTable)
			if row.anchor {
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node { return markTableCell(tree, uuid.NewString()) })
			}
			guard := row.guard(t, service, artifactID)
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{row.op, deleteFirstRow(liveTree(t, service, artifactID))}, editingSession, &guard)
			if err == nil || !row.refused(err) || strings.HasPrefix(err.Error(), "prevalidate live document operations: ") != row.firstRun {
				t.Fatalf("the edit = %T %v, refused by the first run: want %t", err, err, row.firstRun)
			}
		})
	}
}

func TestADeletionByItsMarkerFindsAnItemThatABrowserMadeAgainBesideARowDeletion(t *testing.T) {
	t.Parallel()
	service, artifactID := newResidentReadService(t, "Alpha.\n\n"+tableBatchTable+"\n- one\n- two\n")
	tree := liveTree(t, service, artifactID)
	guard := guardOfTheDocument(t, service, artifactID)
	peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	var arrived atomic.Bool
	service.whileComputing = func() {
		if arrived.CompareAndSwap(false, true) {
			made, err := treeOf(peer.doc)
			if err != nil {
				t.Fatalf("read the browser's document: %v", err)
			}
			made.Children[2].Children[0].Attrs.BlockID = pmdoc.Attr[string]{}
			peer.send(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, peer.fragment, made) })
			if err != nil {
				t.Fatalf("write the browser's item: %v", err)
			}
			if made, err = treeOf(peer.doc); err != nil || pmdoc.BlockIDRepairCount(made) != 1 {
				t.Fatalf("the browser's document lacks %d ids (%v), want the item's alone", pmdoc.BlockIDRepairCount(made), err)
			}
		}
	}
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{deleteFirstRow(tree), {Op: "delete", Find: "- one"}}, editingSession, &guard)
	if !arrived.Load() {
		t.Fatal("the edit was checked before the browser changed the document")
	}
	if err != nil {
		t.Fatalf("the edit beside a browser that made the item again: %v", err)
	}
	const want = "Alpha.\n\n| Key | Value |\n| --- | --- |\n| retain | row |\n\n- two\n"
	if stored := roomMarkdown(t, service, artifactID); stored != want {
		t.Fatalf("the document holds %q, want %q", stored, want)
	}
}

func TestARefusedBatchWritesIntoNoTreeThatWasReadBeforeItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID := newResidentReadService(t, "Alpha.\n\n"+tableBatchTable+"\n:::requirement{#r1}\nBravo.\n:::\n")
	tree := liveTree(t, service, artifactID)
	guard := guardOfItsBlocks(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "Charlie.\n"))
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	loaded, err := loadEdit(context.Background(), service, artifactID)
	if err != nil {
		t.Fatalf("the load before the lock: %v", err)
	}
	read, _ := loaded.Value(preloadedEditKey{}).(*preloadedEdit).prepared()
	start := read.tree.Node()
	if start == nil || pmdoc.BlockIDRepairCount(start) != 1 {
		t.Fatalf("the load before the lock read %+v, want a document whose last block has no id", start)
	}
	before := start.Clone()
	ops := []model.EditOp{deleteFirstRow(tree), {Op: "insert", After: "Bravo.", Markdown: "## H"}}
	_, _, err = applyLoadedEdit(service, loaded, artifactID, ops, &guard, func() {})
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || namedAnchor.FindString(err.Error()) != `(after: "block:r1")` {
		t.Fatalf("the edit = %v, want its insert refused and offered the place after the requirement, which a try found", err)
	}
	if !start.EqualWithBlockIDs(before) {
		t.Errorf("the edit wrote into the document that was read before its lock, whose last block now has the id %q", start.Children[3].ID())
	}
}
