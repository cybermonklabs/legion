package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestApplyOpsEditsLiveDocumentAndSettlesVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "one two one")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	first := 0
	applied, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "two", With: "TWO"},
		{Op: "insert", Markdown: "!", After: "end"},
		{Op: "delete", Find: "one ", Occurrence: &first},
	}, actor, nil)

	if err != nil || applied.Applied != 3 || !applied.Changed {
		t.Fatalf("applied = %#v, %v", applied, err)
	}
	waitForDocumentText(t, service, artifactID, "TWO one\n\n!\n")
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 1 || version.Authors[0] != actor {
		t.Fatalf("authors = %#v", version.Authors)
	}
}

func TestApplyOpsReportsABatchThatWroteNoUpdatesAsUnchanged(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	result, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "before", With: "before"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)

	if err != nil {
		t.Fatalf("no-op edit: %v", err)
	}
	if result.Applied != 1 || result.Changed || !reflect.DeepEqual(result.Unchanged, []int{0}) {
		t.Fatalf("no-op edit = %#v, want 1 applied, unchanged, naming operation 0", result)
	}
	waitForDocumentText(t, service, artifactID, "before\n")
}

func TestApplyOpsReportsABatchThatWroteUpdatesAndNoMarkdownAsUnchanged(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	blocksBefore, err := service.Blocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read blocks: %v", err)
	}
	first := 0
	result, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "before", After: "end"},
		{Op: "delete", Find: "before", Occurrence: &first},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)

	if err != nil {
		t.Fatalf("round-trip edit: %v", err)
	}
	if result.Applied != 2 || result.Changed {
		t.Fatalf("round-trip edit = %#v, want 2 applied and unchanged", result)
	}
	waitForDocumentText(t, service, artifactID, "before\n")
	blocksAfter, err := service.Blocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read blocks: %v", err)
	}
	if len(blocksBefore) != 1 || len(blocksAfter) != 1 || blocksBefore[0].ID == blocksAfter[0].ID {
		t.Fatalf("block ids %v -> %v; the round trip must write a new block, not nothing", blocksBefore, blocksAfter)
	}
}

func TestApplyOpsReportsAnEditThatOnlyDropsAnAnchorMarkAsChanged(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Keep anchored words here.")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "comment-1", By: model.Actor{Kind: "user", ID: "alice"},
	}, "anchored words", nil); err != nil {
		t.Fatalf("anchor a comment: %v", err)
	}
	result, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Keep anchored words", With: "Keep anchored words"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)

	if err != nil {
		t.Fatalf("replace over the anchor: %v", err)
	}
	if !result.Changed || len(result.Unchanged) != 0 {
		t.Fatalf("edit that dropped the anchor = %#v, want changed with no unchanged operation", result)
	}
	if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "comment-1"); ok {
		t.Fatal("the replace kept the anchor, so this no longer exercises the verdict")
	}
}

// If this test fails because it is brittle, delete it.
func TestValidateUploadPreconditionRefusesInTheWordsOfAnUpload(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		precondition model.EditPrecondition
		want         string
	}{
		{
			name:         "a blocks guard",
			precondition: model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: "intro", Token: "sha256:" + strings.Repeat("a", 64)}}},
			want:         "an upload's precondition names the document token and nothing else",
		},
		{
			name:         "an object naming nothing",
			precondition: model.EditPrecondition{},
			want:         "an upload's precondition names the token of the version it replaces as document",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateUploadPrecondition(test.precondition)
			var invalid *ErrInvalidPrecondition
			if !errors.As(err, &invalid) || invalid.Reason != test.want {
				t.Fatalf("ValidateUploadPrecondition(%#v) = %v, want ErrInvalidPrecondition saying %q", test.precondition, err, test.want)
			}
			if strings.Contains(err.Error(), "exactly one of document or blocks") {
				t.Fatalf("the refusal reads %q, want no choice between document and blocks, which an upload does not have", err)
			}
		})
	}
	if err := ValidateUploadPrecondition(model.EditPrecondition{Document: "sha256:" + strings.Repeat("a", 64)}); err != nil {
		t.Fatalf("an upload naming the document token = %v, want it kept", err)
	}
}

func TestApplyOperationLabelsInvalidRetypeFields(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Which transport should we expose?\n")
	if err != nil {
		t.Fatalf("parse source paragraph: %v", err)
	}
	blockID := tree.Children[0].ID()
	for _, test := range []struct {
		name  string
		op    model.EditOp
		field string
	}{
		{name: "unknown type", op: model.EditOp{Op: "retype", Block: blockID, Type: "missing"}, field: "type"},
		{name: "invalid attributes", op: model.EditOp{Op: "retype", Block: blockID, Type: "ask", Attributes: map[string]json.RawMessage{"urgency": json.RawMessage(`"now"`)}}, field: "attributes"},
		{name: "a server-owned attribute that no Go value holds", op: model.EditOp{Op: "retype", Block: blockID, Type: "ask", Attributes: map[string]json.RawMessage{"state": json.RawMessage(`1e999`)}}, field: "attributes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := applyAlone(tree, test.op)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != test.field {
				t.Fatalf("retype error = %v, want invalid %s", err, test.field)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestKeepAskBlockInStepWritesWhoAnsweredAndWhenWithoutTheAnswersWords(t *testing.T) {
	t.Parallel()
	const block = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, block)
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	words := "Yes."
	at := time.Date(2026, 9, 12, 13, 20, 0, 0, time.UTC)
	change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, Text: &words, At: at})
	change.Who, change.At = alice, at
	settleAskAs(t, service, artifactID, "ask-1", blockAskOn(t, service, artifactID, "ask-1").ID, alice, change)
	waitForDocumentText(t, service, artifactID,
		strings.Replace(block, `multiple="false"}`, `multiple="false" state="answered" answered_by="alice" answered_at="2026-09-12T13:20:00Z"}`, 1))
}

func TestApplyOpsRejectsAmbiguousTargetWithoutChangingDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "same same")
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "same", With: "changed"}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	var ambiguous *ErrAnchorAmbiguous
	if !errors.As(err, &ambiguous) || ambiguous.Kind != "quote" || ambiguous.Target != "same" {
		t.Fatalf("ambiguous edit error = %v, want the quote named", err)
	}
	if len(ambiguous.Candidates) != 2 {
		t.Fatalf("ambiguous candidates = %#v, want two candidates", ambiguous.Candidates)
	}
	waitForDocumentText(t, service, artifactID, "same same\n")
}

func TestApplyOpsResolvesAgainstDocumentInsideApply(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# First")
	if _, err := joinedReplaceText(service, artifactID, "base", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("prepare document: %v", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	service.srv.OnInject = func(ctx context.Context, info ygws.InjectInfo) error {
		select {
		case <-entered:
		default:
			close(entered)
			<-release
		}
		return service.allowInject(ctx, info)
	}

	result := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", Markdown: "!", After: "end"}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
		result <- err
	}()
	<-entered
	editLiveTree(t, service, artifactID, replaceRun("base", "base browser"))
	close(release)
	if err := <-result; err != nil {
		t.Fatalf("apply operation: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "base browser\n\n!\n")
}

func TestApplyOpsInsertsAtHeadingsAndEdgesAndReplacesInlineText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# Title\n\nBody text.\n")
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Intro.", After: "heading:Title"},
		{Op: "replace", Find: "text.", With: "text. more"},
		{Op: "insert", Markdown: "- item", Before: "start"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)

	if err != nil {
		t.Fatal(err)
	}
	waitForDocumentText(t, service, artifactID, "- item\n\n# Title\n\nIntro.\n\nBody text. more\n")
}

func TestApplyOpsRejectsAReplaceTheDocumentCannotHold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# keep")
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "keep", With: "- a\n- b"}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "with" || !strings.Contains(invalid.Reason, "which holds one line of text") {
		t.Fatalf("err = %v", err)
	}
	waitForDocumentText(t, service, artifactID, "# keep\n")
}

func TestApplyOperationRefusesTableRowsBeforeAHeaderCell(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ spec, markdown string }{
		{"| a | b |\n| --- | --- |\n| c | d |\n", "| x | y |"},
		{"| a |\n| --- |\n| c |\n", "| a |\n| - |\n| b |"},
	} {
		tree, err := parseInput(test.spec)
		if err != nil {
			t.Fatal(err)
		}
		_, err = applyAlone(tree, model.EditOp{Op: "insert", Before: "a", Markdown: test.markdown})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || invalid.Field != "markdown" {
			t.Fatalf("insert %q before a header cell: %v, want an invalid op on markdown", test.markdown, err)
		}
	}
}

func TestApplyOperationInsertsParagraphAfterTableContainingCellAnchor(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| Key | Value |\n| --- | --- |\n| A10 | old |\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{
		Op:       "insert",
		After:    "A10",
		Markdown: "Inserted paragraph",
	})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	const want = "| Key | Value |\n| --- | --- |\n| A10 | old |\n\nInserted paragraph\n\nAfter.\n"
	if markdown != want {
		t.Fatalf("paragraph after cell anchor = %q, want %q", markdown, want)
	}
}

func TestApplyOperationsInsertsBesideAStoredSpanTableSpendNoBatchBudget(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		width, rows       int
		paragraphsInserts int
	}{
		{name: "a header of 100 cells over 60 rows spanning it", width: 100, rows: 60, paragraphsInserts: 1},
		{name: "a header of 11 cells over 100 rows spanning it", width: 11, rows: 100, paragraphsInserts: 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Before."}}},
				spannedTable(test.width, test.rows),
			}}
			pmdoc.EnsureBlockIDs(tree)
			var ops []model.EditOp
			for range test.paragraphsInserts {
				ops = append(ops, model.EditOp{Op: "insert", After: "end", Markdown: "New."})
			}
			ops = append(ops, model.EditOp{Op: "insert", After: "end", Markdown: "| a | b |\n| - | - |\n| 1 | 2 |"})
			if _, err := applyOperations(tree, ops); err != nil {
				t.Fatalf("inserts beside the stored span table: %v, want them stored", err)
			}
		})
	}
}

func spannedTable(width, rows int) *pmdoc.Node {
	cell := func(kind string, colspan int) *pmdoc.Node {
		return &pmdoc.Node{
			Type: kind,
			Attrs: pmdoc.Attrs{Core: pmdoc.TableCellAttrs{
				Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(float64(colspan)),
				Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0),
			}},
			Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}},
		}
	}
	header := &pmdoc.Node{Type: "table_header_row"}
	for range width {
		header.Children = append(header.Children, cell("table_header", 1))
	}
	table := &pmdoc.Node{Type: "table", Children: []*pmdoc.Node{header}}
	for range rows {
		table.Children = append(table.Children, &pmdoc.Node{Type: "table_row", Children: []*pmdoc.Node{cell("table_cell", width)}})
	}
	return table
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationsChargesEveryTableRowInsertToTheBatch(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(strings.Repeat("| h ", 100) + "|\n" + strings.Repeat("| - ", 100) + "|\n| A10 " + strings.Repeat("| x ", 99) + "|\n")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Repeat("| y |\n", 60)
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "insert", After: "A10", Markdown: rows},
		{Op: "insert", After: "A10", Markdown: rows},
	})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "markdown" || !strings.Contains(err.Error(), "operation 1") || !strings.Contains(err.Error(), "limit 10000") {
		t.Fatalf("two table-row inserts padding 11,880 cells: %v, want operation 1 refused on markdown naming the limit", err)
	}
}

func TestApplyOperationInsertsParagraphAfterParagraphContainingAnchor(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Before anchor after.\n\nNext.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{
		Op:       "insert",
		After:    "anchor",
		Markdown: "Inserted paragraph",
	})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Before anchor after.\n\nInserted paragraph\n\nNext.\n"
	if markdown != want {
		t.Fatalf("paragraph after in-paragraph anchor = %q, want %q", markdown, want)
	}
}

func TestApplyOperationInsertsInlineMarkdownAsOwnParagraph(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Before anchor after.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{
		Op:       "insert",
		After:    "anchor",
		Markdown: " **bold**",
	})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Before anchor after.\n\n**bold**\n"
	if markdown != want {
		t.Fatalf("inline markdown insert = %q, want %q", markdown, want)
	}
}

func TestApplyOperationExtendsTableAfterCellAnchor(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| Key | Value |\n| --- | --- |\n| A10 | old |\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{
		Op:       "insert",
		After:    "A10",
		Markdown: "| A11 | new |",
	})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	const want = "| Key | Value |\n| --- | --- |\n| A10 | old |\n| A11 | new |\n"
	if markdown != want {
		t.Fatalf("table-row insertion = %q, want %q", markdown, want)
	}
}

func TestApplyOperationRejectsFindTargetSpanningTextblocks(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("one\n\ntwo\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []model.EditOp{
		{Op: "replace", Find: "one two", With: "changed"},
		{Op: "delete", Find: "one two"},
	} {
		_, err := applyAlone(tree, op)
		if !errors.Is(err, pmdoc.ErrTargetSpansBlocks) {
			t.Fatalf("%s spanning textblocks error = %v, want ErrTargetSpansBlocks", op.Op, err)
		}
	}
}

func TestApplyOperationMatchesPlainTextInsideInlineCodeAndLinks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		markdown string
		anchor   string
		want     string
	}{
		{
			name:     "inline code",
			markdown: "before `code anchor` after\n",
			anchor:   "code anchor",
			want:     "before `updated` after\n",
		},
		{
			name:     "link",
			markdown: "before [link anchor](https://example.com) after\n",
			anchor:   "link anchor",
			want:     "before [updated](https://example.com) after\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{
				Op:   "replace",
				Find: test.anchor,
				With: "updated",
			})
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace %q = %q, want %q", test.anchor, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationExplainsRenderedQuoteMatching(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Use `config` with care.\n\nUse it sparingly.\n\nUnrelated paragraph.\n\nAnother one.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyOperations(tree, []model.EditOp{{
		Op:   "replace",
		Find: "Use `missing`",
		With: "updated",
	}})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) {
		t.Fatalf("rendered quote error = %v, want *ErrQuoteNotFound", err)
	}
	want := []string{"Use config with care.", "Use it sparingly.", "Unrelated paragraph."}
	if missing.Quote != "Use `missing`" || !reflect.DeepEqual(missing.Nearest, want) {
		t.Fatalf("rendered quote miss = %q, nearest %q; want the quote and %q", missing.Quote, missing.Nearest, want)
	}
}

const askFixture = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"

func TestApplyOperationDeletesABlockByID(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("# Title\n\n" + askFixture + "\n1. only\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	listID := tree.Children[2].ID()
	next, err := applyOperations(tree, []model.EditOp{
		{Op: "delete", Block: "decision"},
		{Op: "delete", Block: listID},
	})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next.tree)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "# Title\n\nAfter.\n" {
		t.Fatalf("after block deletes = %q", markdown)
	}
	if _, err := applyAlone(tree, model.EditOp{Op: "delete", Block: "missing"}); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("unknown block error = %v, want ErrTargetNotFound", err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "delete"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "find or block" {
		t.Fatalf("delete without a target error = %v, want invalid find or block", err)
	}
}

func TestApplyOperationsExplainsBlockCascadeWithinBatch(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("- Parent\n  - Child\n")
	if err != nil {
		t.Fatal(err)
	}
	parentID := tree.Children[0].ID()
	childID := tree.Children[0].Children[0].ID()
	valid, err := pmdoc.ValidateDocument(tree, "BlockDescendantIDs")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := valid.BlockDescendantIDs(parentID)
	if err != nil {
		t.Fatalf("find delete cascade: %v", err)
	}
	foundChild := false
	for _, blockID := range removed {
		if blockID == childID {
			foundChild = true
			break
		}
	}
	if !foundChild {
		t.Fatalf("delete cascade targets = %q, want child %q", removed, childID)
	}
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "delete", Block: parentID},
		{Op: "delete", Block: childID},
	})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "block" ||
		!strings.Contains(invalid.Reason, `block "`+childID+`" was removed by operation 0 as a cascade of delete {block:"`+parentID+`"}`) {
		t.Fatalf("cascade batch error = %v", err)
	}
}

func TestApplyOperationDeletingABlocksWholeTextRemovesTheBlock(t *testing.T) {
	t.Parallel()
	const list = "# Acceptance\n\n- first criterion\n- second criterion\n- third criterion\n\n## Next\n"
	for _, test := range []struct {
		name     string
		markdown string
		ops      []model.EditOp
		want     string
	}{
		{
			name:     "whole item text removes the item",
			markdown: list,
			ops:      []model.EditOp{{Op: "delete", Find: "second criterion"}},
			want:     "# Acceptance\n\n- first criterion\n- third criterion\n\n## Next\n",
		},
		{
			name:     "every item removed removes the list",
			markdown: list,
			ops: []model.EditOp{
				{Op: "delete", Find: "first criterion"},
				{Op: "delete", Find: "second criterion"},
				{Op: "delete", Find: "third criterion"},
			},
			want: "# Acceptance\n\n## Next\n",
		},
		{
			name:     "partial text keeps the item",
			markdown: list,
			ops:      []model.EditOp{{Op: "delete", Find: " criterion", Occurrence: new(0)}},
			want:     "# Acceptance\n\n- first\n- second criterion\n- third criterion\n\n## Next\n",
		},
		{
			name:     "whole paragraph text removes the paragraph",
			markdown: "Keep.\n\nRemove me.\n\nAlso keep.\n",
			ops:      []model.EditOp{{Op: "delete", Find: "Remove me."}},
			want:     "Keep.\n\nAlso keep.\n",
		},
		{
			name:     "whole heading text removes the heading",
			markdown: "# Keep\n\n## Remove\n\nBody.\n",
			ops:      []model.EditOp{{Op: "delete", Find: "## Remove"}},
			want:     "# Keep\n\nBody.\n",
		},
		{
			name:     "table cell text is removed but the cell stays",
			markdown: "| Key | Value |\n| --- | --- |\n| A10 | old |\n",
			ops:      []model.EditOp{{Op: "delete", Find: "old"}},
			want:     "| Key | Value |\n| --- | --- |\n| A10 |  |\n",
		},
		{
			name:     "a parent bullet's nested list is hoisted into its place",
			markdown: "- Parent\n  - child one\n  - child two\n- Sibling\n",
			ops:      []model.EditOp{{Op: "delete", Find: "Parent"}},
			want:     "- child one\n- child two\n- Sibling\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyOperations(tree, test.ops)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(next.tree)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("after deletes = %q, want %q", markdown, test.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationDeleteThatEmptiesATypedBlockNamesTheSchemaRule(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(askFixture)
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "delete", Find: "Which transport?"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "find" || !strings.Contains(invalid.Reason, "typed block \"ask\"") {
		t.Fatalf("delete of an ask's only paragraph error = %v, want invalid find naming the ask content rule", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationDeleteOfABulletWithOtherContentNamesTheItemBlock(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("- Parent\n\n  Extra paragraph.\n\n- Sibling\n")
	if err != nil {
		t.Fatal(err)
	}
	itemID := tree.Children[0].Children[0].ID()
	_, err = applyAlone(tree, model.EditOp{Op: "delete", Find: "Parent"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "find" || !strings.Contains(invalid.Reason, `delete {block:"`+itemID+`"}`) {
		t.Fatalf("delete of a bullet with other content error = %v, want invalid find naming delete {block:%q}", err, itemID)
	}
	next, err := applyAlone(tree, model.EditOp{Op: "delete", Block: itemID})
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "- Sibling\n" {
		t.Fatalf("after deleting the item by id = %q", markdown)
	}
}

func TestApplyOperationMovesABlockToAnAnchor(t *testing.T) {
	t.Parallel()
	const contextMarkdown = "# Context\n\nThe context ends with no drift.\n\n## 4\\. Design\n\nDesign body.\n"
	tree, err := parseInput(askFixture + "\n" + contextMarkdown)
	if err != nil {
		t.Fatal(err)
	}
	designID := tree.Children[3].ID()
	for _, test := range []struct {
		name string
		op   model.EditOp
		want string
	}{
		{
			name: "after a quote",
			op:   model.EditOp{Op: "move", Block: "decision", After: "no drift."},
			want: "# Context\n\nThe context ends with no drift.\n\n" + askFixture + "\n## 4\\. Design\n\nDesign body.\n",
		},
		{
			name: "before a heading",
			op:   model.EditOp{Op: "move", Block: "decision", Before: "heading:4. Design"},
			want: "# Context\n\nThe context ends with no drift.\n\n" + askFixture + "\n## 4\\. Design\n\nDesign body.\n",
		},
		{
			name: "after a block id",
			op:   model.EditOp{Op: "move", Block: "decision", After: "block:" + designID},
			want: "# Context\n\nThe context ends with no drift.\n\n## 4\\. Design\n\n" + askFixture + "\nDesign body.\n",
		},
		{
			name: "to the end",
			op:   model.EditOp{Op: "move", Block: "decision", After: "end"},
			want: contextMarkdown + "\n" + askFixture,
		},
		{
			name: "insert also accepts a block id anchor",
			op:   model.EditOp{Op: "insert", Markdown: "Inserted.", Before: "block:" + designID},
			want: askFixture + "\n# Context\n\nThe context ends with no drift.\n\nInserted.\n\n## 4\\. Design\n\nDesign body.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			next, err := applyAlone(tree, test.op)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("after %s = %q, want %q", test.name, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationMoveRejectsMalformedAndSelfAnchoredMoves(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(askFixture + "\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		op    model.EditOp
		field string
	}{
		{name: "no block", op: model.EditOp{Op: "move", After: "After."}, field: "block"},
		{name: "no anchor", op: model.EditOp{Op: "move", Block: "decision"}, field: "after or before"},
		{name: "both anchors", op: model.EditOp{Op: "move", Block: "decision", After: "After.", Before: "start"}, field: "after or before"},
		{name: "quote inside the moved block", op: model.EditOp{Op: "move", Block: "decision", After: "transport"}, field: "after"},
		{name: "anchored to itself", op: model.EditOp{Op: "move", Block: "decision", Before: "block:decision"}, field: "before"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := applyAlone(tree, test.op)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != test.field {
				t.Fatalf("move error = %v, want invalid %s", err, test.field)
			}
		})
	}
	if _, err := applyAlone(tree, model.EditOp{Op: "move", Block: "missing", After: "After."}); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("unknown block error = %v, want ErrTargetNotFound", err)
	}
}

func TestApplyOperationRetypesATypedBlock(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(askFixture)
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{Op: "retype", Block: "decision", Type: "callout", Attributes: map[string]json.RawMessage{"kind": json.RawMessage(`"warning"`)}})
	if err != nil {
		t.Fatalf("retype ask block: %v", err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != ":::callout{#decision kind=\"warning\" title=\"\"}\nWhich transport?\n:::\n" {
		t.Fatalf("retyped ask = %q", markdown)
	}

	heading, err := parseInput("# Heading\n")
	if err != nil {
		t.Fatal(err)
	}
	headingID := heading.Children[0].ID()
	_, err = applyAlone(heading, model.EditOp{Op: "retype", Block: headingID, Type: "callout"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "block" {
		t.Fatalf("retype heading error = %v, want invalid block", err)
	}
}

func TestApplyOperationReplaceWritesTheBlocksItsTextNames(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{
			name:     "a paragraph and a list over a paragraph",
			markdown: "Intro.\n\nBody.\n\nAfter.\n",
			find:     "Body.",
			with:     "Here is the plan:\n\n- first\n- second",
			want:     "Intro.\n\nHere is the plan:\n\n- first\n- second\n\nAfter.\n",
		},
		{
			name:     "a list in the paragraph's place",
			markdown: "Intro.\n\nBody.\n\nAfter.\n",
			find:     "Body.",
			with:     "- first\n- second",
			want:     "Intro.\n\n- first\n- second\n\nAfter.\n",
		},
		{
			name:     "a list inside the item the text names",
			markdown: "- a\n\n  - x\n",
			find:     "x",
			with:     "x\n- y",
			want:     "- a\n\n  - x\n    - y\n",
		},
		{
			name:     "a list inside the first item of an ordered list",
			markdown: "1. one\n2. two\n",
			find:     "one",
			with:     "one\n- y",
			want:     "1. one\n   - y\n2. two\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceWritesEachKindOfBlockItsMarkdownNames(t *testing.T) {
	t.Parallel()
	const document = "Intro.\n\nBody.\n\nAfter.\n"
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{name: "a rule", markdown: document, find: "Body.", with: "---", want: "Intro.\n\n---\n\nAfter.\n"},
		{name: "a heading", markdown: document, find: "Body.", with: "# Title", want: "Intro.\n\n# Title\n\nAfter.\n"},
		{name: "a quotation", markdown: document, find: "Body.", with: "> quoted", want: "Intro.\n\n> quoted\n\nAfter.\n"},
		{
			name:     "a table",
			markdown: document,
			find:     "Body.",
			with:     "| a | b |\n| --- | --- |\n| c | d |",
			want:     "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |\n\nAfter.\n",
		},
		{
			name:     "a code block, from a line indented four spaces",
			markdown: document,
			find:     "Body.",
			with:     "    - Not a bullet",
			want:     "Intro.\n\n```\n- Not a bullet\n```\n\nAfter.\n",
		},
		{
			name:     "a heading of level 2, from the line of dashes under its text",
			markdown: document,
			find:     "Body.",
			with:     "Title\n---",
			want:     "Intro.\n\n## Title\n\nAfter.\n",
		},
		{
			name:     "front matter over the first paragraph's text",
			markdown: "Intro.\n\nBody.\n",
			find:     "Intro.",
			with:     "---\ntitle: T\n---",
			want:     "---\ntitle: T\n---\n\nBody.\n",
		},
		{
			name:     "the same three lines past the first paragraph",
			markdown: "Intro.\n\nBody.\n",
			find:     "Body.",
			with:     "---\ntitle: T\n---",
			want:     "Intro.\n\n---\n\n## title: T\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceOfOneParagraphStaysInline(t *testing.T) {
	t.Parallel()
	const document = "Intro.\n\nBody.\n\nAfter.\n"
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{name: "a bold run", markdown: document, find: "Body.", with: "**bold**", want: "Intro.\n\n**bold**\n\nAfter.\n"},
		{
			name:     "an escaped bullet marker",
			markdown: document,
			find:     "Body.",
			with:     "\\- not a bullet",
			want:     "Intro.\n\n\\- not a bullet\n\nAfter.\n",
		},
		{
			name:     "an escaped heading marker",
			markdown: document,
			find:     "Body.",
			with:     "\\# not a heading",
			want:     "Intro.\n\n\\# not a heading\n\nAfter.\n",
		},
		{name: "inline markup stays markup", markdown: "Body.\n", find: "Body.", with: "**bold** `code`", want: "**bold** `code`\n"},
		{name: "a soft break joins as a space", markdown: "Body.\n", find: "Body.", with: "one\ntwo", want: "one two\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesAWithThatRendersToNoText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, with string }{
		{name: "one space", with: " "},
		{name: "one tab", with: "\t"},
		{name: "one newline", with: "\n"},
		{name: "mixed whitespace", with: "  \t  "},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput("Body.\n")
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" {
				t.Fatalf("replace with %q = %v, want invalid with rather than a silent deletion", test.with, err)
			}
			t.Logf("refusal: %s", invalid.Reason)
			if !strings.Contains(invalid.Reason, "whitespace alone") {
				t.Fatalf("reason = %q, want it to name the whitespace", invalid.Reason)
			}
			if markdown, err := renderTree(tree); err != nil || markdown != "Body.\n" {
				t.Fatalf("the document reads %q (%v), want the matched text kept", markdown, err)
			}
		})
	}
}

func TestApplyOperationReplaceKeepsAHardBreakThatOpensNoBlock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, with string }{
		{name: "a hard break into plain text", with: "Body.  \ntwo"},
		{name: "a hard break into an ordered marker that is not one", with: "Body.  \n4. was a year"},
		{name: "a hard break into a zero-padded two", with: "Body.  \n02. was a year"},
		{name: "a hard break into a ten", with: "Body.  \n10. items"},
		{name: "a hard break into a zero-padded one", with: "Body.  \n01. item"},
		{name: "a hard break into a twice-padded paren", with: "Body.  \n001) x"},
		{name: "a hard break into the longest zero-padded one", with: "Body.  \n000000001. item"},
		{name: "a hard break into a zero run past the digit cap", with: "Body.  \n0000000001. items"},
		{name: "a hard break into marked text", with: "Body.  \n**- bold**"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput("Body.\n")
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			if len(next.Children) != 1 || next.Children[0].Type != "paragraph" {
				t.Fatalf("replace with %q wrote %v, want the one paragraph the markdown names", test.with, blockTypes(next))
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			reparsed, err := parseInput(markdown)
			if err != nil {
				t.Fatalf("canonical markdown %q does not parse back: %v", markdown, err)
			}
			if !reparsed.Equal(next) {
				t.Fatalf("canonical markdown %q reads back as a different document: the %q replacement changed the document's shape", markdown, test.with)
			}
			settled, err := renderTree(reparsed)
			if err != nil {
				t.Fatal(err)
			}
			again, err := parseInput(settled)
			if err != nil {
				t.Fatalf("settled markdown %q does not parse back: %v", settled, err)
			}
			if !again.Equal(reparsed) {
				t.Fatalf("markdown %q is not a fixed point: it reads back as a different document", settled)
			}
		})
	}
}

func TestApplyOperationReplaceWithNothingStillDeletesTheMatch(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Keep this.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "this", With: ""})
	if err != nil {
		t.Fatalf("empty replacement: %v", err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "Keep .\n" {
		t.Fatalf("empty replacement = %q, want %q", markdown, "Keep .\n")
	}
}

func blockTypes(tree *pmdoc.Node) []string {
	var types []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "text" {
			types = append(types, node.Type)
		}
		return true
	})
	return types
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationsUnresolvedQuoteErrorsNameTheQuoteNotThePackage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, find string
	}{
		{name: "quote matching two blocks", markdown: "Shared line.\n\nShared line.\n", find: "Shared line."},
		{name: "quote spanning two blocks", markdown: "## Alpha\n\nBody.\n", find: "Alpha Body."},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyOperations(tree, []model.EditOp{{Op: "replace", Find: test.find, With: "z"}})
			if err == nil {
				t.Fatalf("replace find=%q resolved, want a refusal", test.find)
			}
			message := err.Error()
			if strings.Contains(message, "pmdoc") {
				t.Errorf("error %q names the internal package", message)
			}
			if !strings.Contains(message, "operation 0") {
				t.Errorf("error %q does not name the operation index", message)
			}
			if !strings.Contains(message, test.find) {
				t.Errorf("error %q does not name the quote %q", message, test.find)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesHTMLThatOpensABlockWhereItLands(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ document, find, with string }{
		{document: "Intro.\n\nBody.\n", find: "Body.", with: "<div>x</div>"},
		{document: "Intro.\n\nBody.\n", find: "Body.", with: "<!-- note -->"},
		{document: "Intro.\n\nBody.\n", find: "Body.", with: "<br>"},
		{document: "- Body.\n", find: "Body.", with: "<div>x</div>"},
	} {
		t.Run(test.document+test.with, func(t *testing.T) {
			tree, err := parseInput(test.document)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" {
				t.Fatalf("replace = %v, want invalid with", err)
			}
			if !strings.Contains(invalid.Reason, "block HTML") {
				t.Fatalf("refusal = %q, want it to name the parser's reason", invalid.Reason)
			}
		})
	}
}

func TestApplyOperationReplaceKeepsHTMLThatOpensNoBlockWhereItLands(t *testing.T) {
	t.Parallel()
	const paragraph, cell, heading = "Intro.\n\nfoo Body. bar\n", "| h |\n| --- |\n| Body. |\n", "# Body.\n"
	for _, test := range []struct{ document, with, writes string }{
		{document: "Intro.\n\nBody.\n", with: "before <b>x</b> after"},
		{document: "Intro.\n\nBody.\n", with: `<span class="x">text</span>`},
		{document: "Intro.\n\nBody.\n", with: "<br>after"},
		{document: paragraph, with: "<div>x</div>"},
		{document: paragraph, with: "<br>"},
		{document: paragraph, with: "<br/>"},
		{document: paragraph, with: "<img src=x>"},
		{document: paragraph, with: `<img src="i.png" width="16">`},
		{document: paragraph, with: "<!-- c --> tail"},
		{document: paragraph, with: "<b>x</b>\n<div>y</div>"},
		{document: paragraph, with: "x  \n<div>y</div>", writes: "x\\\n    <div>y</div>"},
		{document: cell, with: "<ul><li>a</li><li>b</li></ul>"},
		{document: cell, with: "<br>"},
		{document: cell, with: "<img src=x>"},
		{document: cell, with: "<div>x</div>"},
		{document: cell, with: "<!-- c --> tail"},
		{document: heading, with: "<br>"},
		{document: heading, with: "<img src=x>"},
		{document: heading, with: "<div>x</div>"},
		{document: heading, with: "<!-- c --> tail"},
	} {
		t.Run(test.document+test.with, func(t *testing.T) {
			tree, err := parseInput(test.document)
			if err != nil {
				t.Fatal(err)
			}
			tree, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace: %v", err)
			}
			markdown, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			if test.writes != "" {
				if !strings.Contains(markdown, test.writes) {
					t.Fatalf("%q does not hold the HTML as the writer writes it, %q", markdown, test.writes)
				}
			} else if !strings.Contains(test.with, "\n") && !strings.Contains(markdown, test.with) {
				t.Fatalf("%q does not hold the HTML as written, %q", markdown, test.with)
			}
			back, err := parseInput(markdown)
			if err != nil {
				t.Fatalf("%q no longer parses: %v", markdown, err)
			}
			if again, err := renderTree(back); err != nil || again != markdown {
				t.Fatalf("%q reads back as %q (%v)", markdown, again, err)
			}
		})
	}
}

func TestApplyOperationsInsertKeepsAnIDADeleteEarlierInTheBatchFreed(t *testing.T) {
	t.Parallel()
	const id = "11111111-1111-4111-8111-111111111111"
	tree, err := parseInput("Before.\n\n:::ask{#" + id + "}\nQuestion?\n:::\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	batch, err := applyOperations(tree, []model.EditOp{
		{Op: "delete", Block: id},
		{Op: "insert", Markdown: ":::ask{#" + id + "}\nReworded?\n:::", After: "Before."},
	})
	if err != nil {
		t.Fatalf("delete then insert: %v", err)
	}
	carriers := 0
	for _, child := range batch.tree.Children {
		if child.ID() == id {
			carriers++
		}
	}
	if carriers != 1 {
		t.Fatalf("%d blocks carry %q, want the reinserted one", carriers, id)
	}
}

func TestApplyOperationReplaceWritesEveryParagraphOfItsWith(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ with, want string }{
		{with: "Keep this.\n\n    dropped code", want: "Intro.\n\nKeep this.\n\n```\ndropped code\n```\n"},
		{with: "one\n\n    code line\n\ntwo", want: "Intro.\n\none\n\n```\ncode line\n```\n\ntwo\n"},
		{with: "one\n\n    \u00a0\n\ntwo", want: "Intro.\n\none\n\n```\n\u00a0\n```\n\ntwo\n"},
		{with: "one\n\n    \f\n\ntwo", want: "Intro.\n\none\n\n```\n\f\n```\n\ntwo\n"},
	} {
		t.Run(test.with, func(t *testing.T) {
			tree, err := parseInput("Intro.\n\nBody.\n")
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceKeepsItsEdgeWhitespaceOnceOutsideTheMarks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ with, want string }{
		{with: " **x**", want: "foo  **x** bar"},
		{with: "**x** ", want: "foo **x**  bar"},
		{with: " `c` ", want: "foo  `c`  bar"},
		{with: " [l](https://x.test) ", want: "foo  [l](https://x.test)  bar"},
		{with: " <b>x</b>", want: "foo  <b>x</b> bar"},
		{with: " ![a](u)", want: "foo  ![a](u) bar"},
		{with: "\u00a0x", want: "foo \u00a0x bar"},
		{with: "x\u3000", want: "foo x\u3000 bar"},
		{with: "x\n\n", want: "foo x bar"},
		{with: "\n x", want: "foo  x bar"},
	} {
		t.Run(test.with, func(t *testing.T) {
			tree, err := parseInput("Intro.\n\nfoo Body. bar\n")
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := pmdoc.Render(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := "Intro.\n\n" + test.want + "\n"; markdown != want {
				t.Fatalf("replace with %q wrote %q, want %q", test.with, markdown, want)
			}
		})
	}
}

func TestApplyOperationReplaceRefusesAHardBreakInAHeadingOrTableCell(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		document string
		refused  bool
	}{
		{document: "# Body.\n", refused: true},
		{document: "| h |\n| --- |\n| Body. |\n", refused: true},
		{document: "| Body. |\n| --- |\n| v |\n", refused: true},
		{document: "Intro.\n\nBody.\n", refused: false},
		{document: "- Body.\n", refused: false},
		{document: "> Body.\n", refused: false},
	} {
		for _, with := range []string{"x  \ny", "x\\\ny", "`x\ny`", "<span\nclass=\"x\">y</span>"} {
			t.Run(test.document+with, func(t *testing.T) {
				tree, err := parseInput(test.document)
				if err != nil {
					t.Fatal(err)
				}
				_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: with})
				var invalid *ErrInvalidOp
				refused := errors.As(err, &invalid) && invalid.Field == "with"
				if refused != test.refused || (!refused && err != nil) {
					t.Fatalf("replace = %v, want refused %v", err, test.refused)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationRefusesCodeWithAPipeAfterABackslashInATableCell(t *testing.T) {
	t.Parallel()
	const table = "| Cmd | Note |\n| --- | --- |\n| run | x |\n"
	replace := func(find, with string) model.EditOp { return model.EditOp{Op: "replace", Find: find, With: with} }
	for _, test := range []struct {
		name, document      string
		browser             bool
		op                  model.EditOp
		field, says, stored string
	}{
		{name: "code holding a backslash before a pipe replaced into a body cell", document: table, op: replace("x", "`git log \\| wc -l`"),
			field: "with", says: `holds code in row 1, column 1 (under the header "Note") whose text has a | right after a backslash, "git log \| wc -l"`},
		{name: "code holding a backslash before a pipe replaced into a header cell", document: table, op: replace("Note", "`a\\|b`"),
			field: "with", says: `holds code in row 0, column 1 (the header row)`},
		{name: "a delete that leaves code holding a backslash before a pipe", document: "| Cmd |\n| --- |\n| `a\\\\\\|b` |\n", op: model.EditOp{Op: "delete", Find: "a\\"},
			field: "find", says: `holds code in row 1, column 0 (under the header "Cmd") whose text has a | right after a backslash, "\|b"`},
		{name: "code holding a pipe", document: table, op: replace("x", "`a|b`"), stored: "| run | `a\\|b` |"},
		{name: "code holding a pipe after two backslashes", document: table, op: replace("x", "`a\\\\|b`"), stored: "| run | `a\\\\\\|b` |"},
		{name: "text holding a backslash before a pipe", document: table, op: replace("x", "a\\\\\\|b"), stored: "| run | a\\\\\\|b |"},
		{name: "a replace beside code a browser edit left", document: table, browser: true, op: replace("x", "y"), stored: "| `a\\`\\|`b` | y |"},
		{name: "the rewrite of code a browser edit left", document: table, browser: true, op: replace("a\\|b", "`a|b`"), stored: "| `a\\|b` | x |"},
		{name: "a code pipe replaced in beside code a browser edit left", document: table, browser: true, op: replace("x", "`a\\|b`"),
			field: "with", says: `holds code in row 1, column 1 (under the header "Note") whose text has a | right after a backslash, "a\|b"`},
		{name: "a delete that leaves a code pipe beside code a browser edit left", document: "| Cmd | Note |\n| --- | --- |\n| run | `c\\\\\\|d` |\n", browser: true,
			op: model.EditOp{Op: "delete", Find: "c\\"}, field: "find", says: `holds code in row 1, column 1 (under the header "Note") whose text has a | right after a backslash, "\|d"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.document)
			if err != nil {
				t.Fatal(err)
			}
			if test.browser {
				tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "a\\|b", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}}
			}
			out, err := applyAlone(tree, test.op)
			if test.field == "" {
				if err != nil {
					t.Fatalf("%s = %v, want it stored", test.op.Op, err)
				}
				markdown, err := renderTree(out)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(markdown, test.stored+"\n") {
					t.Fatalf("%s stored %q, want the line %q", test.op.Op, markdown, test.stored)
				}
				return
			}
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != test.field {
				t.Fatalf("%s = %v, want an invalid op on %s", test.op.Op, err, test.field)
			}
			for _, says := range []string{fmt.Sprintf("table %q %s", tree.Children[0].ID(), test.says), "drop the backslash before the |, or end the code before the | and write the | as text"} {
				if !strings.Contains(invalid.Reason, says) {
					t.Errorf("%s refused with %q, want it to say %q", test.op.Op, invalid.Reason, says)
				}
			}
		})
	}
}

func TestSettlementVersionsCodeWithAPipeAfterABackslashInATableCellWithThePipeAfterTheCode(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, code, row string }{
		{"one backslash", "a\\|b", "| run | `a\\`\\|`b` |"},
		{"a grep alternation's code", "grep -n 'one\\|two' notes.txt", "| run | `grep -n 'one\\`\\|`two' notes.txt` |"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "| Cmd | Count |\n| --- | --- |\n| run | n |\n")
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Children[1].Children[1].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: test.code, Marks: []pmdoc.Mark{{Type: "inlineCode"}}}}
				return tree
			})
			settleCurrentGeneration(t, service, artifactID)
			markdown, _ := latestVersionOf(t, service.store, artifactID)
			if want := "| Cmd | Count |\n| --- | --- |\n" + test.row + "\n"; markdown != want {
				t.Fatalf("the settled version is %q, want %q", markdown, want)
			}
			back, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			for index, row := range back.Children[0].Children {
				if len(row.Children) != 2 {
					t.Fatalf("the version reads back with row %d holding %d cells, want 2", index, len(row.Children))
				}
			}
			if got := pmdoc.TextContent(back.Children[0].Children[1].Children[1]); got != test.code {
				t.Fatalf("the version's cell reads back holding %q, want %q", got, test.code)
			}
		})
	}
}

func TestApplyOperationReplaceDropsWhitespaceAtATextblocksEdges(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ document, with, want string }{
		{document: "Intro.\n\nBody.\n", with: "   x", want: "Intro.\n\nx\n"},
		{document: "Intro.\n\nBody.\n", with: "x   ", want: "Intro.\n\nx\n"},
		{document: "x[^1]\n\n[^1]: Body.\n", with: "   x", want: "x[^1]\n\n[^1]: x\n"},
		{document: "Intro.\n\nBody. tail\n", with: "  x ", want: "Intro.\n\nx  tail\n"},
		{document: "Intro.\n\nhead Body.\n", with: " x  ", want: "Intro.\n\nhead  x\n"},
	} {
		t.Run(test.document+test.with, func(t *testing.T) {
			tree, err := parseInput(test.document)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := pmdoc.Render(out)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q wrote %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceKeepsAHardBreakAfterATrailingBackslash(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\nBody.\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree, err = applyAlone(tree, model.EditOp{
		Op: "replace", Find: "Body.", With: "Ends in a backslash \\\\  \nnext line",
	})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	var kinds []string
	for _, child := range back.Children[1].Children {
		kinds = append(kinds, child.Type)
	}
	if strings.Join(kinds, ",") != "text,hardbreak,text" {
		t.Fatalf("the rewritten paragraph is %v, rendered %q", kinds, markdown)
	}
}

func TestADocumentEndingInABackslashRendersAsItWasStored(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	const stored = `The path is C:\` + "\n"
	seedServiceText(t, service, artifactID, stored)

	markdown, err := renderTree(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatal(err)
	}
	if markdown != stored {
		t.Fatalf("the document renders %q, where it is stored as %q", markdown, stored)
	}
}

func TestApplyOperationReplaceKeepsALinkWhoseTextHasABracket(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree, err = applyAlone(tree, model.EditOp{
		Op: "replace", Find: "Body.", With: `[a\]b](https://x.test)`,
	})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	first := back.Children[1].Children[0]
	if first.Text != `a]b` || len(first.Marks) != 1 || first.Marks[0].Type != "link" {
		t.Fatalf("the link is gone: %q (%#v)", markdown, first)
	}
}

func TestApplyOperationReplaceKeepsAMarkAroundTextEndingInABackslash(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: `**a\\** tail`})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	first := back.Children[1].Children[0]
	if len(first.Marks) != 1 || first.Marks[0].Type != "strong" {
		t.Fatalf("the bold is gone: %q (%#v)", markdown, first)
	}
}

func TestReplacePlusInsertKeepsTheParagraphsBlockID(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\nBody.\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	before := blockIDOfText(t, tree, "Body.")

	batch, err := applyOperations(tree, []model.EditOp{
		{Op: "replace", Find: "Body.", With: "Body text."},
		{Op: "insert", Markdown: "## New", Before: "Body text."},
	})
	if err != nil {
		t.Fatalf("replace then insert: %v", err)
	}
	tree = batch.tree
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "Intro.\n\n## New\n\nBody text.\n\nAfter.\n" {
		t.Fatalf("markdown = %q", markdown)
	}
	if after := blockIDOfText(t, tree, "Body text."); after != before {
		t.Fatalf("block id = %q, want the paragraph's own %q", after, before)
	}
}

func blockIDOfText(t *testing.T, tree *pmdoc.Node, text string) string {
	t.Helper()
	r, err := pmdoc.FindQuote(tree, text, nil)
	if err != nil {
		t.Fatalf("find %q: %v", text, err)
	}
	id, err := pmdoc.BlockIDForRange(tree, r)
	if err != nil {
		t.Fatalf("block id for %q: %v", text, err)
	}
	if id == "" {
		t.Fatalf("the block holding %q has no id", text)
	}
	return id
}

func TestApplyOperationReplaceKeepsOneHeadingMarkerOnARename(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("## New since we talked (2026-09-24)\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{
		Op:   "replace",
		Find: "## New since we talked (2026-09-24)",
		With: "## New since we talked (2026-09-24) - SUPERSEDED, kept as record",
	})
	if err != nil {
		t.Fatalf("rename heading: %v", err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	const want = "## New since we talked (2026-09-24) - SUPERSEDED, kept as record\n\nBody.\n"
	if markdown != want {
		t.Fatalf("renamed heading = %q, want %q", markdown, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesAWithThatRepeatsTheBlocksOwnMarker(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, find, with, escaped string
	}{
		{name: "heading marker find never carried", markdown: "## Design\n", find: "Design", with: "## Design notes", escaped: "## \\## Design notes\n"},
		{name: "a heading marker on a heading whose find carried none", markdown: "## Design\n", find: "Design", with: "# Design", escaped: "## \\# Design\n"},
		{name: "ordered marker on an ordered item", markdown: "1. Launcher contract\n", find: "Launcher contract", with: "1. Launcher contract, ruled", escaped: "1. 1\\. Launcher contract, ruled\n"},
		{name: "prose that merely looks like an ordered marker", markdown: "1. Launcher contract\n", find: "Launcher contract", with: "1999. was a year", escaped: "1. 1999\\. was a year\n"},
		{name: "bullet marker on a bullet item", markdown: "- Retracted\n", find: "Retracted", with: "- Retracted later", escaped: "- \\- Retracted later\n"},
		{name: "an indented bullet marker on a bullet item", markdown: "- Retracted\n", find: "Retracted", with: "   - Retracted later", escaped: "- \\- Retracted later\n"},
		{name: "a tab inside the marker", markdown: "- Retracted\n", find: "Retracted", with: "+\t3 degrees", escaped: "- \\+\t3 degrees\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" {
				t.Fatalf("replace with %q = %v, want invalid with", test.with, err)
			}
			t.Logf("refusal: %s", invalid.Reason)
			if !strings.Contains(invalid.Reason, "omit the marker") {
				t.Fatalf("reason = %q, want the omit-the-marker guidance", invalid.Reason)
			}
			if !strings.Contains(invalid.Reason, "write the block's new text on the first line and the new blocks on the lines under it") {
				t.Fatalf("reason = %q, want it to name the first line as the block's own text", invalid.Reason)
			}
			suggestion := backtickedSuggestion(t, invalid.Reason)
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: suggestion})
			if err != nil {
				t.Fatalf("the suggested escape %q was refused: %v", suggestion, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.escaped {
				t.Fatalf("the suggested escape %q rendered %q, want %q", suggestion, markdown, test.escaped)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceOverAListItemsWholeText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, find, with, want, refusal string }{
		{
			name:     "a list opening with the item's own marker",
			markdown: "- a\n- b\n",
			find:     "a",
			with:     "- p\n- q",
			refusal:  "write the block's new text on the first line and the new blocks on the lines under it",
		},
		{
			name:     "the item's new text on the first line and the list under it",
			markdown: "- a\n- b\n",
			find:     "a",
			with:     "p\n- q",
			want:     "- p\n  - q\n- b\n",
		},
		{
			name:     "a find that selects the item by its marker",
			markdown: "- a\n- b\n",
			find:     "- a",
			with:     "- p\n- q",
			want:     "- p\n  - q\n- b\n",
		},
		{
			name:     "a task box, the item's text and a list under it",
			markdown: "- [ ] todo\n",
			find:     "todo",
			with:     "[x] done\n\n- a",
			want:     "- [x] done\n  - a\n",
		},
		{
			name:     "whitespace alone",
			markdown: "- a\n- b\n",
			find:     "a",
			with:     "   ",
			refusal:  "whitespace alone",
		},
		{
			name:     "an empty with deletes the item's text",
			markdown: "- a\n- b\n",
			find:     "a",
			with:     "",
			want:     "- \n- b\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if test.refusal != "" {
				var invalid *ErrInvalidOp
				if !errors.As(err, &invalid) || invalid.Field != "with" {
					t.Fatalf("replace with %q = %v, want invalid with", test.with, err)
				}
				t.Logf("refusal: %s", invalid.Reason)
				if !strings.Contains(invalid.Reason, test.refusal) {
					t.Fatalf("reason = %q, want it to say %q", invalid.Reason, test.refusal)
				}
				if markdown, err := renderTree(tree); err != nil || markdown != test.markdown {
					t.Fatalf("the document reads %q (%v), want it unchanged", markdown, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceWritesTheMarkersThatItsFindNamesOnce(t *testing.T) {
	t.Parallel()
	const before, after = "Before [x](u) end.", "After [x](u) end."
	for _, test := range []struct{ name, markdown, find, with, want, refusal string }{
		{name: "an ordered item in a bullet item", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after, want: "- 23. " + after + "\n"},
		{name: "a bullet item in a bullet item", markdown: "- - " + before + "\n", find: "- - " + before, with: "- - " + after, want: "- - " + after + "\n"},
		{name: "a quote", markdown: "> " + before + "\n", find: "> " + before, with: "> " + after, want: "> " + after + "\n"},
		{name: "a quote in a bullet item", markdown: "- > " + before + "\n", find: "- > " + before, with: "- > " + after, want: "- > " + after + "\n"},
		{name: "a quote in a quote", markdown: "> > " + before + "\n", find: "> > " + before, with: "> > " + after, want: "> > " + after + "\n"},
		{name: "three markers", markdown: "> - 1. " + before + "\n", find: "> - 1. " + before, with: "> - 1. " + after, want: "> - 1. " + after + "\n"},
		{name: "one bullet item", markdown: "- " + before + "\n", find: "- " + before, with: "- " + after, want: "- " + after + "\n"},
		{name: "a find with bold", markdown: "- 23. Before **it** end.\n", find: "- 23. Before **it** end.", with: "- 23. After **it** end.", want: "- 23. After **it** end.\n"},
		{name: "a find with bold beside a link", markdown: "- 23. **Before** [x](u) end.\n", find: "- 23. **Before** [x](u) end.", with: "- 23. **After** [x](u) end.", want: "- 23. **After** [x](u) end.\n"},
		{name: "a find with a character reference", markdown: "- 23. Before & end.\n", find: "- 23. Before &amp; end.", with: "- 23. After &amp; end.", want: "- 23. After & end.\n"},
		{name: "a find of the item's first words", markdown: "- 23. " + before + "\n", find: "- 23. Before [x](u)", with: "- 23. After [x](u)", want: "- 23. " + after + "\n"},
		{name: "an indented find", markdown: "- a\n  - 23. " + before + "\n", find: "      - 23. " + before, with: "      - 23. " + after, refusal: "not found"},
		{name: "an indented find of two bullets", markdown: "- - " + before + "\n", find: "      - - " + before, with: "      - - " + after, want: "- - " + after + "\n"},
		{name: "a find with no link", markdown: "- 23. Before\n", find: "- 23. Before", with: "- 23. After", refusal: "not found"},

		{name: "a new number in with", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 24. " + after, want: "- 23. " + after + "\n"},
		{name: "a number that the item does not have", markdown: "- 23. " + before + "\n", find: "- 7. " + before, with: "- 7. " + after, want: "- 23. " + after + "\n"},
		{name: "the other characters of the same markers", markdown: "- 23. " + before + "\n", find: "* 23) " + before, with: "+ 23) " + after, want: "- 23. " + after + "\n"},

		{name: "a task box", markdown: "- - [ ] " + before + "\n", find: "- - [ ] " + before, with: "- - [x] " + after, want: "- - [x] " + after + "\n"},
		{name: "a task without its box", markdown: "- - [ ] " + before + "\n", find: "- - " + before, with: "- - " + after, want: "- - [ ] " + after + "\n"},
		{name: "a task in a quote", markdown: "> - [x] " + before + "\n", find: "> - [x] " + before, with: "> - [ ] " + after, want: "> - [ ] " + after + "\n"},
		{name: "a task box with no text", markdown: "- - [ ] " + before + "\n", find: "- - [ ] " + before, with: "- - [x] ", refusal: "no text after it"},

		{name: "a heading in a bullet item", markdown: "- ## " + before + "\n", find: "- ## " + before, with: "- ## " + after, want: "- ## " + after + "\n"},
		{name: "a new heading level in a bullet item", markdown: "- ## " + before + "\n", find: "- ## " + before, with: "- ### " + after, want: "- ### " + after + "\n"},
		{name: "a heading in a quote", markdown: "> ## " + before + "\n", find: "> ## " + before, with: "> ## " + after, want: "> ## " + after + "\n"},

		{name: "the outer marker alone", markdown: "- 23. " + before + "\n", find: "- " + before, with: "- " + after, want: "- 23. " + after + "\n"},
		{name: "the inner marker alone", markdown: "- > " + before + "\n", find: "> " + before, with: "> " + after, want: "- > " + after + "\n"},
		{name: "a with that has the item's own marker too", markdown: "- 23. " + before + "\n", find: "- " + before, with: "- 23. " + after, refusal: "omit the marker"},
		{name: "a with that has the item's own marker after two others", markdown: "- > - " + before + "\n", find: "- > " + before, with: "- > - " + after, refusal: "omit the marker"},
		{name: "a with that puts a list in the item", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. - " + after, want: "- 23. - " + after + "\n"},

		{name: "a quote marker that the item does not stand in", markdown: "- " + before + "\n", find: "- > " + before, with: "- > " + after, want: "- > " + after + "\n"},
		{name: "a second bullet that the item does not stand in", markdown: "- " + before + "\n", find: "- - " + before, with: "- - " + after, want: "- - " + after + "\n"},
		{name: "a number that a bullet item does not have", markdown: "- " + before + "\n", find: "1. " + before, with: "1. " + after, want: "- 1. " + after + "\n"},
		{name: "a marker on a paragraph that has none", markdown: before + "\n", find: "- " + before, with: "- " + after, want: "- " + after + "\n"},
		{name: "the bullet of an item's second paragraph", markdown: "- First\n\n  " + before + "\n", find: "- " + before, with: "- " + after, want: "- First\n\n  - " + after + "\n"},
		{name: "a second marker that is the item's own text", markdown: "- - \\- Before\n", find: "- - Before", with: "- - After", want: "- - - After\n"},

		{name: "a with that leaves the number out", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- " + after, want: "- 23. - " + after + "\n"},
		{name: "a with that has a quote for the number", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- > " + after, want: "- 23. - > " + after + "\n"},
		{name: "a with that has the number alone", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "23. " + after, refusal: "omit the marker"},
		{name: "a with that has no marker", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: after, want: "- 23. " + after + "\n"},
		{name: "a find that names no marker", markdown: "- 23. " + before + "\n", find: before, with: "- 23. " + after, want: "- 23. - 23. " + after + "\n"},
		{name: "markers and no text", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. ", refusal: "no text after it"},

		{name: "a line feed at the end", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n\n", want: "- 23. " + after + "\n"},
		{name: "a carriage return and a line feed at the end", markdown: "> " + before + "\n", find: "> " + before, with: "> " + after + "\r\n", want: "> " + after + "\n"},
		{name: "one line for two lines of a quote", markdown: "> Before [x](u)\n> end.\n", find: "> Before [x](u)\n> end.", with: "> " + after, want: "> " + after + "\n"},
		{name: "the list under the item", markdown: "- 23. " + before + "\n      - Under.\n", find: "- 23. " + before, with: "- 23. " + after, want: "- 23. " + after + "\n      - Under.\n"},

		{name: "a second line", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. After [x](u)\n      end.", want: "- 23. - 23. " + after + "\n"},
		{name: "a second line of a quote", markdown: "- > " + before + "\n", find: "- > " + before, with: "- > After [x](u)\n  > end.", want: "- > - > " + after + "\n"},
		{name: "a second line of a quote without its marker", markdown: "> " + before + "\n", find: "> " + before, with: "> After [x](u)\nend.", want: "> > " + after + "\n"},
		{name: "two lines for two lines of a quote", markdown: "> Before [x](u)\n> end.\n", find: "> Before [x](u)\n> end.", with: "> After [x](u)\n> end.", want: "> > " + after + "\n"},
		{name: "a carriage return", markdown: "> " + before + "\n", find: "> " + before, with: "> After [x](u)\r> end.", want: "> > " + after + "\n"},
		{name: "a second paragraph", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n\n      Second.", want: "- 23. - 23. " + after + "\n\n            Second.\n"},
		{name: "a second paragraph of a quote", markdown: "> " + before + "\n", find: "> " + before, with: "> " + after + "\n>\n> Second.", want: "> > " + after + "\n> >\n> > Second.\n"},
		{name: "a list under the item's text", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n      - Under.", want: "- 23. - 23. " + after + "\n            - Under.\n"},
		{name: "a second item of the inner list", markdown: "- - " + before + "\n", find: "- - " + before, with: "- - " + after + "\n  - Next.", want: "- - - " + after + "\n      - Next.\n"},
		{name: "a second item of the outer list", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n- 24. Next.", want: "- 23. - 23. " + after + "\n      - 24. Next.\n"},
		{name: "the next number of the inner list", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n  24. Next.", want: "- 23. - 23. " + after + "\n        24. Next.\n"},
		{name: "an underline below a quote", markdown: "> " + before + "\n", find: "> " + before, with: "> " + after + "\n===", want: "> > " + after + " ===\n"},
		{name: "an underline below an item", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + after + "\n===", want: "- 23. - 23. " + after + " ===\n"},
		{name: "a task box and a second line", markdown: "- - [ ] " + before + "\n", find: "- - [ ] " + before, with: "- - [x] After [x](u)\n    end.", refusal: "reads back otherwise"},
		{name: "the next item after one marker", markdown: "1. " + before + "\n", find: "1. " + before, with: "1. " + after + "\n2. Next.", want: "1. " + after + " 2. Next.\n"},
		{name: "a list under one numbered item", markdown: "23. " + before + "\n", find: "23. " + before, with: "23. " + after + "\n    - Under.", want: "23. " + after + " - Under.\n"},

		{name: "two markers before a rule", markdown: "- - " + before + "\n", find: "- - " + before, with: "- - ***", want: "- - ***\n"},
		{name: "a tab behind the marker", markdown: "> " + before + "\n", find: "> " + before, with: "> \t" + after, want: "> > " + after + "\n"},
		{name: "a byte order mark", markdown: "> " + before + "\n", find: "> " + before, with: "\ufeff> " + after, want: "> \ufeff> " + after + "\n"},
		{name: "more markers than a document may nest", markdown: "- 23. " + before + "\n", find: "- 23. " + before, with: "- 23. " + strings.Repeat("- ", 49) + after, refusal: "line 1 opens a block inside 100 blocks"},
		{name: "a box that the item does not have", markdown: "- [ ] " + before + "\n", find: "- [x] " + before, with: "- " + after, refusal: "omit the marker"},
		{name: "the second paragraph of a quote", markdown: "> First.\n>\n> " + before + "\n", find: "> " + before, with: "> " + after, want: "> First.\n>\n> " + after + "\n"},

		{name: "a find that starts inside the item's text", markdown: "- Some " + before + "\n", find: "- " + before, with: "- " + after, want: "- Some\n  - " + after + "\n"},
		{name: "a find that starts inside a quote's text", markdown: "> Some " + before + "\n", find: "> " + before, with: "> " + after, want: "> Some\n>\n> > " + after + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if test.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), test.refusal) {
					t.Fatalf("replace of %q with %q = %v, want a refusal that says %q", test.find, test.with, err, test.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("replace of %q with %q: %v", test.find, test.with, err)
			}
			if markdown, err := renderTree(next); err != nil || markdown != test.want {
				t.Fatalf("replace of %q with %q = %q (%v), want %q", test.find, test.with, markdown, err, test.want)
			}
		})
	}
}

func TestASuggestionWritesTheMarkersThatItsQuoteNamesOnce(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	const before, after = "Before [x](u) end.", "After [x](u) end."
	for _, test := range []struct{ name, markdown, quote, with, stored, want, refusal string }{
		{name: "one bullet item", markdown: "- " + before + "\n", quote: "- " + before, with: "- " + after, stored: after, want: "- " + after + "\n"},
		{name: "a new number in the new text", markdown: "23. " + before + "\n", quote: "23. " + before, with: "24. " + after, stored: after, want: "23. " + after + "\n"},
		{name: "an ordered item in a bullet item", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. " + after, stored: after, want: "- 23. " + after + "\n"},
		{name: "a quote", markdown: "> " + before + "\n", quote: "> " + before, with: "> " + after, stored: after, want: "> " + after + "\n"},
		{name: "a quote in a bullet item", markdown: "- > " + before + "\n", quote: "- > " + before, with: "- > " + after, stored: after, want: "- > " + after + "\n"},
		{name: "a second paragraph of a quote", markdown: "> " + before + "\n", quote: "> " + before, with: "> " + after + "\n>\n> Second.", stored: "> " + after + "\n>\n> Second.", want: "> > " + after + "\n> >\n> > Second.\n"},
		{name: "a list under the item's text", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. " + after + "\n      - Under.", stored: "- 23. " + after + "\n      - Under.", want: "- 23. - 23. " + after + "\n            - Under.\n"},
		{name: "the next number of the inner list", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. " + after + "\n  24. Next.", stored: "- 23. " + after + "\n  24. Next.", want: "- 23. - 23. " + after + "\n        24. Next.\n"},
		{name: "the next item of the outer list", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. " + after + "\n- 24. Next.", stored: "- 23. " + after + "\n- 24. Next.", want: "- 23. - 23. " + after + "\n      - 24. Next.\n"},
		{name: "the next item after one marker", markdown: "1. " + before + "\n", quote: "1. " + before, with: "1. " + after + "\n2. Next.", stored: "1. " + after + "\n2. Next.", want: "1. 1. " + after + "\n   2. Next.\n"},
		{name: "a second paragraph of one numbered item", markdown: "10. " + before + "\n", quote: "10. " + before, with: "10. " + after + "\n\n    Second.", stored: "10. " + after + "\n\n    Second.", want: "10. 10. " + after + "\n\n        Second.\n"},
		{name: "a table in one numbered item", markdown: "10. " + before + "\n", quote: "10. " + before, with: "10. " + after + "\n\n    | a | b |\n    | --- | --- |\n    | c | d |", stored: "10. " + after + "\n\n    | a | b |\n    | --- | --- |\n    | c | d |", want: "10. 10. " + after + "\n\n        | a | b |\n        | --- | --- |\n        | c | d |\n"},
		{name: "a code fence in one numbered item", markdown: "10. " + before + "\n", quote: "10. " + before, with: "10. " + after + "\n\n    ```\n    code\n    ```", stored: "10. " + after + "\n\n    ```\n    code\n    ```", want: "10. 10. " + after + "\n\n        ```\n        code\n        ```\n"},
		{name: "a list under one numbered item", markdown: "23. " + before + "\n", quote: "23. " + before, with: "23. " + after + "\n    - Under.", stored: "23. " + after + "\n    - Under.", want: "23. 23. " + after + "\n        - Under.\n"},
		{name: "an underline below a quote", markdown: "> " + before + "\n", quote: "> " + before, with: "> " + after + "\n===", stored: "> " + after + "\n===", want: "> > " + after + " ===\n"},
		{name: "an underline below an item", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. " + after + "\n===", stored: "- 23. " + after + "\n===", want: "- 23. - 23. " + after + " ===\n"},
		{name: "a line feed at the end", markdown: "- " + before + "\n", quote: "- " + before, with: "- " + after + "\n", stored: after, want: "- " + after + "\n"},
		{name: "a tab behind the marker", markdown: "> " + before + "\n", quote: "> " + before, with: "> \t" + after, stored: "> \t" + after, want: "> > " + after + "\n"},
		{name: "a byte order mark", markdown: "> " + before + "\n", quote: "> " + before, with: "\ufeff> " + after, stored: "\ufeff> " + after, want: "> \ufeff> " + after + "\n"},
		{name: "a marker before a rule", markdown: "- " + before + "\n", quote: "- " + before, with: "- ***", stored: "***", want: "- ***\n"},
		{name: "two markers before a rule", markdown: "- - " + before + "\n", quote: "- - " + before, with: "- - ***", stored: "***", want: "- - ***\n"},
		{name: "a quote that is a rule", markdown: "- \\- - -\n", quote: "- - -", with: "- After", stored: "- After", want: "- - After\n"},
		{name: "the item's number alone", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "23. " + after, stored: "23. " + after, want: "- 23. 23. " + after + "\n"},
		{name: "a task with its box", markdown: "- [ ] " + before + "\n", quote: "- [ ] " + before, with: "- [ ] " + after, stored: after, want: "- [ ] " + after + "\n"},
		{name: "a ticked task in a quote", markdown: "> - [x] " + before + "\n", quote: "> - [x] " + before, with: "> - [x] " + after, stored: after, want: "> - [x] " + after + "\n"},
		{name: "a task without its box", markdown: "- [ ] " + before + "\n", quote: "- " + before, with: "- " + after, stored: after, want: "- [ ] " + after + "\n"},
		{name: "a task's box without its marker", markdown: "- [ ] " + before + "\n", quote: "- [ ] " + before, with: "[ ] " + after, stored: "[ ] " + after, want: "- [ ] [ ] " + after + "\n"},
		{name: "a new level of a heading in a bullet item", markdown: "- ## " + before + "\n", quote: "- ## " + before, with: "- ### " + after, stored: "### " + after, want: "- ### " + after + "\n"},

		{name: "a new level of a heading", markdown: "## " + before + "\n", quote: "## " + before, with: "### " + after, stored: "### " + after, want: "### " + after + "\n"},
		{name: "a list for a paragraph", markdown: before + "\n", quote: before, with: "- " + after, stored: "- " + after, want: "- " + after + "\n"},
		{name: "a number for a bullet", markdown: "- " + before + "\n", quote: "- " + before, with: "1. " + after, stored: "1. " + after, want: "- 1. " + after + "\n"},
		{name: "a list in an item whose marker the quote does not name", markdown: "- " + before + "\n", quote: before, with: "- " + after, stored: "- " + after, want: "- - " + after + "\n"},
		{name: "a marker that is the item's own text", markdown: "- \\- Before\n", quote: "- Before", with: "- After", stored: "- After", want: "- - After\n"},
		{name: "two items", markdown: "- " + before + "\n- Second.\n", quote: "- " + before + "\n- Second.", with: "- " + after + "\n- Third.", stored: "- " + after + "\n- Third.", want: "- " + after + "\n- Third.\n"},
		{name: "a quote marker and no text", markdown: "> " + before + "\n", quote: "> " + before, with: ">", stored: ">", want: "> > \n"},

		{name: "the item's own marker after the named one", markdown: "- 23. " + before + "\n", quote: "- " + before, with: "- 23. " + after, refusal: "replace_with begins with a marker of the same kind"},
		{name: "markers and no text", markdown: "- 23. " + before + "\n", quote: "- 23. " + before, with: "- 23. ", refusal: "no text after it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newOnePlaceText(t, service, test.markdown)
			_, previewed, _, previewErr := service.PreviewSuggestion(t.Context(), d.artifactID, test.quote, test.with, nil)
			mark := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice, ReplaceWith: test.with}
			anchored, err := joinedMarkQuote(service, d.artifactID, mark, test.quote, nil)
			if test.refusal != "" {
				if previewErr == nil || !strings.Contains(previewErr.Error(), test.refusal) {
					t.Errorf("the preview of %q for %q answered %v, want a refusal that says %q", test.with, test.quote, previewErr, test.refusal)
				}
				if err == nil || !strings.Contains(err.Error(), test.refusal) {
					t.Errorf("the suggestion of %q for %q answered %v, want a refusal that says %q", test.with, test.quote, err, test.refusal)
				}
				if _, _, marked := pmdoc.FindMark(liveTree(t, service, d.artifactID), string(MarkSuggestion), mark.ID); marked {
					t.Error("the refused suggestion left its mark in the document")
				}
				return
			}
			if previewErr != nil || previewed != test.want {
				t.Errorf("the preview of %q for %q = %q (%v), want %q", test.with, test.quote, previewed, previewErr, test.want)
			}
			if err != nil || anchored.ReplaceWith != test.stored {
				t.Fatalf("the suggestion of %q for %q stores %q (%v), want %q", test.with, test.quote, anchored.ReplaceWith, err, test.stored)
			}
			if err := joinedAcceptSuggestion(service, d.artifactID, mark.ID, anchored.ReplaceWith, bob); err != nil {
				t.Fatalf("accept %q for %q: %v", anchored.ReplaceWith, test.quote, err)
			}
			if accepted, err := service.Text(t.Context(), d.artifactID); err != nil || accepted != test.want {
				t.Errorf("the accept of %q for %q left %q (%v), want %q", test.with, test.quote, accepted, err, test.want)
			}
		})
	}
}

func TestASuggestionThatCannotBeAcceptedIsStoredAsItWasSent(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	const before, after = "Before [x](u) end.", "After [x](u) end."
	for _, test := range []struct{ name, quote, with, refusal string }{
		{name: "a task box that it changes", quote: "- [ ] " + before, with: "- [x] " + after, refusal: "a task item reads back as a plain list item"},
		{name: "two tasks", quote: "- [ ] " + before, with: "- [ ] " + after + "\n- [ ] Next.", refusal: "a task item reads back as a plain list item"},
		{name: "more markers than a document may nest", quote: "- 23. " + before, with: "- 23. " + strings.Repeat("- ", 49) + after, refusal: "line 1 opens a block inside 100 blocks"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newOnePlaceText(t, service, test.quote+"\n")
			if _, previewed, _, err := service.PreviewSuggestion(t.Context(), d.artifactID, test.quote, test.with, nil); !IsProposalRefusal(err) || !strings.Contains(err.Error(), test.refusal) {
				t.Errorf("the preview of %q = %q (%v), want a refusal that says %q", test.with, previewed, err, test.refusal)
			}
			mark := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice, ReplaceWith: test.with}
			anchored, err := joinedMarkQuote(service, d.artifactID, mark, test.quote, nil)
			if err != nil || anchored.ReplaceWith != test.with {
				t.Fatalf("the suggestion of %q stores %q (%v), want it as it was sent", test.with, anchored.ReplaceWith, err)
			}
			if err := joinedAcceptSuggestion(service, d.artifactID, mark.ID, anchored.ReplaceWith, bob); !IsProposalRefusal(err) || !strings.Contains(err.Error(), test.refusal) {
				t.Errorf("the accept of %q answered %v, want a refusal that says %q", test.with, err, test.refusal)
			}
		})
	}
}

func TestAHorizontalRuleInPlaceOfAnItemsTextKeepsItsMarks(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	for _, holder := range []struct {
		markers       string
		bullet, tasks bool
	}{{markers: "- ", bullet: true}, {markers: "- - ", bullet: true}, {markers: "- 23. "}, {markers: "- [ ] ", bullet: true, tasks: true}} {
		for _, rule := range []string{"- - -", "* * *", "- ---", "---", "_ _ _"} {
			for _, with := range []string{rule, rule + "  "} {
				t.Run(fmt.Sprintf("%q over %q", with, holder.markers), func(t *testing.T) {
					quote, want := holder.markers+"Before [x](u) end.", holder.markers+"***\n"
					requireAnswer := func(what, got string, err error, refused bool) {
						t.Helper()
						if refused && (err == nil || !strings.Contains(err.Error(), "reads back")) {
							t.Errorf("%s = %q (%v), want a refusal that says how it reads back", what, got, err)
						} else if !refused && (err != nil || got != want) {
							t.Errorf("%s = %q (%v), want %q", what, got, err, want)
						}
					}
					tree, err := parseInput(quote + "\n")
					if err != nil {
						t.Fatal(err)
					}
					edited := ""
					next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: quote, With: with})
					if err == nil {
						edited, err = renderTree(next)
					}
					requireAnswer("the replace", edited, err, holder.tasks || holder.bullet && (rule == "- - -" || rule == "* * *"))

					d := newOnePlaceText(t, service, quote+"\n")
					_, previewed, _, err := service.PreviewSuggestion(t.Context(), d.artifactID, quote, with, nil)
					requireAnswer("the preview", previewed, err, holder.tasks)
					mark := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice, ReplaceWith: with}
					anchored, err := joinedMarkQuote(service, d.artifactID, mark, quote, nil)
					if err != nil || anchored.ReplaceWith != with {
						t.Fatalf("the suggestion stores %q (%v), want it as it was sent", anchored.ReplaceWith, err)
					}
					accepted := ""
					if err = joinedAcceptSuggestion(service, d.artifactID, mark.ID, anchored.ReplaceWith, bob); err == nil {
						accepted, err = service.Text(t.Context(), d.artifactID)
					}
					requireAnswer("the accept", accepted, err, holder.tasks)
				})
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesBlocksWhereNoBlockCanStand(t *testing.T) {
	t.Parallel()
	const table = "| a | b |\n| --- | --- |\n| c | d |\n"
	const requirement = ":::requirement{#r1}\n**R1.** The rule.\n:::\n"
	for _, test := range []struct{ name, markdown, find, with, says string }{
		{
			name:     "a heading",
			markdown: "## Design\n\nBody.\n",
			find:     "Design",
			with:     "- a\n- b",
			says:     "a heading, which holds one line of text and no block of its own",
		},
		{
			name:     "the first header cell",
			markdown: table,
			find:     "a",
			with:     "- x\n- y",
			says:     "a table cell, which holds one paragraph of text",
		},
		{
			name:     "a body cell",
			markdown: table,
			find:     "c",
			with:     "- x\n- y",
			says:     "a table cell, which holds one paragraph of text",
		},
		{
			name:     "a one-paragraph requirement",
			markdown: requirement,
			find:     "The rule.",
			with:     "- a\n- b",
			says:     "the requirement holding the match cannot hold them",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" {
				t.Fatalf("replace with %q = %v, want invalid with", test.with, err)
			}
			t.Logf("refusal: %s", invalid.Reason)
			if !strings.Contains(invalid.Reason, test.says) {
				t.Fatalf("reason = %q, want it to say %q", invalid.Reason, test.says)
			}
			if !strings.Contains(invalid.Reason, "insert the blocks") {
				t.Fatalf("reason = %q, want it to name the insert that writes the blocks beside it", invalid.Reason)
			}
			if markdown, err := renderTree(tree); err != nil || markdown != test.markdown {
				t.Fatalf("the document reads %q (%v), want it unchanged", markdown, err)
			}
		})
	}
}

func TestApplyOperationReplaceWritesBlocksInsideTheBlockThatHoldsThem(t *testing.T) {
	t.Parallel()
	const callout = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n"
	const requirement = ":::requirement{#r1}\n**R1.** The rule.\n:::\n"
	const ask = ":::ask{#a1 urgency=\"med\"}\nWhich one?\n:::\n"
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{
			name:     "a list inside a callout",
			markdown: callout,
			find:     "Body.",
			with:     "- a\n- b",
			want:     "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- a\n- b\n:::\n",
		},
		{
			name:     "two paragraphs inside a requirement",
			markdown: requirement,
			find:     "The rule.",
			with:     "one\n\ntwo",
			want:     ":::requirement{#r1}\n**R1.**\n\none\n\ntwo\n:::\n",
		},
		{
			name:     "a list as an ask's options, under its question",
			markdown: ask,
			find:     "Which one?",
			with:     "Which one?\n\n- one\n- two",
			want:     ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- one\n- two\n:::\n",
		},
		{
			name:     "the lines of a list inside a code block",
			markdown: "Intro.\n\n```yaml\nitems:\n  placeholder\n```\n",
			find:     "  placeholder",
			with:     "- name: x\n- name: y",
			want:     "Intro.\n\n```yaml\nitems:\n- name: x\n- name: y\n```\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

func TestAReplaceWhoseFindAndWithShareEdgeWhitespaceChangesNothingBesideIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{
			name:     "a find and a with that each open with one space, as reported",
			markdown: "its value at this build. Today it holds no entry: at the head 3f456dd237 now.\n",
			find:     " Today it holds no entry: at the head 3f456dd237",
			with:     " Today it holds no entry: at the final head f315e542b9",
			want:     "its value at this build. Today it holds no entry: at the final head f315e542b9 now.\n",
		},
		{
			name:     "a find and a with that each open with one space, the find matching through its code span",
			markdown: "its value at this build. Today it holds no entry: at the head `3f456dd237` now.\n",
			find:     " Today it holds no entry: at the head `3f456dd237`",
			with:     " Today it holds no entry: at the final head `f315e542b9`",
			want:     "its value at this build. Today it holds no entry: at the final head `f315e542b9` now.\n",
		},
		{
			name:     "a find and a with that each end in one space, before the next sentence",
			markdown: "The first step is done. The second waits.\n",
			find:     "The first step is done. ",
			with:     "The first step is half done. ",
			want:     "The first step is half done. The second waits.\n",
		},
		{
			name:     "a find and a with that each end in one space, the find matching through its bold run",
			markdown: "The **first** step is done. The second waits.\n",
			find:     "The **first** step is done. ",
			with:     "The **first** step is half done. ",
			want:     "The **first** step is half done. The second waits.\n",
		},
		{
			name:     "a short find with one space that the text holds once with it and twice without it",
			markdown: "ba x a.\n",
			find:     " a",
			with:     " b",
			want:     "ba x b.\n",
		},
		{
			name:     "a find and a with with no white space at their edges",
			markdown: "Alpha beta gamma.\n",
			find:     "beta",
			with:     "delta",
			want:     "Alpha delta gamma.\n",
		},
		{
			name:     "a find that opens with a space and a with that does not",
			markdown: "Alpha beta gamma.\n",
			find:     " beta",
			with:     "delta",
			want:     "Alphadelta gamma.\n",
		},
		{
			name:     "a with that opens with a space and a find that does not",
			markdown: "Alpha beta gamma.\n",
			find:     "beta",
			with:     " delta",
			want:     "Alpha  delta gamma.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace of %q with %q: %v", test.find, test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace of %q with %q = %q, want %q", test.find, test.with, markdown, test.want)
			}
		})
	}
}

func TestApplyOperationReplaceSettlesTheBlocksItWrote(t *testing.T) {
	t.Parallel()
	const requirement = ":::requirement{#r1}\n**R1.** The rule.\n:::\n"
	const callout = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n"
	for _, test := range []struct{ name, markdown, find, with, want string }{
		{
			name:     "the spaces the split left at the match's own edges",
			markdown: "Alpha beta gamma.\n",
			find:     "beta",
			with:     "beta\n\n- a\n- b",
			want:     "Alpha\n\nbeta\n\n- a\n- b\n\ngamma.\n",
		},
		{
			name:     "the space a requirement's marker left where it ran into the match",
			markdown: requirement,
			find:     "The rule.",
			with:     "one\n\ntwo",
			want:     ":::requirement{#r1}\n**R1.**\n\none\n\ntwo\n:::\n",
		},
		{
			name:     "no empty half where the blocks take a paragraph's whole text",
			markdown: "Intro.\n\nBody.\n\nAfter.\n",
			find:     "Body.",
			with:     "- first\n- second",
			want:     "Intro.\n\n- first\n- second\n\nAfter.\n",
		},
		{
			name:     "no empty half where the blocks take a callout's whole text",
			markdown: callout,
			find:     "Body.",
			with:     "- a\n- b",
			want:     "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- a\n- b\n:::\n",
		},
		{
			name:     "the spread a list written inside a list item reads back with",
			markdown: "- foo one bar\n- two\n",
			find:     "one",
			with:     "- a\n- b",
			want:     "- foo\n\n  - a\n  - b\n\n  bar\n- two\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("replace with %q wrote %q", test.with, markdown)
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
			if empty := emptyParagraphCount(next); empty > 0 {
				t.Fatalf("replace with %q left %d empty paragraphs behind %q, want none", test.with, empty, markdown)
			}
		})
	}
}

func emptyParagraphCount(tree *pmdoc.Node) (empty int) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" && len(node.Children) == 0 {
			empty++
		}
		return true
	})
	return empty
}

func TestAReplaceThatSplitsATextblockWithNoBlockIDTrimsItsHalves(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\n&#32;before&#32;\n\n**Sami said bold**\n\n&#32;after&#32;\n:::\n"
	for _, test := range []struct {
		name, markdown, find, want string
		keepIDs                    bool
	}{
		{
			name:     "a bold run in a paragraph with no id, as reported",
			markdown: "**Sami said bold**\n",
			find:     "said",
			want:     "**Sami**\n\nX\n\nY\n\n**bold**\n",
		},
		{
			name:     "a bold run in a list item's paragraph with no id, beside a paragraph with none",
			markdown: "- **Sami said bold**\n\n  &#32;kept&#32;\n",
			find:     "said",
			want:     "- **Sami**\n\n  X\n\n  Y\n\n  **bold**\n\n  &#32;kept&#32;\n",
		},
		{
			name:     "a bold run in a quote's paragraph with no id, between paragraphs with none",
			markdown: "> &#32;before&#32;\n>\n> **Sami said bold**\n>\n> &#32;after&#32;\n",
			find:     "said",
			want:     "> &#32;before&#32;\n>\n> **Sami**\n>\n> X\n>\n> Y\n>\n> **bold**\n>\n> &#32;after&#32;\n",
		},
		{
			name:     "a bold run in a callout's paragraph with no id, between paragraphs with none",
			markdown: callout,
			find:     "said",
			want:     ":::callout{#c1 kind=\"note\" title=\"T\"}\n&#32;before&#32;\n\n**Sami**\n\nX\n\nY\n\n**bold**\n\n&#32;after&#32;\n:::\n",
		},
		{
			name:     "a match opening the callout's paragraph, which leaves only the part after it",
			markdown: callout,
			find:     "Sami",
			want:     ":::callout{#c1 kind=\"note\" title=\"T\"}\n&#32;before&#32;\n\nX\n\nY\n\n**said bold**\n\n&#32;after&#32;\n:::\n",
		},
		{
			name:     "a match ending the callout's paragraph, which leaves only the part before it",
			markdown: callout,
			find:     "bold",
			want:     ":::callout{#c1 kind=\"note\" title=\"T\"}\n&#32;before&#32;\n\n**Sami said**\n\nX\n\nY\n\n&#32;after&#32;\n:::\n",
		},
		{
			name:     "guard: the same paragraph with its id",
			markdown: "**Sami said bold**\n",
			find:     "said",
			want:     "**Sami**\n\nX\n\nY\n\n**bold**\n",
			keepIDs:  true,
		},
		{
			name:     "plain text with no mark and no id",
			markdown: "Sami said bold\n",
			find:     "said",
			want:     "Sami\n\nX\n\nY\n\nbold\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if !test.keepIDs {
				pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
					if node.Type == "paragraph" {
						node.Attrs.BlockID = pmdoc.Attr[string]{}
					}
					return true
				})
			}
			const with = "X\n\nY"
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: with})
			if err != nil {
				t.Fatalf("replace of %q with %q: %v", test.find, with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("replace of %q with %q wrote %q", test.find, with, markdown)
			if markdown != test.want {
				t.Fatalf("replace of %q with %q = %q, want %q", test.find, with, markdown, test.want)
			}
			if back, err := parseInput(markdown); err != nil || !back.Equal(next) {
				t.Fatalf("replace of %q with %q stored %q, which does not read back as the tree it wrote (%v)", test.find, with, markdown, err)
			}
		})
	}
}

func TestApplyOperationReplaceCarriesTheBlockIDOfTheParagraphItWroteOver(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, find, with string
		holds                      int
	}{
		{
			name:     "the block holding the text before a match inside the paragraph",
			markdown: "Alpha beta gamma.\n",
			find:     "beta",
			with:     "beta\n\n- a\n- b",
			holds:    0,
		},
		{
			name:     "the block holding the text after a match at the first character",
			markdown: "Alpha beta gamma.\n",
			find:     "Alpha ",
			with:     "- a\n- b",
			holds:    1,
		},
		{
			name:     "the paragraph written first over the paragraph's whole text",
			markdown: "Here is the plan.\n",
			find:     "Here is the plan.",
			with:     "Here is the plan:\n\n- first\n- second",
			holds:    0,
		},
		{
			name:     "no block where a list alone took the paragraph's whole text",
			markdown: "Here is the plan.\n",
			find:     "Here is the plan.",
			with:     "- first\n- second",
			holds:    -1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			held := tree.Children[0].ID()
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			t.Logf("the document held %v; replace with %q left %v", writtenBlockIDs(tree), test.with, writtenBlockIDs(next))
			if test.holds >= 0 {
				if keeper := next.Children[test.holds].ID(); keeper != held {
					t.Fatalf("block %d of %v carries %q, want the paragraph's %q", test.holds, writtenBlockIDs(next), keeper, held)
				}
			}
			carriers, minted := 0, map[string]bool{}
			pmdoc.Walk(next, func(node *pmdoc.Node) bool {
				if node.Type == "doc" || node.Type == "text" || isInlineLeaf(node) {
					return true
				}
				id := node.ID()
				if id == "" {
					t.Fatalf("a %s of %v carries no id, want every block the write left to carry one", node.Type, writtenBlockIDs(next))
				}
				if minted[id] {
					t.Fatalf("%v names %q twice, want every block under an id of its own", writtenBlockIDs(next), id)
				}
				minted[id] = true
				if id == held {
					carriers++
				}
				return true
			})
			want := 1
			if test.holds < 0 {
				want = 0
			}
			if carriers != want {
				t.Fatalf("%d blocks of %v carry the paragraph's %q, want %d", carriers, writtenBlockIDs(next), held, want)
			}
		})
	}
}

func writtenBlockIDs(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "doc" || node.Type == "text" || isInlineLeaf(node) {
			return true
		}
		ids = append(ids, node.Type+":"+node.ID())
		return true
	})
	return ids
}

func TestASplitLeavesAnUntouchedSiblingOfItsIDAlone(t *testing.T) {
	t.Parallel()
	const shared = "Intro.\n\n:::callout{#k kind=\"note\" title=\"T\"}\nAlpha beta gamma.\n\nSecond.\n:::\n"
	ids := []string{"intro", "k", "b", "b"}
	for _, test := range []struct {
		name, find, with string
		replace          bool
		want             []blockIDWant
	}{
		{
			name: "an accept splitting the first of two paragraphs under one id",
			find: "beta",
			with: "one\n\ntwo",
			want: []blockIDWant{
				{path: []int{0}, typ: "paragraph", text: "Intro.", id: "intro"},
				{path: []int{1}, typ: "callout", id: "k"},
				{path: []int{1, 0}, typ: "paragraph", text: "Alpha", id: "b"},
				{path: []int{1, 1}, typ: "paragraph", text: "one", id: newBlockID},
				{path: []int{1, 2}, typ: "paragraph", text: "two", id: newBlockID},
				{path: []int{1, 3}, typ: "paragraph", text: "gamma.", id: newBlockID},
				{path: []int{1, 4}, typ: "paragraph", text: "Second.", id: "b"},
			},
		},
		{
			name: "an accept over the last words of the first paragraph",
			find: "gamma.",
			with: "one\n\ntwo",
			want: []blockIDWant{
				{path: []int{0}, typ: "paragraph", text: "Intro.", id: "intro"},
				{path: []int{1}, typ: "callout", id: "k"},
				{path: []int{1, 0}, typ: "paragraph", text: "Alpha beta", id: "b"},
				{path: []int{1, 1}, typ: "paragraph", text: "one", id: newBlockID},
				{path: []int{1, 2}, typ: "paragraph", text: "two", id: newBlockID},
				{path: []int{1, 3}, typ: "paragraph", text: "Second.", id: "b"},
			},
		},
		{
			name:    "a replace splitting the first of two paragraphs under one id",
			find:    "beta",
			with:    "one\n\ntwo",
			replace: true,
			want: []blockIDWant{
				{path: []int{0}, typ: "paragraph", text: "Intro.", id: "intro"},
				{path: []int{1}, typ: "callout", id: "k"},
				{path: []int{1, 0}, typ: "paragraph", text: "Alpha", id: "b"},
				{path: []int{1, 1}, typ: "paragraph", text: "one", id: newBlockID},
				{path: []int{1, 2}, typ: "paragraph", text: "two", id: newBlockID},
				{path: []int{1, 3}, typ: "paragraph", text: "gamma.", id: newBlockID},
				{path: []int{1, 4}, typ: "paragraph", text: "Second.", id: newBlockID},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, shared)
			writeBlockIDs(t, service, artifactID, ids)
			actor := model.Actor{Kind: "user", ID: "alice"}
			if test.replace {
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
					{Op: "replace", Find: test.find, With: test.with},
				}, actor, nil); err != nil {
					t.Fatalf("replace %q with %q: %v", test.find, test.with, err)
				}
			} else {
				spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
				if _, err := joinedMarkQuote(service, artifactID, spec, test.find, nil); err != nil {
					t.Fatalf("mark the suggestion on %q: %v", test.find, err)
				}
				if err := joinedAcceptSuggestion(service, artifactID, "s1", test.with, actor); err != nil {
					t.Fatalf("accept %q: %v", test.with, err)
				}
			}

			checkWrittenBlockIDs(t, ids, test.want, liveTree(t, service, artifactID))
		})
	}
}

func TestTheCarryLeavesAWrittenHolderOfTheIDAlone(t *testing.T) {
	t.Parallel()
	const document = "Intro.\n\nBeta gamma.\n\nGamma.\n"
	const with = "A paragraph.\n\n:::callout{#b kind=\"note\" title=\"T\"}\nA note.\n:::"
	ids := []string{"intro", "b", "c"}
	want := []blockIDWant{
		{path: []int{0}, typ: "paragraph", text: "Intro.", id: "intro"},
		{path: []int{1}, typ: "paragraph", text: "A paragraph.", id: newBlockID},
		{path: []int{2}, typ: "callout", id: "b"},
		{path: []int{2, 0}, typ: "paragraph", text: "A note.", id: newBlockID},
		{path: []int{3}, typ: "paragraph", text: "Gamma.", id: "c"},
	}
	for _, test := range []struct {
		name    string
		replace bool
	}{
		{name: "an accept"},
		{name: "a replace", replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, document)
			writeBlockIDs(t, service, artifactID, ids)
			actor := model.Actor{Kind: "user", ID: "alice"}
			if test.replace {
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
					{Op: "replace", Find: "Beta gamma.", With: with},
				}, actor, nil); err != nil {
					t.Fatalf("replace the paragraph's whole text: %v", err)
				}
			} else {
				spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
				if _, err := joinedMarkQuote(service, artifactID, spec, "Beta gamma.", nil); err != nil {
					t.Fatalf("mark the suggestion: %v", err)
				}
				if err := joinedAcceptSuggestion(service, artifactID, "s1", with, actor); err != nil {
					t.Fatalf("accept the write over the paragraph's whole text: %v", err)
				}
			}

			checkWrittenBlockIDs(t, ids, want, liveTree(t, service, artifactID))
		})
	}
}

func TestAWrittenIDThatWouldTakeTheSplitParagraphsIDIsRefused(t *testing.T) {
	t.Parallel()
	const document = "Intro.\n\nBeta gamma.\n\nGamma.\n"
	const with = ":::callout{#b kind=\"note\" title=\"T\"}\nA note.\n:::"
	ids := []string{"intro", "b", "c"}
	for _, test := range []struct {
		name    string
		replace bool
	}{
		{name: "an accept"},
		{name: "a replace", replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, document)
			writeBlockIDs(t, service, artifactID, ids)
			before := blockIDShapes(blocksInDocumentOrder(liveTree(t, service, artifactID)))
			actor := model.Actor{Kind: "user", ID: "alice"}
			var err error
			if test.replace {
				_, err = joinedApplyOps(service, artifactID, []model.EditOp{
					{Op: "replace", Find: "Beta", With: with},
				}, actor, nil)
			} else {
				spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
				if _, marked := joinedMarkQuote(service, artifactID, spec, "Beta", nil); marked != nil {
					t.Fatalf("mark the suggestion: %v", marked)
				}
				err = joinedAcceptSuggestion(service, artifactID, "s1", with, actor)
			}

			if err == nil || !strings.Contains(err.Error(), `block id "b" would name two blocks`) {
				t.Fatalf("the write naming the split paragraph's id answered %v, want a refusal naming the id", err)
			}
			if after := blockIDShapes(blocksInDocumentOrder(liveTree(t, service, artifactID))); after != before {
				t.Fatalf("the refused write left %s, want the document it found: %s", after, before)
			}
		})
	}
}

func TestApplyOperationReplaceKeepsTheBlockIDAPinnedCommentNames(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Alpha beta gamma.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Alpha")
	pinned, err := quoteBlock(context.Background(), service, artifactID, "Alpha")
	if err != nil {
		t.Fatalf("resolve the comment's block: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(),
		`update comments set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text)) where id = $1`, commentID, pinned); err != nil {
		t.Fatalf("pin the comment to its block: %v", err)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "beta", With: "beta\n\n- a\n- b"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("write the blocks over the match: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "Alpha\n\nbeta\n\n- a\n- b\n\ngamma.\n")

	live := liveTree(t, service, artifactID)
	t.Logf("the comment is pinned to %q; the document holds %v", pinned, writtenBlockIDs(live))
	var holders []string
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if node.ID() == pinned {
			holders = append(holders, pmdoc.TextContent(node))
		}
		return true
	})
	if len(holders) != 1 || holders[0] != "Alpha" {
		t.Fatalf("the blocks under %q read %q, want the one holding %q", pinned, holders, "Alpha")
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesABlockIDThatWouldNameTwoBlocks(t *testing.T) {
	t.Parallel()
	const id = "11111111-1111-4111-8111-111111111111"
	const callout = ":::callout{#" + id + " kind=\"note\" title=\"T\"}\n"
	for _, test := range []struct {
		name, markdown, find, with, want, refusal string
		throughInsert                             bool
	}{
		{
			name:          "an id the document holds outside the match",
			markdown:      "Intro.\n\nBody.\n\n" + callout + "Held.\n:::\n",
			find:          "Body.",
			with:          callout + "New.\n:::",
			refusal:       `block id "` + id + `" would name two blocks; give one of them another id, or omit {#` + id + `} to have one minted`,
			throughInsert: true,
		},
		{
			name:     "an id the markdown names twice",
			markdown: "Intro.\n\nBody.\n",
			find:     "Body.",
			with:     callout + "One.\n:::\n\n" + callout + "Two.\n:::",
			refusal:  `markdown is not a Proof document: outside Proof schema: block id "` + id + `" would name two blocks`,
		},
		{
			name:     "the typed block the match lands in, rewritten under its own id",
			markdown: "Intro.\n\n" + callout + "Body.\n:::\n",
			find:     "Body.",
			with:     callout + "New.\n\nMore.\n:::",
			want:     "Intro.\n\n" + callout + "New.\n\nMore.\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if test.refusal == "" {
				if err != nil {
					t.Fatalf("replace with %q: %v", test.with, err)
				}
				markdown, err := renderTree(next)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("replace with %q wrote %q", test.with, markdown)
				if markdown != test.want {
					t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
				}
				return
			}
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" || !strings.Contains(invalid.Reason, test.refusal) {
				t.Fatalf("replace with %q = %v, want with refused saying %q", test.with, err, test.refusal)
			}
			t.Logf("replace with %q was refused: %v", test.with, err)
			if !test.throughInsert {
				return
			}
			inserted, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(inserted, model.EditOp{Op: "insert", After: "end", Markdown: test.with})
			var insertRefusal *ErrInvalidOp
			if !errors.As(err, &insertRefusal) || insertRefusal.Field != "markdown" {
				t.Fatalf("insert of %q = %v, want markdown refused", test.with, err)
			}
			t.Logf("the same markdown inserted was refused: %v", err)
			if insertRefusal.Reason != invalid.Reason {
				t.Fatalf("insert says %q, want what the replace says, %q", insertRefusal.Reason, invalid.Reason)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesAWriteTheDocumentReadsBackOtherwise(t *testing.T) {
	t.Parallel()
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Before."}}},
		spannedTable(1000, 101),
	}}
	pmdoc.EnsureBlockIDs(tree)
	_, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Before.", With: "- first\n- second"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "with" || !strings.Contains(invalid.Reason, "reads back otherwise") {
		t.Fatalf("a list written beside a table spanning 100,899 cells = %v, want with refused as reading back otherwise", err)
	}
	t.Logf("the write was refused: %v", err)
	if !strings.Contains(invalid.Reason, "limit 100000") {
		t.Fatalf("the refusal says %q, want it to name the read-back limit", invalid.Reason)
	}
}

func TestApplyOperationReplaceKeepsAnOpenAnchorOnOneBlockOfWhatItWrote(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, with, want, carries string }{
		{
			name:    "a list, on its first item's paragraph",
			with:    "- first\n- second",
			want:    "Intro.\n\n- first\n- second\n\nAfter.\n",
			carries: "paragraph:first",
		},
		{
			name:    "a paragraph and a list, on the paragraph",
			with:    "Plan:\n\n- first\n- second",
			want:    "Intro.\n\nPlan:\n\n- first\n- second\n\nAfter.\n",
			carries: "paragraph:Plan:",
		},
		{
			name:    "a paragraph and a code block, never on the code",
			with:    "Plan:\n\n```\ncode\n```",
			want:    "Intro.\n\nPlan:\n\n```\ncode\n```\n\nAfter.\n",
			carries: "paragraph:Plan:",
		},
		{
			name:    "a table and a paragraph, never on a cell",
			with:    "| a | b |\n| --- | --- |\n| c | d |\n\nTail.",
			want:    "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |\n\nTail.\n\nAfter.\n",
			carries: "paragraph:Tail.",
		},
		{
			name:    "a heading and a list, on the heading",
			with:    "# Title\n\n- first",
			want:    "Intro.\n\n# Title\n\n- first\n\nAfter.\n",
			carries: "heading:Title",
		},
		{
			name:    "a heading with no text and a list, on the item's paragraph",
			with:    "#\n\n- first",
			want:    "Intro.\n\n# \n\n- first\n\nAfter.\n",
			carries: "paragraph:first",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := anchoredDocument(t, "Intro.\n\nBody.\n\nAfter.\n", "Body.")
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			carrying := blocksCarryingComment(next, anchoredCommentID)
			t.Logf("replace with %q wrote %q; the comment covers %v", test.with, markdown, carrying)
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
			if len(carrying) != 1 || carrying[0] != test.carries {
				t.Fatalf("the comment covers %v, want the one block %q", carrying, test.carries)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusesBlocksAnOpenAnchorCannotQuote(t *testing.T) {
	t.Parallel()
	const document = "Intro.\n\nBody.\n\nAfter.\n"
	for _, test := range []struct{ name, with, want string }{
		{name: "a rule alone", with: "---", want: "Intro.\n\n---\n\nAfter.\n"},
		{
			name: "a table alone",
			with: "| a | b |\n| --- | --- |\n| c | d |",
			want: "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |\n\nAfter.\n",
		},
		{name: "a heading with no text", with: "#", want: "Intro.\n\n# \n\nAfter.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := model.EditOp{Op: "replace", Find: "Body.", With: test.with}
			_, err := applyAlone(anchoredDocument(t, document, "Body."), op)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" {
				t.Fatalf("replace with %q under an anchor = %v, want with refused", test.with, err)
			}
			t.Logf("under an open comment, replace with %q was refused: %v", test.with, err)
			for _, says := range []string{"open comment or ask", "no line of text"} {
				if !strings.Contains(invalid.Reason, says) {
					t.Fatalf("the refusal says %q, want it to say %q", invalid.Reason, says)
				}
			}
			plain, err := parseInput(document)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(plain, op)
			if err != nil {
				t.Fatalf("replace with %q where no anchor covers the match: %v", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("with no anchor over the match, replace with %q wrote %q", test.with, markdown)
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

const anchoredCommentID = "comment-anchor-1"

func anchoredDocument(t *testing.T, markdown, quote string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatal(err)
	}
	marked := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && node.Text == quote {
			node.Marks = append(node.Marks, pmdoc.Mark{
				Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(anchoredCommentID), By: pmdoc.Some("user:alice")}},
			})
			marked = true
		}
		return true
	})
	if !marked {
		t.Fatalf("%q holds no text run reading %q to anchor a comment on", markdown, quote)
	}
	return tree
}

func blocksCarryingComment(tree *pmdoc.Node, id string) []string {
	var carrying []string
	seen := map[*pmdoc.Node]bool{}
	var visit func(node, block *pmdoc.Node)
	visit = func(node, block *pmdoc.Node) {
		if node.Type == "text" {
			for _, mark := range node.Marks {
				if markID, held := mark.Attrs.ID().Get(); mark.Type == string(MarkComment) && held && markID == id && !seen[block] {
					seen[block] = true
					carrying = append(carrying, block.Type+":"+pmdoc.TextContent(block))
				}
			}
			return
		}
		if node.Type != "doc" && !isInlineLeaf(node) {
			block = node
		}
		for _, child := range node.Children {
			visit(child, block)
		}
	}
	visit(tree, tree)
	return carrying
}

func TestApplyOpsReplaceWithAListKeepsAnOpenCommentsQuote(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\nBody text here.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Body text here.")

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Body text here.", With: "- first\n- second"},
	}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("write the list over the paragraph's text: %v", err)
	}

	live := liveTree(t, service, artifactID)
	_, quote, found := pmdoc.FindMark(live, string(MarkComment), commentID)
	stored := loadCommentAnchor(t, service, commentID)
	markdown, err := renderTree(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the document reads %q; the comment covers %q (found=%t) and its row quotes %q", markdown, quote, found, stored.Quote)
	if !found || quote != "first" {
		t.Fatalf("the comment covers %q found=%t, want the first item's %q", quote, found, "first")
	}
	if stored.Orphaned || stored.Quote != "first" {
		t.Fatalf("the comment's anchor = %#v, want it holding %q", stored, "first")
	}
}

func backtickedSuggestion(t *testing.T, reason string) string {
	t.Helper()
	open := strings.Index(reason, "(`")
	if open < 0 {
		t.Fatalf("reason = %q, want a backticked escape example", reason)
	}
	rest := reason[open+2:]
	close := strings.Index(rest, "`)")
	if close < 0 {
		t.Fatalf("reason = %q, want a closed backticked escape example", reason)
	}
	return rest[:close]
}

func TestApplyOperationReplaceSetsAHeadingLevelOnlyFromALevelNamingFind(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, find, with, want string
	}{
		{name: "deeper", markdown: "## Design\n\nBody.\n", find: "## Design", with: "### Design", want: "### Design\n\nBody.\n"},
		{name: "shallower, with a rename", markdown: "### Design\n", find: "### Design", with: "# Design notes", want: "# Design notes\n"},
		{name: "a level-blind find renames and keeps the level", markdown: "## Design\n", find: "# Design", with: "## Design notes", want: "## Design notes\n"},
		{name: "a level-blind find never flattens", markdown: "## Design\n", find: "# Design", with: "# Design notes", want: "## Design notes\n"},
		{name: "a level-blind find never flattens a deep heading", markdown: "#### Deep\n", find: "# Deep", with: "# Deeper", want: "#### Deeper\n"},
		{name: "a level-blind find that only renames", markdown: "## Design\n", find: "# Design", with: "# Design", want: "## Design\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
			if err != nil {
				t.Fatalf("retitle heading: %v", err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("replace with %q = %q, want %q", test.with, markdown, test.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceRefusalQuotesTheBlocksRealMarker(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ markdown, find, with, want string }{
		{markdown: "7. Launcher contract\n8. Acceptance\n", find: "Launcher contract", with: "9. Launcher contract", want: `"7. "`},
		{markdown: "7. Launcher contract\n8. Acceptance\n", find: "Acceptance", with: "9. Acceptance", want: `"8. "`},
		{markdown: "0. Launcher contract\n1. Acceptance\n", find: "Launcher contract", with: "9. Launcher contract", want: `"0. "`},
		{markdown: "- a\n\n* b\n", find: "b", with: "* c", want: `"* "`},
		{markdown: "1. a\n\n1) b\n2) c\n", find: "c", with: "2) d", want: `"2) "`},
		{markdown: "- outer\n  - x\n  * y\n", find: "y", with: "- z", want: `"* "`},
	} {
		tree, err := parseInput(test.markdown)
		if err != nil {
			t.Fatal(err)
		}
		_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: test.find, With: test.with})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) {
			t.Fatalf("replace %q in %q = %v, want invalid with", test.find, test.markdown, err)
		}
		if !strings.Contains(invalid.Reason, test.want) {
			t.Fatalf("reason = %q, want it to quote %s", invalid.Reason, test.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationsRefusalsCarryTheirOperationIndex(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Body.\n\n- Retracted\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "replace", Find: "Body.", With: "Body!"},
		{Op: "replace", Find: "Retracted", With: "- Retracted later"},
	})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "with" {
		t.Fatalf("batch error = %v, want invalid with", err)
	}
	if !strings.Contains(invalid.Error(), "operation 1") {
		t.Fatalf("refusal = %q, want it to name operation 1", invalid.Error())
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationHeadingAnchorMissNamesTheAnchorAndNearestHeadings(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("## New since we talked (2026-09-24) - SUPERSEDED, kept as record\n\nBody.\n\n## Acceptance\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{
		Op:       "insert",
		Markdown: "Intro.",
		After:    "heading:New since we talked (2026-09-24)",
	})
	if !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("heading anchor miss = %v, want ErrTargetNotFound", err)
	}
	message := err.Error()
	for _, want := range []string{
		`"New since we talked (2026-09-24)"`,
		"New since we talked (2026-09-24) - SUPERSEDED, kept as record",
		"Acceptance",
		"nearest headings",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("heading anchor miss = %q, want it to name %q", message, want)
		}
	}
	if strings.Contains(message, "pmdoc") {
		t.Fatalf("heading anchor miss = %q, want no internal package name", message)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationsQuoteMissNamesTheOperationTheQuoteAndNearestBlocks(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Alpha block.\n\nBeta block.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "replace", Find: "Alpha block.", With: "Alpha block!"},
		{Op: "replace", Find: "Gamma block.", With: "Gamma block!"},
	})
	if !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("quote miss = %v, want ErrTargetNotFound", err)
	}
	message := err.Error()
	for _, want := range []string{"operation 1", `"Gamma block."`, "nearest blocks"} {
		if !strings.Contains(message, want) {
			t.Fatalf("quote miss = %q, want it to name %q", message, want)
		}
	}
	if strings.Contains(message, "pmdoc") {
		t.Fatalf("quote miss = %q, want no internal package name", message)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationRefusesAFindWithAnUnbalancedInlineMark(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("1. **SUPERSEDED by the decision** and the rest.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, find := range []string{"**SUPERSEDED by the", "and the `rest"} {
		_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: "x"})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || invalid.Field != "find" {
			t.Fatalf("unbalanced find %q = %v, want invalid find", find, err)
		}
		if !strings.Contains(invalid.Reason, "balanced") {
			t.Fatalf("unbalanced find %q reason = %q, want the balance rule", find, invalid.Reason)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationUnbalancedMarkKeepsNearestBlocks(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Closest rendered block.\n\nAnother block.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Closest **unmatched", With: "x"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "find" {
		t.Fatalf("unbalanced find = %v, want invalid find", err)
	}
	if !strings.Contains(invalid.Reason, "nearest blocks") || !strings.Contains(invalid.Reason, "Closest rendered block.") {
		t.Fatalf("reason = %q, want the nearest blocks list", invalid.Reason)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationsAmbiguousHeadingAnchorNamesTheOperationAndAnchor(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Body.\n\n# Dup\n\nMore.\n\n# Dup\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "replace", Find: "Body.", With: "Body!"},
		{Op: "insert", Markdown: "Intro.", After: "heading:Dup"},
	})
	var ambiguous *ErrAnchorAmbiguous
	if !errors.As(err, &ambiguous) || ambiguous.Kind != "heading anchor" || ambiguous.Target != "Dup" || len(ambiguous.Candidates) != 2 {
		t.Fatalf("heading anchor ambiguity = %v, want it dressed with the anchor and two candidates", err)
	}
	if !strings.Contains(ambiguous.Error(), "operation 1") {
		t.Fatalf("heading anchor ambiguity = %q, want it to name operation 1", ambiguous.Error())
	}
	if strings.Contains(ambiguous.Error(), "surrounding text") {
		t.Fatalf("heading anchor ambiguity = %q, a heading anchor has no surrounding text to quote", ambiguous.Error())
	}
}

func TestApplyOperationInsertWithACrossBlockQuoteAnchorNamesTheQuote(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("## Alpha\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "insert", Markdown: "x", After: "Alpha Body."})
	var spans *ErrQuoteSpansBlocks
	if !errors.As(err, &spans) || spans.Quote != "Alpha Body." {
		t.Fatalf("cross-block insert anchor = %v, want the anchor named", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationQuoteAcrossTableCellsNamesTheCellsToQuote(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\n| Item | Owner |\n| --- | --- |\n| Cut freezes run as build-pool pods | MACH; worker PoolFreeze |\n| Literal | x \\| y |\n| same | same |\n")
	if err != nil {
		t.Fatal(err)
	}
	intro := tree.Children[0].ID()
	const cells = `"Cut freezes run as build-pool pods", "MACH; worker PoolFreeze"`
	const findAdvice = "one operation per cell in the same batch"
	const anchorAdvice = "anchor on one cell's own text"
	for name, test := range map[string]struct {
		op          model.EditOp
		cells, says string
	}{
		"a replace": {
			op:    model.EditOp{Op: "replace", Find: "Cut freezes run as build-pool pods | MACH; worker PoolFreeze", With: "x | y"},
			cells: cells, says: findAdvice,
		},
		"a replace with the row's own pipes": {
			op:    model.EditOp{Op: "replace", Find: "| Cut freezes run as build-pool pods | MACH; worker PoolFreeze |", With: "x"},
			cells: cells, says: findAdvice,
		},
		"a delete of part of each cell": {
			op:    model.EditOp{Op: "delete", Find: "build-pool pods | MACH; worker"},
			cells: cells, says: findAdvice,
		},
		"a row whose cells hold the same text": {
			op:    model.EditOp{Op: "replace", Find: "same | same", With: "x"},
			cells: `"same", "same"`, says: findAdvice,
		},
		"an insert anchor": {
			op:    model.EditOp{Op: "insert", Markdown: "x", After: "Cut freezes run as build-pool pods | MACH; worker PoolFreeze"},
			cells: cells, says: anchorAdvice,
		},
		"a move anchor": {
			op:    model.EditOp{Op: "move", Block: intro, Before: "Item | Owner"},
			cells: `"Item", "Owner"`, says: anchorAdvice,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := applyAlone(tree, test.op)
			var missing *ErrQuoteNotFound
			if !errors.As(err, &missing) {
				t.Fatalf("cross-cell quote = %v, want *ErrQuoteNotFound", err)
			}
			message := missing.Error()
			for _, want := range []string{"one table cell", `" | " is the boundary`, test.cells, test.says} {
				if !strings.Contains(message, want) {
					t.Fatalf("cross-cell quote = %q, want it to contain %q", message, want)
				}
			}
		})
	}

	for name, test := range map[string]struct {
		op   model.EditOp
		says string
	}{
		"a replace":      {op: model.EditOp{Op: "replace", Find: "Item Owner", With: "x"}, says: findAdvice},
		"an insert":      {op: model.EditOp{Op: "insert", Markdown: "x", After: "Item Owner"}, says: anchorAdvice},
		"a move":         {op: model.EditOp{Op: "move", Block: intro, After: "Item Owner"}, says: anchorAdvice},
		"a move, before": {op: model.EditOp{Op: "move", Block: intro, Before: "Item Owner"}, says: anchorAdvice},
	} {
		t.Run(name+" reaching from one cell into the next", func(t *testing.T) {
			_, err := applyAlone(tree, test.op)
			var spans *ErrQuoteSpansBlocks
			if !errors.As(err, &spans) {
				t.Fatalf("quote reaching across two cells = %v, want *ErrQuoteSpansBlocks", err)
			}
			message := spans.Error()
			for _, want := range []string{"one table cell", `"Item", "Owner"`, test.says} {
				if !strings.Contains(message, want) {
					t.Fatalf("quote reaching across two cells = %q, want it to contain %q", message, want)
				}
			}
		})
	}

	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Intro. Item", With: "x"})
	var spans *ErrQuoteSpansBlocks
	if !errors.As(err, &spans) || strings.Contains(spans.Error(), "table cell") {
		t.Fatalf("quote from a paragraph into a cell = %v, want the ordinary cross-block refusal", err)
	}
	if _, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "x | y", With: "x or y"}); err != nil {
		t.Fatalf("quote of a cell holding a pipe = %v, want it to match", err)
	}
	for _, find := range []string{"Intro | Outro", "Item | typo", "Item | Cut freezes run as build-pool pods"} {
		_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: "x"})
		var missing *ErrQuoteNotFound
		if !errors.As(err, &missing) || strings.Contains(missing.Error(), "table cell") || !strings.Contains(missing.Error(), "nearest blocks") {
			t.Fatalf("pipe quote %q with no row = %v, want the ordinary miss with its nearest blocks", find, err)
		}
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "**Item | Owner", With: "x"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Error(), "must be balanced") {
		t.Fatalf("unbalanced row quote = %v, want the unbalanced-mark refusal", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationQuoteOpeningWithAListMarkerSelectsTheItem(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Plan:\n\n1. First point.\n2. Second point.\n3. A fresh reviewer checks points 1 to 4.\n\nThen:\n\n- bullet one\n- bullet two\n")
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		op   model.EditOp
		want string
	}{
		"a replace by the item's own marker": {
			op:   model.EditOp{Op: "replace", Find: "3. A fresh reviewer checks points 1 to 4.", With: "3. A fresh reviewer checks points 1 to 5."},
			want: "3. A fresh reviewer checks points 1 to 5.\n",
		},
		"a replace under another number": {
			op:   model.EditOp{Op: "replace", Find: "5. A fresh reviewer", With: "One reviewer"},
			want: "3. One reviewer checks points 1 to 4.\n",
		},
		"a replace of a bullet item": {
			op:   model.EditOp{Op: "replace", Find: "- bullet two", With: "- bullet 2"},
			want: "- bullet 2\n",
		},
		"an insert anchor": {
			op:   model.EditOp{Op: "insert", Markdown: "Done.", After: "3. A fresh reviewer checks points 1 to 4."},
			want: "3. A fresh reviewer checks points 1 to 4.\n\n   Done.\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := applyAlone(tree, test.op)
			if err != nil {
				t.Fatalf("list-marker quote = %v, want it to select the item", err)
			}
			markdown, err := pmdoc.Render(out)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(markdown, test.want) {
				t.Fatalf("list-marker quote wrote %q, want it to hold %q", markdown, test.want)
			}
		})
	}
	out, err := applyAlone(tree, model.EditOp{Op: "delete", Find: "- bullet one"})
	if err != nil {
		t.Fatalf("list-marker delete = %v, want it to select the item", err)
	}
	if markdown, _ := pmdoc.Render(out); strings.Contains(markdown, "bullet one") || !strings.Contains(markdown, "- bullet two") {
		t.Fatalf("list-marker delete wrote %q, want the item gone and its sibling kept", markdown)
	}

	for find, kind := range map[string]string{"- A fresh reviewer": "an item of a bullet list", "2. point.": "an item of an ordered list"} {
		_, err := applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: "x"})
		var missing *ErrQuoteNotFound
		if !errors.As(err, &missing) {
			t.Fatalf("list-marker quote %q = %v, want *ErrQuoteNotFound", find, err)
		}
		for _, want := range []string{"a leading list marker is no text the item holds", kind, "without the marker"} {
			if !strings.Contains(missing.Error(), want) {
				t.Fatalf("list-marker miss = %q, want it to contain %q", missing.Error(), want)
			}
		}
	}
}

func TestApplyOperationListMarkerQuoteMatchesTheTaskBox(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("- [ ] deploy\n- [x] ship\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "- [ ] deploy", With: "- [x] deploy"})
	if err != nil {
		t.Fatalf("task-box quote = %v, want it to select the unchecked item", err)
	}
	if markdown, _ := pmdoc.Render(out); !strings.Contains(markdown, "- [x] deploy") {
		t.Fatalf("task-box replace wrote %q, want the item ticked", markdown)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "- [x] deploy", With: "x"})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) || !strings.Contains(missing.Error(), "a checked task item") || !strings.Contains(missing.Error(), `without the marker ("deploy")`) {
		t.Fatalf("checked box on an unchecked item = %v, want a miss naming the box and the text to quote", err)
	}
}

func TestAListMarkerSelectsAnItemForADocumentEditAlone(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("1. deploy\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pmdoc.FindQuote(tree, "5. deploy", nil); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("anchor quote with a list marker = %v, want no match", err)
	}
	if _, err := pmdoc.NewQuoteFinder(tree).Matches("5. deploy"); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("re-anchoring a quote with a list marker = %v, want no match", err)
	}
	if _, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "5. deploy", With: "ship"}); err != nil {
		t.Fatalf("document edit with a list marker = %v, want it to select the item", err)
	}
}

func TestAListMarkerSelectionEdgeCases(t *testing.T) {
	t.Parallel()
	render := func(t *testing.T, out *pmdoc.Node) string {
		t.Helper()
		markdown, err := pmdoc.Render(out)
		if err != nil {
			t.Fatal(err)
		}
		return markdown
	}
	tree, err := parseInput("ship now\n\n- ship  now\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "- ship now", With: "- shipped"})
	if err != nil || !strings.Contains(render(t, out), "- shipped") || !strings.Contains(render(t, out), "ship now\n") {
		t.Fatalf("list-marker find beside an exact paragraph match = %v, want the item replaced", err)
	}
	for find, with := range map[string]string{"- -2 degrees": "- -3 degrees", "1. 1.2 release": "1. 1.3 release"} {
		tree, err := parseInput("- -2 degrees\n\n1. 1.2 release\n")
		if err != nil {
			t.Fatal(err)
		}
		out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: with})
		if err != nil || !strings.Contains(render(t, out), with) {
			t.Fatalf("replace %q with %q = %v, want the item's text replaced", find, with, err)
		}
	}
	tree, err = parseInput("- [ ] **deploy**\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "- [x] **deploy**", With: "- [ ] shipped"}); err == nil {
		t.Fatal("a checked box matched by markup on an unchecked item = applied, want it refused")
	}
}

func TestAMarkerOnlyWithForASelectedItemIsRefused(t *testing.T) {
	t.Parallel()
	for doc, op := range map[string]model.EditOp{
		"- deploy\n":     {Op: "replace", Find: "- deploy", With: "- "},
		"1. deploy\n":    {Op: "replace", Find: "1. deploy", With: "1. "},
		"- [ ] deploy\n": {Op: "replace", Find: "- [ ] deploy", With: "- [x] "},
	} {
		tree, err := parseInput(doc)
		if err != nil {
			t.Fatal(err)
		}
		_, err = applyAlone(tree, op)
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(invalid.Error(), "marker with no text after it") {
			t.Fatalf("marker-only with %q on %q = %v, want it refused", op.With, doc, err)
		}
	}
	for doc, op := range map[string]model.EditOp{
		"- deploy\n":  {Op: "replace", Find: "- deploy", With: "- [x] "},
		"1. deploy\n": {Op: "replace", Find: "1. deploy", With: "1. [ ] "},
	} {
		tree, err := parseInput(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := applyAlone(tree, op); err != nil {
			t.Fatalf("with %q on the plain item %q = %v, want the box written as text", op.With, doc, err)
		}
	}
}

func TestARowQuoteDecodesACellsEscapedPipeOnce(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| A | B |\n| --- | --- |\n| x\\\\\\|z | y |\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: `x\\\|z | y`, With: "w"})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) || !strings.Contains(missing.Error(), `the cells are "x\\|z", "y"`) {
		t.Fatalf("row quote of a cell holding a backslash and a pipe = %v, want both cells named", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARowQuoteReadsEmptyAndFormattedCells(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| A | Gap | B |\n| --- | --- | --- |\n| A |  | B |\n| Item | Owner | x |\n")
	if err != nil {
		t.Fatal(err)
	}
	for find, cells := range map[string]string{
		"A | | B":                          `the cells are "A", "", "B"`,
		"*Item* | [Owner](https://x.test)": `the cells are "Item", "Owner"`,
	} {
		_, err := applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: "x"})
		var missing *ErrQuoteNotFound
		if !errors.As(err, &missing) || !strings.Contains(missing.Error(), cells) {
			t.Fatalf("row quote %q = %v, want it to name %s", find, err, cells)
		}
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "| Gap |", With: "x"})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) || strings.Contains(missing.Error(), "table cell") {
		t.Fatalf("one cell between pipes = %v, want the ordinary miss", err)
	}
}

func TestApplyOperationRowQuoteSplitsAtPipesAsARowDoes(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| Item | Owner |\n| --- | --- |\n| a\\\\ | b |\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: `Item \| Owner`, With: "x"})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) || strings.Contains(missing.Error(), "table cell") {
		t.Fatalf("quote with an escaped pipe = %v, want the ordinary miss", err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: `a\\| b`, With: "x"})
	if !errors.As(err, &missing) || !strings.Contains(missing.Error(), `the cells are "a\\", "b"`) {
		t.Fatalf("quote with a pipe after two backslashes = %v, want it read as the row's two cells", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationOutOfRangeOccurrenceNamesTheQuoteAndMatchCount(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Alpha block.\n\nAlpha block.\n")
	if err != nil {
		t.Fatal(err)
	}
	occurrence := 5
	_, err = applyAlone(tree, model.EditOp{Op: "replace", Find: "Alpha block.", With: "x", Occurrence: &occurrence})
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) || missing.Quote != "Alpha block." || missing.Matches != 2 {
		t.Fatalf("out-of-range occurrence = %v, want the quote and match count named", err)
	}
	if !strings.Contains(missing.Error(), "matches 2 places") || !strings.Contains(missing.Error(), "nearest blocks") {
		t.Fatalf("out-of-range occurrence = %q, want the match count and nearest blocks", missing.Error())
	}
}

func TestApplyOperationsTableWidthRefusalHasNoServiceProse(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| Key | Value |\n| --- | --- |\n| a | b |\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyOperations(tree, []model.EditOp{
		{Op: "insert", Markdown: "| too | many | cells |", After: "b"},
	})
	if !errors.Is(err, pmdoc.ErrTableWidth) {
		t.Fatalf("table width error = %v, want ErrTableWidth", err)
	}
	if !isEditRefusal(err) {
		t.Fatalf("table width error = %v, want isEditRefusal true", err)
	}
}

func TestApplyOperationsJudgesTableRowsAgainstTheirTable(t *testing.T) {
	t.Parallel()
	const three = "| K | V | W |\n| --- | --- | --- |\n| a | b | c |\n"
	const two = "| K | V |\n| --- | --- |\n| a | c |\n"
	for _, test := range []struct {
		name, table, markdown string
		code                  string
	}{
		{"dash row under three columns", three, "| A11 | x |\n| - | - |\n| A12 | y | z |", ""},
		{"dash row of one cell under three columns", three, "| A11 |\n| - |\n| A12 | y |", ""},
		{"dash row above a wide row", two, "| A11 | x |\n| - | - |\n| A12 | y | z |", "TABLE_WIDTH"},
		{"wide row", two, "| A11 | x |\n| A12 | y | z |", "TABLE_WIDTH"},
		{"wide row in a list's own table", two, "- | h |\n  | - |\n  | a | b |", "INVALID_OP"},
		{"wide row in a table after a heading", two, "# h | x\n| a |\n| - |\n| b | c |", "INVALID_OP"},
		{"lone pipe and U+00A0 after a wide row", two, "| A11 | x | y |\n|\u00a0", "TABLE_WIDTH"},
		{"lone pipe and U+00A0", two, "| A11 | x |\n|\u00a0", ""},
		{"dash cell and U+00A0", two, "| A11 | x |\n| --- |\u00a0", ""},
		{"wide row then a heading", two, "| a | b | c |\n# h | x", "TABLE_WIDTH"},
		{"dash row and a heading under three columns", three, "| A11 | x |\n| - | - |\n| A12 | y | z |\n# h | q", "INVALID_OP"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.table)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := applyOperations(tree, []model.EditOp{{Op: "insert", Markdown: test.markdown, After: "c"}})
			switch test.code {
			case "INVALID_OP":
				var invalid *ErrInvalidOp
				if !errors.As(err, &invalid) || errors.Is(err, pmdoc.ErrTableWidth) {
					t.Fatalf("insert = %v, want INVALID_OP and not TABLE_WIDTH", err)
				}
			case "TABLE_WIDTH":
				var invalid *ErrInvalidOp
				if !errors.Is(err, pmdoc.ErrTableWidth) || errors.As(err, &invalid) {
					t.Fatalf("insert = %v, want TABLE_WIDTH and not INVALID_OP", err)
				}
			default:
				if err != nil {
					t.Fatalf("insert = %v, want the rows stored", err)
				}
				written, _, _, err := pmdoc.ParseWritten(test.table+test.markdown+"\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pmdoc.Render(batch.tree)
				if err != nil {
					t.Fatal(err)
				}
				want, err := pmdoc.Render(written)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("insert stored %q, the document write %q", got, want)
				}
			}
		})
	}
}

func blockAskHarness(t *testing.T) (*Service, string, string, func(), func() int) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, askFixture+"\nContext ends with no drift.\n")
	service.settleRoom(artifactID, 0)
	var askID string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_artifact_id = $1 and block_id = 'decision'
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("read indexed ask: %v", err)
	}
	settle := func() { settleCurrentGeneration(t, service, artifactID) }
	askEvents := func() int {
		var count int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from events where type like 'ask.%' and payload->>'id' = $1
		`, askID).Scan(&count); err != nil {
			t.Fatalf("count ask events: %v", err)
		}
		return count
	}
	if got := askEvents(); got != 1 {
		t.Fatalf("ask events after indexing = %d, want the opened event only", got)
	}
	return service, artifactID, askID, settle, askEvents
}

func askRowState(t *testing.T, service *Service, askID string) (state string, resolutionKind *string) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state, resolution->>'kind' from asks where id = $1
	`, askID).Scan(&state, &resolutionKind); err != nil {
		t.Fatalf("read ask row: %v", err)
	}
	return state, resolutionKind
}

var editingSession = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func TestApplyOpsMovingAnOpenAskBlockKeepsItsAsk(t *testing.T) {
	t.Parallel()
	service, artifactID, askID, settle, askEvents := blockAskHarness(t)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "move", Block: "decision", After: "no drift."}}, editingSession, nil); err != nil {
		t.Fatalf("move ask block: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "Context ends with no drift.\n\n"+askFixture)
	settle()
	if state, _ := askRowState(t, service, askID); state != "open" {
		t.Fatalf("moved ask state = %q, want open", state)
	}
	if got := askEvents(); got != 1 {
		t.Fatalf("ask events after move = %d, want no retract or reopen", got)
	}
}

func TestApplyOpsMovingAnAnsweredAskBlockKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	service, artifactID, askID, settle, askEvents := blockAskHarness(t)
	answeredAt := time.Date(2026, 9, 15, 17, 37, 34, 0, time.UTC)
	change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"REST"}, At: answeredAt})
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, answeredAt
	settleTheDocumentsAsk(t, service, artifactID, change)
	const answered = `#decision state="answered" answered_by="alice" answered_at="2026-09-15T17:37:34Z" selected=["REST"]` + "\n"
	keptBlock := strings.Replace(askFixture, `multiple="false"}`, `multiple="false" state="answered" answered_by="alice" answered_at="2026-09-15T17:37:34Z"}`, 1)
	settle()
	waitForDocumentText(t, service, artifactID, keptBlock+"\nContext ends with no drift.\n")
	waitForAgentText(t, service, artifactID, askFixture+"\nContext ends with no drift.\n", answered)

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "move", Block: "decision", After: "no drift."}}, editingSession, nil); err != nil {
		t.Fatalf("move ask block: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "Context ends with no drift.\n\n"+keptBlock)
	settle()
	waitForAgentText(t, service, artifactID, "Context ends with no drift.\n\n"+askFixture, answered)
	if state, _ := askRowState(t, service, askID); state != "answered" {
		t.Fatalf("moved ask state = %q, want answered", state)
	}
	if got := askEvents(); got != 1 {
		t.Fatalf("ask events after move = %d, want no retract, reopen, or repair", got)
	}

	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	versions := latestVersionNumber(t, service, artifactID)
	var kept *ErrAnsweredAskKept
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "decision"}}, editingSession, nil); !errors.As(err, &kept) ||
		len(kept.Asks) != 1 || kept.Asks[0].Question != "Which transport?" || kept.Asks[0].RetypedTo != "" {
		t.Fatalf("an agent's delete of the answered ask block = %v, want it refused as the answered ask kept", err)
	}
	if after, err := service.Text(context.Background(), artifactID); err != nil || after != before {
		t.Fatalf("the refused delete left the document %q (%v), want it as it was, %q", after, err, before)
	}
	if after := latestVersionNumber(t, service, artifactID); after != versions {
		t.Fatalf("the refused delete left the document at version %d, want %d", after, versions)
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "decision"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("the person's delete of the answered ask block: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "Context ends with no drift.\n")
	settle()
	if state, resolution := askRowState(t, service, askID); state != "answered" || resolution != nil {
		t.Fatalf("deleted answered ask state=%q resolution=%v, want answered without a resolution", state, resolution)
	}
	if got := askEvents(); got != 1 {
		t.Fatalf("ask events after deleting an answered ask = %d, want none", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditCannotDropAnOpenAskBlockAndTheEditorsRemovalRetractsIt(t *testing.T) {
	t.Parallel()
	service, artifactID, askID, settle, askEvents := blockAskHarness(t)
	var invalidAsk *ErrInvalidAskBlock
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "decision"}}, editingSession, nil)
	if !errors.As(err, &invalidAsk) || !strings.Contains(err.Error(), "decision") {
		t.Fatalf("delete of the open ask block = %v, want it refused for the block it drops", err)
	}
	if state, _ := askRowState(t, service, askID); state != "open" {
		t.Fatalf("the refused delete left the ask %q, want it open", state)
	}

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		kept := make([]*pmdoc.Node, 0, len(tree.Children))
		for _, child := range tree.Children {
			if child.ID() == "decision" {
				continue
			}
			kept = append(kept, child)
		}
		tree.Children = kept
		return tree
	})
	waitForDocumentText(t, service, artifactID, "Context ends with no drift.\n")
	settle()
	state, resolution := askRowState(t, service, askID)
	if state != "resolved" || resolution == nil || *resolution != "retracted" {
		t.Fatalf("the removed block's ask state=%q resolution=%v, want retracted", state, resolution)
	}
	if got := askEvents(); got != 2 {
		t.Fatalf("ask events after the removal = %d, want opened and resolved", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditIsRefusedForTheOpenAsksOfTheBlocksItDropsItself(t *testing.T) {
	t.Parallel()
	const second = ":::ask{#second urgency=\"high\" multiple=\"false\"}\nWhich store?\n:::\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, askFixture+"\n"+second+"\nContext ends with no drift.\n")
	service.settleRoom(artifactID, 0)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update asks set block_id = 'gone' where block_artifact_id = $1 and block_id = 'second'
	`, artifactID); err != nil {
		t.Fatalf("point the second ask at a block the document does not hold: %v", err)
	}

	var invalidAsk *ErrInvalidAskBlock
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "decision"}}, editingSession, nil)
	if !errors.As(err, &invalidAsk) || !strings.Contains(err.Error(), "the open ask block decision,") {
		t.Fatalf("delete of the open ask block = %v, want it refused for the block it drops", err)
	}
	if strings.Contains(err.Error(), "gone") {
		t.Fatalf("the refusal = %v, want it silent about the orphan row's block, which this batch never touched", err)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "second"}}, editingSession, nil); err != nil {
		t.Fatalf("delete of a block whose ask row is not open = %v, want it taken", err)
	}
	waitForDocumentText(t, service, artifactID, askFixture+"\nContext ends with no drift.\n")
}

// If this test fails because it is brittle, delete it.
func TestApplyOperationReplaceChargesTheWriteForOneParseOfItsWith(t *testing.T) {
	t.Parallel()
	dense := strings.Repeat(")_", 30_000)
	measured := pmdoc.MeasureDocument(dense)
	if measured.TooHeavy() || 2*measured.Elements <= pmdoc.MaxDocumentElements {
		t.Fatalf("the with makes %d elements, want one parse of it under %d and two over", measured.Elements, pmdoc.MaxDocumentElements)
	}
	tree, err := parseInput("Intro.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Intro.", With: dense})
	if err != nil {
		t.Fatalf("replace with %d dense bytes = %v, want it applied", len(dense), err)
	}
	inline, err := pmdoc.ParseInline(dense, pmdoc.NewWriteBudget())
	if err != nil {
		t.Fatalf("one parse of the with = %v, want it under the element limit", err)
	}
	want := pmdoc.TextContent(&pmdoc.Node{Type: "paragraph", Children: inline})
	if got := pmdoc.TextContent(next); got != want {
		t.Fatalf("the replaced text is %d bytes, want the with's %d", len(got), len(want))
	}
}

func TestApplyOperationReplaceWithNothingEmptiesTheParagraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown string }{
		{"before a list", "Intro.\n\nBody.\n\n- a\n"},
		{"after a list", "- a\n\nBody.\n\nAfter.\n"},
		{"before a fence", "Intro.\n\nBody.\n\n```\ncode\n```\n"},
		{"after a fence", "```\ncode\n```\n\nBody.\n"},
		{"before a heading", "Intro.\n\nBody.\n\n# Title\n"},
		{"after a heading", "# Title\n\nBody.\n"},
		{"before a table", "Intro.\n\nBody.\n\n| h |\n| --- |\n| c |\n"},
		{"before indented code", "Intro.\n\nBody.\n\n    code\n"},
		{"before a rule", "Intro.\n\nBody.\n\n***\n"},
		{"between paragraphs", "Intro.\n\nBody.\n\nAfter.\n"},
		{"a blockquote's paragraph before its list", "Intro.\n\n> Body.\n>\n> - a\n"},
		{"an ask's question", "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nBody.\n\n- A\n- B\n:::\n"},
		{"a footnote definition's first paragraph of two", "x[^1]\n\n[^1]: Body.\n\n    More.\n"},
		{"a table body cell", "Intro.\n\n| h |\n| --- |\n| Body. |\n"},
		{"a footnote definition's only paragraph", "x[^1]\n\n[^1]: Body.\n"},
		{"a table header cell", "Intro.\n\n| Body. |\n| --- |\n| c |\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			var id string
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type == "paragraph" && pmdoc.TextContent(node) == "Body." {
					id = node.ID()
				}
				return true
			})
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: ""})
			if err != nil {
				t.Fatalf("replace with nothing = %v, want the paragraph emptied", err)
			}
			var emptied *pmdoc.Node
			pmdoc.Walk(next, func(node *pmdoc.Node) bool {
				if node.ID() == id {
					emptied = node
				}
				return true
			})
			if emptied == nil || emptied.Type != "paragraph" || pmdoc.TextContent(emptied) != "" {
				t.Fatalf("after replacing with nothing, block %q = %+v, want an empty paragraph", id, emptied)
			}
		})
	}
	tree, err := parseInput("Intro.\n\n--- x\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: " x", With: ""})
	if err != nil {
		t.Fatalf("replace leaving \"---\" = %v, want the text stored escaped", err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Intro.\n\n\\---\n\nAfter.\n"; markdown != want {
		t.Fatalf("replace leaving \"---\" stored %q, want %q", markdown, want)
	}
	if back, err := parseInput(markdown); err != nil || !back.Equal(next) {
		t.Fatalf("replace leaving \"---\" stored %q, which does not read back as written (%v)", markdown, err)
	}
}

func TestApplyOperationEmptyingACalloutInAFootnoteKeepsTheCallout(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("x[^1]\n\n[^1]: :::callout{#c1 kind=\"note\" title=\"T\"}\n    Body.\n    :::\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: ""})
	if err != nil {
		t.Fatalf("emptying the callout's paragraph = %v, want it taken", err)
	}
	markdown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseInput(markdown)
	if err != nil || !back.Equal(next) {
		t.Fatalf("after emptying, %q does not read back as written (%v)", markdown, err)
	}
	var references, callouts int
	pmdoc.Walk(back, func(node *pmdoc.Node) bool {
		switch node.Type {
		case "footnote_reference":
			references++
		case "callout":
			callouts++
		}
		return true
	})
	if references != 1 || callouts != 1 {
		t.Fatalf("after emptying, %q holds %d footnote references and %d callouts, want 1 and 1", markdown, references, callouts)
	}
}

func TestApplyOperationReplaceKeepsACodeSpansLineIndent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, with, code string }{
		{"after a line feed", "Intro.\n\nBody.\n\nAfter.\n", "x `a\n  b` y", "a\n  b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace with %q = %v, want it taken", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			back, err := parseInput(markdown)
			if err != nil || !back.Equal(next) {
				t.Fatalf("replace with %q stored %q, which does not read back as written (%v)", test.with, markdown, err)
			}
			var code []string
			pmdoc.Walk(back, func(node *pmdoc.Node) bool {
				for _, mark := range node.Marks {
					if node.Type == "text" && mark.Type == "inlineCode" {
						code = append(code, node.Text)
					}
				}
				return true
			})
			if len(code) != 1 || code[0] != test.code {
				t.Fatalf("replace with %q stored %q, whose code reads back %q, want %q", test.with, markdown, code, test.code)
			}
		})
	}
}

func TestApplyOperationReplaceStoresBlockSyntaxEscaped(t *testing.T) {
	t.Parallel()
	const footnote = "x[^1]\n\n[^1]: Body.\n"
	const callout = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n"
	for _, test := range []struct{ name, markdown, with, stored string }{
		{"a callout, with colons", callout, ":::", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n\\:::\n:::\n"},
		{"a paragraph, a colon line then text", "Intro.\n\nBody.\n\nAfter.\n", ":::\nb", "Intro.\n\n\\::: b\n\nAfter.\n"},
		{"a footnote definition, a colon line then text", footnote, ":::\nb", "x[^1]\n\n[^1]: \\::: b\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace with %q = %v, want it stored escaped", test.with, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.stored {
				t.Fatalf("replace with %q stored %q, want %q", test.with, markdown, test.stored)
			}
			back, err := parseInput(markdown)
			if err != nil || !back.Equal(next) {
				t.Fatalf("replace with %q stored %q, which does not read back as written (%v)", test.with, markdown, err)
			}
		})
	}
}

func TestApplyOperationInsertReadsFrontMatterOnlyAtTheStart(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		op   model.EditOp
		want string
	}{
		{"dashes after a paragraph", model.EditOp{Op: "insert", After: "Body.", Markdown: "---"}, "Intro.\n\nBody.\n\n---\n\nAfter.\n"},
		{"dashes at the end", model.EditOp{Op: "insert", After: "end", Markdown: "---"}, "Intro.\n\nBody.\n\nAfter.\n\n---\n"},
		{"a delimited block after a paragraph", model.EditOp{Op: "insert", After: "Body.", Markdown: "---\nx\n---"}, "Intro.\n\nBody.\n\n---\n\n## x\n\nAfter.\n"},
		{"front matter at the start", model.EditOp{Op: "insert", Before: "start", Markdown: "---\ntitle: T\n---"}, "---\ntitle: T\n---\n\nIntro.\n\nBody.\n\nAfter.\n"},
		{"front matter before the first block", model.EditOp{Op: "insert", Before: "Intro.", Markdown: "---\ntitle: T\n---"}, "---\ntitle: T\n---\n\nIntro.\n\nBody.\n\nAfter.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput("Intro.\n\nBody.\n\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			next, err := applyAlone(tree, test.op)
			if err != nil {
				t.Fatalf("insert %q = %v", test.op.Markdown, err)
			}
			if markdown, err := renderTree(next); err != nil || markdown != test.want {
				t.Fatalf("after inserting %q = %q (%v), want %q", test.op.Markdown, markdown, err, test.want)
			}
		})
	}
	opening := map[string]string{}
	for _, markdown := range []string{"---", "***"} {
		tree, err := parseInput("Intro.\n\nBody.\n\nAfter.\n")
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		next, err := applyAlone(tree, model.EditOp{Op: "insert", Before: "start", Markdown: markdown})
		if err != nil {
			t.Fatalf("insert %q at the start = %v", markdown, err)
		}
		if opening[markdown], err = renderTree(next); err != nil {
			t.Fatal(err)
		}
	}
	if opening["---"] != opening["***"] {
		t.Fatalf("inserting `---` at the start = %q, want what `***` writes, %q", opening["---"], opening["***"])
	}
}

func TestApplyOperationInsertIntoAnEmptyDocumentTakesItsPlace(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"The problem.",
		"## Problem\n\nAgents retry forever.\n",
		"- one\n- two\n",
		"---\ntitle: x\n---\n\nBody text.\n",
	} {
		for _, op := range []model.EditOp{
			{Op: "insert", After: "start", Markdown: markdown},
			{Op: "insert", Before: "start", Markdown: markdown},
			{Op: "insert", After: "end", Markdown: markdown},
			{Op: "insert", Before: "end", Markdown: markdown},
		} {
			tree, err := parseInput("")
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			next, err := applyAlone(tree, op)
			if err != nil {
				t.Fatalf("insert %#v into an empty document: %v", op, err)
			}
			got, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			written, err := parseInput(markdown)
			if err != nil {
				t.Fatal(err)
			}
			want, err := renderTree(written)
			if err != nil {
				t.Fatal(err)
			}
			if got != want || len(next.Children) != len(written.Children) {
				t.Fatalf("insert %#v into an empty document = %q with %d blocks, want %q alone", op, got, len(next.Children), want)
			}
		}
	}
}

func TestReplacementBrokePassesAPanicOnAsAnError(t *testing.T) {
	t.Parallel()
	before, err := pmdoc.Parse("Intro.\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	after, err := pmdoc.Parse("Intro.\n\nChanged.\n")
	if err != nil {
		t.Fatal(err)
	}
	panicked := fmt.Errorf("%w: reading markdown: boom", pmdoc.ErrPanic)
	match := pmdoc.Range{From: 9, To: 14}
	for _, test := range []struct {
		name  string
		check func(*pmdoc.Node) error
	}{
		{"before the write", func(*pmdoc.Node) error { return panicked }},
		{"after the write", func(block *pmdoc.Node) error {
			if block == after.Children[1] {
				return panicked
			}
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			valid, err := pmdoc.ValidateDocument(before, "BlockIndexes")
			if err != nil {
				t.Fatal(err)
			}
			found, err := matchedBlocks(valid, match)
			if err != nil {
				t.Fatal(err)
			}
			block, broke, err := replacementBroke(before, after, found, test.check)
			if block != -1 || broke != nil || !errors.Is(err, pmdoc.ErrPanic) {
				t.Fatalf("replacementBroke = (%d, %v, %v), want an ErrPanic error and no verdict", block, broke, err)
			}
		})
	}
}

func TestADeleteWhoseFindSelectsAListItemRemovesTheItem(t *testing.T) {
	t.Parallel()
	const kept = "- **2026-11-18, 16:00Z to 17:00Z** (run between the clock reads 2026-11-18T17:00:20Z and 17:11:38Z): kept.\n"
	const plan = "Plan:\n\n1. **First** step, to keep.\n2. **Second** step, to delete.\n\nAfter.\n"
	const log = "## Hours\n\n" +
		"- **2026-11-17, 00:00Z to 01:00Z** (run between the clock reads 2026-11-17T01:00:20Z and 01:11:38Z, clone at `491a02af`): nothing new.\n" +
		"- **2026-11-17, 01:00Z to 02:00Z** (run between the clock reads 2026-11-17T02:00:12Z and 02:09:40Z): two pull requests merged.\n" +
		"  - **4400** merged at 03:15Z.\n" +
		"  - **4427** merged at 05:12Z.\n" +
		kept + "\n" + plan
	for _, test := range []struct {
		name string
		ops  []model.EditOp
		want string
	}{
		{
			name: "two items with bold leads, one holding a nested list",
			ops: []model.EditOp{
				{Op: "delete", Find: "- **2026-11-17, 00:00Z to 01:00Z**"},
				{Op: "delete", Find: "- **2026-11-17, 01:00Z to 02:00Z**"},
			},
			want: "## Hours\n\n" + kept + "\n" + plan,
		},
		{
			name: "every item of the list",
			ops: []model.EditOp{
				{Op: "delete", Find: "- **2026-11-17, 00:00Z to 01:00Z**"},
				{Op: "delete", Find: "- **2026-11-17, 01:00Z to 02:00Z**"},
				{Op: "delete", Find: "- **2026-11-18, 16:00Z to 17:00Z**"},
			},
			want: "## Hours\n\n" + plan,
		},
		{
			name: "an ordered item under another number",
			ops:  []model.EditOp{{Op: "delete", Find: "5. **Second**"}},
			want: strings.TrimSuffix(log, plan) + "Plan:\n\n1. **First** step, to keep.\n\nAfter.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(log)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := applyOperations(tree, test.ops)
			if err != nil {
				t.Fatalf("deletes by list marker = %v, want them applied", err)
			}
			if markdown, err := renderTree(batch.tree); err != nil || markdown != test.want {
				t.Fatalf("after the deletes = %q, %v; want %q", markdown, err, test.want)
			}
		})
	}
}

func TestAReplaceWhoseFindSelectsAnItemByItsBoldLead(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("**Lead** in a paragraph.\n\n- **Lead** of the item.\n")
	if err != nil {
		t.Fatal(err)
	}
	var ambiguous *pmdoc.ErrTargetAmbiguous
	if _, _, err := pmdoc.NewQuoteFinder(tree).FindSpelling("- **Lead**", nil); !errors.As(err, &ambiguous) {
		t.Fatalf("the find read as markdown = %v, want it to match the bold text in both blocks", err)
	}
	out, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "- **Lead**", With: "- **First**"})
	if err != nil {
		t.Fatalf("replace of an item's bold lead by its marker = %v, want it applied", err)
	}
	if markdown, err := renderTree(out); err != nil || markdown != "**Lead** in a paragraph.\n\n- **First** of the item.\n" {
		t.Fatalf("after the replace = %q, %v; want the item's lead replaced and the paragraph's kept", markdown, err)
	}
}

func newEntries(count int) string {
	var entries strings.Builder
	for hour := range count {
		fmt.Fprintf(&entries, "- **2026-11-18, %02d:00Z** new entry %d.\n", hour, hour)
	}
	return entries.String()
}

func TestAnInsertBesideABlockALaterOperationDeletesKeepsItsBlocks(t *testing.T) {
	t.Parallel()
	inserted := newEntries(16)
	const lists = "Intro.\n\n- old one\n- old two\n\nAfter.\n"
	const requirement = ":::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n"
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\nNote body.\n:::\n\nAfter.\n"
	for _, test := range []struct {
		name, markdown string
		ops            func(first string) []model.EditOp
		want           string
	}{
		{
			name:     "a list inserted after a list's own block",
			markdown: lists,
			ops: func(string) []model.EditOp {
				return []model.EditOp{{Op: "insert", After: "block:{list}", Markdown: inserted}, {Op: "delete", Block: "{list}"}}
			},
			want: "Intro.\n\n" + inserted + "\nAfter.\n",
		},
		{
			name:     "a list inserted before a list's own block",
			markdown: lists,
			ops: func(string) []model.EditOp {
				return []model.EditOp{{Op: "insert", Before: "block:{list}", Markdown: inserted}, {Op: "delete", Block: "{list}"}}
			},
			want: "Intro.\n\n" + inserted + "\nAfter.\n",
		},
		{
			name:     "a list inserted after an item's text",
			markdown: lists,
			ops: func(string) []model.EditOp {
				return []model.EditOp{{Op: "insert", After: "old two", Markdown: inserted}, {Op: "delete", Block: "{list}"}}
			},
			want: "Intro.\n\n" + inserted + "\nAfter.\n",
		},
		{
			name:     "a paragraph inserted into a requirement",
			markdown: requirement,
			ops: func(first string) []model.EditOp {
				return []model.EditOp{
					{Op: "insert", After: "The read succeeds.", Markdown: "It answers within a second."},
					{Op: "delete", Block: first},
				}
			},
			want: "It answers within a second.\n\nAfter.\n",
		},
		{
			name:     "a requirement written into a callout, moved once the callout is deleted",
			markdown: callout,
			ops: func(first string) []model.EditOp {
				return []model.EditOp{
					{Op: "insert", After: "Note body.", Markdown: ":::requirement{#r9}\nThe read succeeds.\n:::"},
					{Op: "delete", Block: first},
					{Op: "move", Block: "r9", After: "After."},
				}
			},
			want: "After.\n\n:::requirement{#r9}\nThe read succeeds.\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			first := tree.Children[0].ID()
			list := tree.Children[1].ID()
			ops := test.ops(first)
			for index := range ops {
				ops[index].After = strings.ReplaceAll(ops[index].After, "{list}", list)
				ops[index].Before = strings.ReplaceAll(ops[index].Before, "{list}", list)
				ops[index].Block = strings.ReplaceAll(ops[index].Block, "{list}", list)
			}
			batch, err := applyOperations(tree, ops)
			if err != nil {
				t.Fatalf("insert, then delete = %v, want both applied", err)
			}
			if markdown, err := renderTree(batch.tree); err != nil || markdown != test.want {
				t.Fatalf("after the insert and the delete = %q, %v; want %q", markdown, err, test.want)
			}
		})
	}
}

func TestADeleteTakesTheBlocksAnEarlierReplaceWroteInsideItsBlock(t *testing.T) {
	t.Parallel()
	const requirement = ":::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n"
	for _, test := range []struct {
		name, markdown string
		ops            func(first string) []model.EditOp
	}{
		{
			name:     "a requirement a replace rewrote under its own id",
			markdown: requirement,
			ops: func(string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "The read succeeds.", With: ":::requirement{#r1}\nThe read fails.\n:::"},
					{Op: "delete", Block: "r1"},
				}
			},
		},
		{
			name:     "a paragraph a replace wrote into a callout",
			markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\nNote body.\n:::\n\nAfter.\n",
			ops: func(string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "Note body.", With: "Note body.\n\nSecond."},
					{Op: "delete", Block: "c1"},
				}
			},
		},
		{
			name:     "a heading a replace wrote into a quote",
			markdown: "> Quoted words.\n\nAfter.\n",
			ops: func(first string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "Quoted words.", With: "## Heading"},
					{Op: "delete", Block: first},
				}
			},
		},
		{
			name:     "a replace that keeps its paragraph's id",
			markdown: requirement,
			ops: func(string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "succeeds", With: "fails"},
					{Op: "delete", Block: "r1"},
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			first := tree.Children[0].ID()
			batch, err := applyOperations(tree, test.ops(first))
			if err != nil {
				t.Fatalf("replace, then delete = %v, want both applied", err)
			}
			if markdown, err := renderTree(batch.tree); err != nil || markdown != "After.\n" {
				t.Fatalf("after the replace and the delete = %q, %v; want %q", markdown, err, "After.\n")
			}
		})
	}
}

func TestADeleteKeepsTheBlocksAnEarlierMoveWroteInsideIt(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("- moved one\n\nIntro.\n\n- old one\n- old two\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	item := tree.Children[0].Children[0].ID()
	list := tree.Children[2].ID()
	if item == "" || list == "" || tree.Children[2].Type != "bullet_list" {
		t.Fatalf("the fixture parsed as %d blocks, item %q, list %q", len(tree.Children), item, list)
	}
	batch, err := applyOperations(tree, []model.EditOp{
		{Op: "move", Block: item, After: "old two"},
		{Op: "delete", Block: list},
	})
	if err != nil {
		t.Fatalf("move, then delete = %v, want both applied", err)
	}
	if markdown, err := renderTree(batch.tree); err != nil || markdown != "Intro.\n\n- moved one\n\nAfter.\n" {
		t.Fatalf("after the move and the delete = %q, %v; want %q", markdown, err, "Intro.\n\n- moved one\n\nAfter.\n")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOperationWhoseTargetAnEarlierOperationRemovedIsRefused(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("# Plan\n\nIntro.\n\nBody.\n\n- Parent\n  - Child\n\n| Key | Value |\n| --- | --- |\n| a | b |\n| c | d |\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	list := tree.Children[3].ID()
	parent := tree.Children[3].Children[0].ID()
	child := tree.Children[3].Children[0].Children[1].Children[0].ID()
	table := tree.Children[4].ID()
	if tree.Children[3].Type != "bullet_list" || tree.Children[4].Type != "table" || child == "" {
		t.Fatalf("the fixture parsed as %s, %s, child %q", tree.Children[3].Type, tree.Children[4].Type, child)
	}
	const quoteRule = `quotes match the block text as rendered (inline markdown is tolerated; use "heading:<title>", "block:<id>", "start", or "end" as insert and move anchors)`
	for name, test := range map[string]struct {
		ops        []model.EditOp
		code, want string
	}{
		"an insert after a block an earlier delete removed": {
			ops:  []model.EditOp{{Op: "delete", Block: list}, {Op: "insert", After: "block:" + list, Markdown: "New."}},
			code: "TARGET_NOT_FOUND",
			want: `operation 1: block "` + list + `" is not in the document. Anchor by quote instead: write the text of that block in after, in place of "block:` + list + `".`,
		},
		"a delete of a block an earlier delete removed with the block holding it": {
			ops:  []model.EditOp{{Op: "delete", Block: parent}, {Op: "delete", Block: child}},
			code: "INVALID_OP",
			want: `operation 1: invalid document operation field "block": block "` + child + `" was removed by operation 0 as a cascade of delete {block:"` + parent + `"}; remove it from the atomic batch`,
		},
		"a move of a block an earlier delete removed": {
			ops:  []model.EditOp{{Op: "delete", Block: list}, {Op: "move", Block: child, After: "Intro."}},
			code: "INVALID_OP",
			want: `operation 1: invalid document operation field "block": block "` + child + `" was removed by operation 0 as a cascade of delete {block:"` + list + `"}; remove it from the atomic batch`,
		},
		"a row delete in a table an earlier delete removed": {
			ops:  []model.EditOp{{Op: "delete", Block: table}, {Op: "delete_row", Block: table, Index: json.RawMessage("1")}},
			code: "INVALID_OP",
			want: `operation 1: invalid document operation field "block": block "` + table + `" was removed by operation 0 with delete {block:"` + table + `"}; remove it from the atomic batch`,
		},
		"a find whose text an earlier replace took away": {
			ops:  []model.EditOp{{Op: "replace", Find: "Body.", With: "Text."}, {Op: "replace", Find: "Body.", With: "Words."}},
			code: "TARGET_NOT_FOUND",
			want: `operation 1: quote "Body." not found; ` + quoteRule + `; nearest blocks: "Plan" | "Intro." | "Text."`,
		},
		"an insert before text an earlier delete removed": {
			ops:  []model.EditOp{{Op: "replace", Find: "After.", With: "Then."}, {Op: "delete", Find: "Intro."}, {Op: "insert", Before: "Intro.", Markdown: "New."}},
			code: "TARGET_NOT_FOUND",
			want: `operation 2: quote "Intro." not found; ` + quoteRule + `; nearest blocks: "Plan" | "Body." | "Parent"`,
		},
		"an insert after a heading an earlier delete removed": {
			ops:  []model.EditOp{{Op: "delete", Find: "# Plan"}, {Op: "insert", After: "heading:Plan", Markdown: "New."}},
			code: "TARGET_NOT_FOUND",
			want: `operation 1: heading anchor "Plan" not found; the document has no headings`,
		},
		"an item an earlier delete removed with the item holding it": {
			ops:  []model.EditOp{{Op: "delete", Find: "- Parent"}, {Op: "delete", Find: "- Child"}},
			code: "TARGET_NOT_FOUND",
			want: `operation 1: quote "- Child" not found; a leading list marker is no text the item holds: it selects an item of a bullet list, its number not matched, whose text starts with the rest; quote the item's text without the marker ("Child") to match it anywhere; nearest blocks: "Plan" | "Intro." | "Body."`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			batch, err := applyOperations(tree, test.ops)
			var invalid *ErrInvalidOp
			code := ""
			switch {
			case errors.As(err, &invalid):
				code = "INVALID_OP"
			case errors.Is(err, pmdoc.ErrTargetNotFound):
				code = "TARGET_NOT_FOUND"
			}
			if code != test.code || !isEditRefusal(err) || batch.tree != nil {
				t.Fatalf("the batch = %v (code %q), tree %v; want it refused %s", err, code, batch.tree, test.code)
			}
			if err.Error() != test.want {
				t.Fatalf("refusal = %q, want %q", err, test.want)
			}
		})
	}
}

func TestABatchChangesNoBlockItsOperationsDoNotName(t *testing.T) {
	t.Parallel()
	const document = "# Plan\n\nIntro paragraph.\n\n- a one\n- a two\n\n" +
		":::requirement{#r1}\nThe read succeeds.\n:::\n\n" +
		"Replace me here.\n\n" +
		"- **2026-11-17, 00:00Z** first hour.\n- **2026-11-17, 01:00Z** second hour.\n  - nested note.\n- **2026-11-18, 16:00Z** kept hour.\n\n" +
		":::callout{#c1 kind=\"note\" title=\"T\"}\nNote body.\n:::\n\n" +
		"Between.\n\n- m one\n- m two\n\n" +
		":::requirement{#r2}\nThe write succeeds.\n:::\n\n" +
		"1. first\n2. second\n\nMove me.\n\n## Tail\n\nOutro.\n"
	tree, err := parseInput(document)
	if err != nil {
		t.Fatal(err)
	}
	id := func(index int) string {
		return tree.Children[index].ID()
	}
	if len(tree.Children) != 14 || tree.Children[8].Type != "bullet_list" || tree.Children[11].Type != "paragraph" {
		t.Fatalf("the fixture parsed as %d blocks", len(tree.Children))
	}
	inserted := newEntries(16)
	batch, err := applyOperations(tree, []model.EditOp{
		{Op: "insert", After: "block:" + id(8), Markdown: inserted},
		{Op: "delete", Block: id(8)},
		{Op: "delete", Find: "- **2026-11-17, 00:00Z**"},
		{Op: "delete", Find: "- **2026-11-17, 01:00Z**"},
		{Op: "replace", Find: "Replace me", With: "Replaced"},
		{Op: "insert", After: "The read succeeds.", Markdown: "It answers within a second."},
		{Op: "delete", Block: "r2"},
		{Op: "move", Block: id(11), After: "heading:Plan"},
	})
	if err != nil {
		t.Fatalf("the batch = %v, want it applied", err)
	}
	unnamed := []int{1, 2, 6, 7, 10, 12, 13}
	beforeMarkdown, beforeOffsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	afterMarkdown, afterOffsets, err := renderTreeWithOffsets(batch.tree)
	if err != nil {
		t.Fatal(err)
	}
	written := func(markdown string, offsets []pmdoc.BlockOffset, blockID string) (string, bool) {
		for _, offset := range offsets {
			if offset.ID == blockID {
				return markdown[offset.From:offset.To], true
			}
		}
		return "", false
	}
	at := make(map[string]int, len(batch.tree.Children))
	for index, block := range batch.tree.Children {
		at[block.ID()] = index
	}
	last := -1
	for _, index := range unnamed {
		blockID := id(index)
		place, held := at[blockID]
		if !held {
			t.Fatalf("block %d (%s %q) is gone from %q", index, tree.Children[index].Type, blockID, afterMarkdown)
		}
		if !batch.tree.Children[place].EqualWithBlockIDs(tree.Children[index]) {
			t.Fatalf("block %d (%s %q) changed: %#v, want %#v", index, tree.Children[index].Type, blockID, batch.tree.Children[place], tree.Children[index])
		}
		was, _ := written(beforeMarkdown, beforeOffsets, blockID)
		is, _ := written(afterMarkdown, afterOffsets, blockID)
		if was == "" || is != was {
			t.Fatalf("block %d (%s %q) is written %q, want %q", index, tree.Children[index].Type, blockID, is, was)
		}
		if place <= last {
			t.Fatalf("block %d (%s %q) stands at %d, before the block before it in the document (at %d)", index, tree.Children[index].Type, blockID, place, last)
		}
		last = place
	}
	for _, want := range []string{inserted, "The read succeeds.\n\nIt answers within a second.\n"} {
		if !strings.Contains(afterMarkdown, want) {
			t.Fatalf("the document after the batch = %q, want it to hold %q", afterMarkdown, want)
		}
	}
	for _, gone := range []string{"m one", "m two", "first hour", "second hour", "nested note", "The write succeeds.", "Replace me"} {
		if strings.Contains(afterMarkdown, gone) {
			t.Fatalf("the document after the batch = %q, want %q gone", afterMarkdown, gone)
		}
	}
	if !strings.HasPrefix(afterMarkdown, "# Plan\n\nMove me.\n\nIntro paragraph.\n") || !strings.Contains(afterMarkdown, "- **2026-11-18, 16:00Z** kept hour.\n") || !strings.Contains(afterMarkdown, "Replaced here.") {
		t.Fatalf("the document after the batch = %q, want the move, the kept hour and the replace written", afterMarkdown)
	}
}

func applyAlone(tree *pmdoc.Node, op model.EditOp) (*pmdoc.Node, error) {
	batch, err := applyOperations(tree, []model.EditOp{op})
	if err != nil {
		return nil, err
	}
	return batch.tree, nil
}

// If this test fails because it is brittle, delete it.
func TestAFindReachesASpaceAtABlocksEndThatDocReadPrintsAsAnEntity(t *testing.T) {
	t.Parallel()
	const replaced = "REPLACED."
	fixtures := map[string]string{}
	for _, name := range []string{"one-list.md", "alternating-lists.md"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "trailing-space", name))
		if err != nil {
			t.Fatal(err)
		}
		fixture := string(raw)
		tree, err := parseInput(fixture)
		if err != nil {
			t.Fatal(err)
		}
		if markdown, err := renderTree(tree); err != nil || markdown != fixture {
			t.Fatalf("%s reads back as %q (%v), want it as captured, %q", name, markdown, err, fixture)
		}
		fixtures[name] = fixture
	}
	noMark := quotedListItem(t, fixtures["one-list.md"], "- The rye starter is fed at midnight and at noon.")
	bold := quotedListItem(t, fixtures["alternating-lists.md"], "- **2031-06-10, 02:20Z, 03:30Z and 05:55Z:")
	for _, item := range []listItemQuote{noMark, bold} {
		if !strings.HasSuffix(item.line, "&#32;") {
			t.Fatalf("the fixture prints %q, want it ending in &#32;", item.line)
		}
	}
	stored := strings.TrimSuffix(bold.stored, " ")
	boldSpan, _, _ := strings.Cut(strings.TrimPrefix(bold.line, "- **"), "**")
	plain := quotedListItem(t, fixtures["one-list.md"], "- Sweep the flour bin")
	boldPlain := quotedListItem(t, fixtures["one-list.md"], "- **Every loaf cools for an hour")
	boldStarred := quotedListItem(t, fixtures["alternating-lists.md"], "* **2031-06-10, 01:45Z:")
	for _, test := range []struct {
		name    string
		item    listItemQuote
		find    string
		want    string
		reaches bool
		crosses bool
	}{
		{"block A, with no inline mark, as doc-read prints it, ending &#32;", noMark, noMark.printed, "- REPLACED.", true, false},
		{"block A, ending in a plain space", noMark, noMark.bare + " ", "- REPLACED.", true, false},
		{"block A, with no trailing part", noMark, noMark.bare, "- REPLACED.&#32;", false, false},
		{"block B, opening with bold, as doc-read prints it, ending &#32;", bold, bold.printed, "- REPLACED.", true, false},
		{"block B, ending in a plain space", bold, bold.bare + " ", "- REPLACED.", true, false},
		{"block B, with no trailing part", bold, bold.bare, "- REPLACED.&#32;", false, false},
		{"block B's stored text, ending in a plain space", bold, stored + " ", "- REPLACED.", true, true},
		{"block B's stored text, ending &#32;", bold, stored + "&#32;", "- REPLACED.", true, true},
		{"control: no inline mark and no end space", plain, plain.printed, "- REPLACED.", false, false},
		{"control: opening with bold, no end space", boldPlain, boldPlain.printed, "- REPLACED.", false, false},
		{"control: opening with bold in a * list, no end space", boldStarred, boldStarred.printed, "* REPLACED.", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.item.fixture)
			if err != nil {
				t.Fatal(err)
			}
			find := test.find
			if test.crosses {
				_, err := applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: replaced})
				var crossed *ErrFindCrossesSpan
				if !errors.As(err, &crossed) || crossed.Crossing != pmdoc.CrossesEdge || !strings.Contains(err.Error(), fmt.Sprintf("the bold span %q", boldSpan)) || crossed.Own.Quote == "" {
					t.Fatalf("replace of the stored text = %v, want it refused as crossing the edge of the bold span %q, naming the find that keeps the text", err, boldSpan)
				}
				if markdown, err := renderTree(tree); err != nil || markdown != test.item.fixture {
					t.Fatalf("the refused replace left %q (%v), want the document as it was", markdown, err)
				}
				find = crossed.Own.Quote
			}
			ending := find[len(find)-24:]
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: find, With: replaced})
			if err != nil {
				t.Errorf("replace of the find ending %q: %v", ending, err)
			} else if markdown, err := renderTree(next); err != nil {
				t.Fatal(err)
			} else {
				t.Logf("replace of the find ending %q wrote %q", ending, lineHolding(markdown, replaced))
				if want := strings.Replace(test.item.fixture, test.item.line, test.want, 1); markdown != want {
					t.Errorf("replace of the find ending %q wrote %q, want %q, the rest as it was:\n%s", ending, lineHolding(markdown, replaced), test.want, markdown)
				}
			}
			if !test.reaches {
				return
			}
			next, err = applyAlone(tree, model.EditOp{Op: "delete", Find: find})
			if err != nil {
				t.Fatalf("delete of the find ending %q: %v", ending, err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if want := slices.DeleteFunc(paragraphContents(tree), func(text string) bool { return text == test.item.stored }); !slices.Equal(paragraphContents(next), want) || strings.Contains(markdown, "&#32;") {
				t.Errorf("delete of the find ending %q left %q, want every block but this one, with no space left of it", ending, markdown)
			} else {
				t.Logf("delete of the find ending %q removed the block", ending)
			}
		})
	}
}

type listItemQuote struct {
	fixture, line string
	printed, bare string
	stored        string
}

func quotedListItem(t *testing.T, fixture, opening string) listItemQuote {
	t.Helper()
	for _, line := range strings.Split(fixture, "\n") {
		if !strings.HasPrefix(line, opening) {
			continue
		}
		printed := line[len("- "):]
		item := listItemQuote{fixture: fixture, line: line, printed: printed, bare: strings.TrimSuffix(printed, "&#32;")}
		tree, err := parseInput(fixture)
		if err != nil {
			t.Fatal(err)
		}
		words := strings.ReplaceAll(item.bare, "**", "")
		for _, text := range paragraphContents(tree) {
			if strings.HasPrefix(text, words[:20]) {
				item.stored = text
			}
		}
		if item.stored == "" {
			t.Fatalf("no paragraph of the fixture holds %q", words)
		}
		return item
	}
	t.Fatalf("no line of the fixture opens with %q", opening)
	return listItemQuote{}
}

func paragraphContents(tree *pmdoc.Node) []string {
	var texts []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" {
			texts = append(texts, pmdoc.TextContent(node))
		}
		return true
	})
	return texts
}

func lineHolding(markdown, text string) string {
	for _, line := range strings.Split(markdown, "\n") {
		if strings.Contains(line, text) {
			return line
		}
	}
	return ""
}
