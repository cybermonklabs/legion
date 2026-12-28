package docs

// The edit-cost tests of one agent edit: what a committed edit
// stores, what it refuses and what it leaves behind, each row's answer compared with the answer
// this tree's own operations give on the same document, so a row that keeps a behaviour passes in
// both trees. The rows that measure allocation live beside this file in
// agent_edit_alloc_test.go, which the race build leaves out.
//
// job.sh classifies these as parity, new-behaviour or probe-specific tests in its verdict table.
// Reflection through readBlockWork and callServiceHookForTest keeps copied test source
// compilable in comparison checkouts without the probe methods.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// editCostActor is who every measured edit is made by: an agent's session, as the edits route's
// caller is. editCostBrowser is the person whose browser commits a row makes.
var (
	editCostActor   = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	editCostBrowser = model.Actor{Kind: "user", ID: "alice"}
)

// editCostRoom is a service holding markdown as its document, settling only where a row asks
// (stagedAhead), so no settlement writes a version between a row's edit and its reading.
func editCostRoom(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, markdown)
	return service, artifactID
}

// editCostApply runs ops as the edits route runs them: ApplyOps and, where the batch changed the
// document, the version the route names after it, in one joined transaction (api/artifacts.go's
// applyEdits).
func editCostApply(service *Service, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition) (EditOutcome, error) {
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(ctx, artifactID, ops, editCostActor, precondition)
		if err != nil || !outcome.Changed {
			return err
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	})
	return outcome, err
}

// editCostAnswerOf is what this tree's own operations make of tree: the tree they leave and its
// whole render, or the refusal they or that render give. It is the answer every row of a parity
// test is held to, made by the test out of the document the row's edit met, so no row takes its
// expectation from the path it measures. The tree comes back beside the markdown because a
// document holding a node markdown cannot spell - a front-matter node that is not the first
// block, a code block whose language holds a line feed - is not the document a parse of that
// markdown would make, and a row that compares tokens compares the trees'.
func editCostAnswerOf(t *testing.T, tree *pmdoc.Node, ops ...model.EditOp) (*pmdoc.Node, string, error) {
	t.Helper()
	for index, op := range ops {
		out, err := applyAlone(tree, op)
		if err != nil {
			return nil, "", fmt.Errorf("operation %d: %w", index, err)
		}
		tree = out
	}
	markdown, err := documentMarkdown(tree)
	if err != nil {
		return nil, "", err
	}
	return tree, markdown, nil
}

// editCostAnswer is editCostAnswerOf on the document markdown holds.
func editCostAnswer(t *testing.T, markdown string, ops ...model.EditOp) (string, error) {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse the document the row edits: %v", err)
	}
	_, rendered, answerErr := editCostAnswerOf(t, tree, ops...)
	return rendered, answerErr
}

// editCostStoredText is the markdown of the document the store holds, read and rendered by the
// test itself (persistedProofTree).
func editCostStoredText(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	markdown, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
	if err != nil {
		t.Fatalf("render the stored document: %v", err)
	}
	return markdown
}

// editCostStoredTextIs fails unless the store comes to hold want. A warm write publishes into
// its room, whose append reaches the store after the transaction commits, so a row that holds
// the stored document to what its edit wrote waits for that append (docs/testing.md, "A document
// test that waits for a room's appends").
func editCostStoredTextIs(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	waitForPersistedProofText(t, service.store, artifactID, want)
}

// editCostFrontMatter is a front-matter block a row puts at the start of its document, which the
// parse reads only there.
const editCostFrontMatter = "---\ntitle: a spec\n---\n\n"

// A guarded edit - one of a document whose touched blocks other blocks can read differently -
// answers what this tree's own operations answer on the same document, and stores their bytes
// (editCostGuardedRows, every splice decline).
// Work assertions on these fixtures belong to TestAgentEditsTouchOnlyTheirBlocks; this test
// checks the stored bytes, read-back and refusals independently of recorder availability.
//
// Each row names the document it edits and the operation it sends, and holds the service to the
// answer editCostAnswer makes of the same document out of the same operations: the stored bytes
// and the read-back where the operation is taken, the refusal and no new version where it is not.
func TestAGuardedEditRendersWholeAndSaysSo(t *testing.T) {
	t.Parallel()
	for _, row := range editCostGuardedRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, met := row.room(t)
			before, err := documentMarkdown(met)
			if err != nil {
				t.Fatalf("render the document the row edits: %v", err)
			}
			versions := latestVersionNumber(t, service, artifactID)
			left, want, wantErr := editCostAnswerOf(t, met, row.ops...)

			outcome, err := editCostApply(service, artifactID, row.ops, nil)
			if (err != nil) != (wantErr != nil) {
				t.Fatalf("the edit answered %v, want %v: the answer this tree's own operations give on the same document", err, wantErr)
			}
			if err != nil {
				if got, want := editCostRefusalClass(err), editCostRefusalClass(wantErr); got != want {
					t.Fatalf("the edit was refused as %s, want %s, the refusal this tree's own operations give", got, want)
				}
				if now := latestVersionNumber(t, service, artifactID); now != versions {
					t.Fatalf("the refused edit left version %d, want the document at version %d", now, versions)
				}
				if held := documentText(t, service, artifactID); held != before {
					t.Fatalf("the refused edit left %d bytes of markdown, want the %d bytes it met", len(held), len(before))
				}
				return
			}
			editCostStoredTextIs(t, service, artifactID, want)
			if outcome.Written == "" {
				t.Fatal("the edit read nothing back, want the lines of what it wrote")
			}
			number := latestVersionNumber(t, service, artifactID)
			if number != versions+1 {
				t.Fatalf("the edit left version %d, want version %d", number, versions+1)
			}
			if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
				t.Fatalf("version %d holds %q, want %q", number, stored, want)
			}
			token, err := nodeToken(left)
			if err != nil {
				t.Fatalf("token of the document the operations left: %v", err)
			}
			if outcome.Token != token {
				t.Fatalf("the edit answered token %q, want %q, the token of the document its operations left", outcome.Token, token)
			}
		})
	}
}

// editCostRefusalClass is how a refusal reads to the caller that made the edit: the field a
// refused operation names with its reason, the bound a growth refusal names, the schema, or the
// words themselves. Two paths that refuse one edit for one reason answer the same class, whatever
// context each wrapped its error in.
func editCostRefusalClass(err error) string {
	if err == nil {
		return "taken"
	}
	var op *ErrInvalidOp
	if errors.As(err, &op) {
		return fmt.Sprintf("an invalid operation on %q: %s", op.Field, op.Reason)
	}
	var missing *ErrQuoteNotFound
	if errors.As(err, &missing) {
		return "a quote the document does not hold"
	}
	var spanning *ErrQuoteSpansBlocks
	if errors.As(err, &spanning) {
		return "a quote spanning blocks"
	}
	switch {
	case IsTooLarge(err):
		return "a document too large"
	case errors.Is(err, ErrDocOutsideSchema), errors.Is(err, ErrDocSchema):
		return "a document outside the schema"
	}
	return err.Error()
}

// editCostGuardedRow is one case of the list of splice declines: the document the row edits, as
// markdown or as the tree a row seeds whose table's spans the document must hold unpadded, and the
// operations sent to it. splices says the splice takes the row's edit - the row's document holds
// text the renderer writes as it stands that reads back at its place, which the narrowed
// verbatim-text rule splices beside, or the row's change is none of the splice's declines
// (layout_splice.go) though it stands beside one - and cause names the whole-render cause the
// recorder must report, "" when any cause will do.
type editCostGuardedRow struct {
	name     string
	markdown string
	tree     *pmdoc.Node
	ops      []model.EditOp
	splices  bool
	cause    string
}

// room is the row's service, its document, and the tree the row's edit meets.
func (row editCostGuardedRow) room(t *testing.T) (*Service, string, *pmdoc.Node) {
	t.Helper()
	if row.tree != nil {
		service, artifactID := editCostTreeRoom(t, row.tree)
		return service, artifactID, row.tree
	}
	service, artifactID := editCostRoom(t, row.markdown)
	met, err := parseInput(documentText(t, service, artifactID))
	if err != nil {
		t.Fatalf("parse the document the row's edit meets: %v", err)
	}
	return service, artifactID, met
}

// editCostTreeRoom is a service whose document holds tree, written as the document's whole
// history rather than parsed from markdown (encodeDocumentTree, as newColdBenchmarkDocument
// seeds one), so a table reaches the store with its spans as a browser left them: the cells one
// render pads are that render's, not the document's.
func editCostTreeRoom(t *testing.T, tree *pmdoc.Node) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	pmdoc.EnsureBlockIDs(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the row's document: %v", err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store the row's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	return service, artifactID
}

// editCostGuardedRows is the whole list of splice declines: each case the splice declines for, and
// the verbatim-text cases the narrowed rule settles. Each row names the shape that makes the
// document one whose touched blocks other blocks can read differently; what the test holds the
// service to is the answer of this tree's own operations.
func editCostGuardedRows() []editCostGuardedRow {
	const body = "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"
	replaceAlpha := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
	replaceBravo := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
	rows := []editCostGuardedRow{
		{
			name:     "a footnote label added",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n[^note]: The note the document already holds.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "the words the edit rewrites", With: "a call [^note] the edit adds"}},
		},
		{
			name:     "a footnote label removed",
			markdown: "Alpha paragraph holds a call [^note] the edit takes out.\n\n[^note]: The note the document holds.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "a call [^note] the edit takes out", With: "the plain words the edit leaves"}},
		},
		{
			name:     "a blank empty code block",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n```\n```\n\nBravo paragraph stands untouched beside it.\n",
			ops:      replaceAlpha,
		},
		{
			name:     "a document of fewer than two blocks",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n",
			ops:      replaceAlpha,
		},
		{
			name:     "a rule first",
			markdown: "---\n\nAlpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n",
			ops:      replaceAlpha,
		},
		{
			name:     "a rule becoming first",
			markdown: body,
			ops:      []model.EditOp{{Op: "insert", Before: "Alpha paragraph holds", Markdown: "---"}},
		},
		{
			name:     "an insert of a paragraph before front matter",
			markdown: editCostFrontMatter + body,
			ops:      []model.EditOp{{Op: "insert", Before: "Alpha paragraph holds", Markdown: "Inserted paragraph."}},
		},
		{
			name:     "a delete of the first paragraph that leaves front-matter text first",
			markdown: editCostFrontMatter + body,
			ops:      []model.EditOp{{Op: "delete", Find: "Alpha paragraph holds the words the edit rewrites."}},
		},
	}
	// The writer-rule cases: a document holding a node whose text other blocks are read with, which a
	// browser writes and markdown cannot always spell - a front-matter node that is not the
	// document's first block, a code block whose language holds a line feed, a link title or a
	// code span holding a fence opener. Each row's document is built as nodes and stored as the
	// document's whole history, and each edits a paragraph standing after that node.
	alpha := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}}
	}
	bravo := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bravo paragraph stands untouched beside it."}}}
	}
	opening := func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	front := func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "frontmatter", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	code := func(language string, text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some(language)}}, Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	linked := func(title string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{
			Type: "text", Text: "the link",
			Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://example.com"), Title: pmdoc.Some(title)}}}},
		}}}
	}
	list := func() *pmdoc.Node {
		item := func(text string) *pmdoc.Node {
			return &pmdoc.Node{Type: "list_item", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}}}
		}
		return &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{item("the first item"), item("the second item")}}
	}
	calling := func(call string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds " + call + " the words the edit rewrites."}}}
	}
	html := func(value string) *pmdoc.Node {
		return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
	}
	midLine := func(inline *pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Opening "}, inline, {Type: "text", Text: " paragraph."}}}
	}
	for _, verbatim := range []struct {
		name   string
		blocks []*pmdoc.Node
	}{
		{"front matter with no closing fence, before a rule", []*pmdoc.Node{front("---\ntitle: a spec"), {Type: "hr"}, alpha(), bravo()}},
		{"front matter holding a fence, after a paragraph", []*pmdoc.Node{opening("Opening paragraph."), front("---\n~~~\n---"), alpha(), bravo()}},
		{"front matter opening an HTML block it does not close", []*pmdoc.Node{front("---\n<!-- opened and never closed\n---"), alpha(), bravo()}},
		{"a paragraph holding an inline html node of value ~~~", []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Opening "}, {Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("~~~")}}}, {Type: "text", Text: " paragraph."}}},
			alpha(), bravo(),
		}},
		{"a paragraph holding an unclosed inline html comment", []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Opening "}, {Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<!--")}}}, {Type: "text", Text: " paragraph."}}},
			alpha(), bravo(),
		}},
		{"a front-matter node holding a list item, before a list", []*pmdoc.Node{
			opening("Opening paragraph."), front("---\n- one\n---"), list(), alpha(), bravo(),
		}},
		{"a first front-matter node holding a list item", []*pmdoc.Node{front("---\n- one\n---"), list(), alpha(), bravo()}},
		{"a first front-matter node with no opener", []*pmdoc.Node{front("- one"), alpha(), bravo()}},
		{"a first front-matter node with text after its closing fence", []*pmdoc.Node{front("---\ntitle: a spec\n---\ntrailing text"), alpha(), bravo()}},
		{"a footnote definition in a front-matter node, with a call after it", []*pmdoc.Node{
			opening("Opening paragraph."), front("---\n[^n]: note\n---"), calling("[^n]"), bravo(),
		}},
		{"a code block whose language opens a longer fence", []*pmdoc.Node{code("~`", "code"), alpha(), bravo()}},
		{"a link whose title holds a fence opener", []*pmdoc.Node{linked("a\n~~~\nb"), alpha(), bravo()}},
		{"a code span whose text holds a fence opener", []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "a\n~~~\nb", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}}},
			alpha(), bravo(),
		}},
		{"a code span whose second line is a bullet", []*pmdoc.Node{
			midLine(&pmdoc.Node{Type: "text", Text: "a\n- one", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}), alpha(), bravo(),
		}},
		{"a paragraph whose inline html holds a blank line", []*pmdoc.Node{midLine(html("<span\n\ntitle>")), alpha(), bravo()}},
		{"a paragraph whose only content is one complete tag", []*pmdoc.Node{
			opening("Opening paragraph."), {Type: "paragraph", Children: []*pmdoc.Node{html("<span>")}}, alpha(), bravo(),
		}},
	} {
		rows = append(rows, editCostGuardedRow{
			name: verbatim.name,
			tree: &pmdoc.Node{Type: "doc", Children: verbatim.blocks},
			ops:  replaceAlpha,
		})
	}
	// Delete the browser-written block by id. A reference definition still needs a whole repair;
	// a code language's later line is written inside its fence, so removing that block splices.
	// The same rows hold both the service's result and the work recorder to those decisions.
	for _, guarded := range []struct {
		name    string
		blocks  []*pmdoc.Node
		repair  int
		splices bool
	}{
		{"a link definition in a front-matter node, with a call after it", []*pmdoc.Node{
			opening("Opening paragraph."), front("---\n[x]: https://example.com\n---"), opening("A paragraph calls [x]."), alpha(), bravo(),
		}, 1, false},
		{"a code block whose later language line is fenced", []*pmdoc.Node{code("`\n~~~", "code"), alpha(), bravo()}, 0, true},
	} {
		guarded.blocks[guarded.repair].Attrs.BlockID = pmdoc.Some("verbatim-block")
		rows = append(rows, editCostGuardedRow{
			name:    guarded.name,
			tree:    &pmdoc.Node{Type: "doc", Children: guarded.blocks},
			ops:     []model.EditOp{{Op: "delete", Block: "verbatim-block"}},
			splices: guarded.splices,
		})
	}
	// The narrowed verbatim-text rule: text written as it stands that reads
	// back at its place, together with the block after it, changes how no other block reads, so
	// the edit of the paragraph beside it splices; and each start of a block of HTML that
	// outlives a blank line, at the start of a paragraph's line, which the reader refuses, keeps
	// the whole render with the cause `verbatim text`, a row of its own for each start.
	image := &pmdoc.Node{Type: "image", Attrs: pmdoc.Attrs{Core: pmdoc.ImageAttrs{Src: pmdoc.Some("https://example.com/i.png"), Alt: pmdoc.Some("alt"), Title: pmdoc.Some("~note")}}}
	for _, readsBack := range []struct {
		name  string
		block *pmdoc.Node
	}{
		{"a paragraph holding a mid-line open tag", midLine(html("<span>"))},
		{"a paragraph holding a mid-line close tag", midLine(html("</span>"))},
		{"a paragraph holding a mid-line self-closing tag", midLine(html("<br/>"))},
		{"a paragraph holding a mid-line closed comment", midLine(html("<!-- c -->"))},
		{"a paragraph holding a code span across lines", midLine(&pmdoc.Node{Type: "text", Text: "a\nb", Marks: []pmdoc.Mark{{Type: "inlineCode"}}})},
		{"a link whose title holds a line break", linked("a\nb")},
		{"a link whose title opens with a fence character", linked("~note")},
		{"an image whose title opens with a fence character", midLine(image)},
		{"a code block whose language opens with a tilde", code("~x", "code")},
		{"a code block whose later language line is fenced", code("`\n~~~", "code")},
		{"every tag and the closed comment mixed with text in one paragraph", &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Before "}, html("<span>"), {Type: "text", Text: " one "}, html("</span>"),
			{Type: "text", Text: " two "}, html("<br/>"), {Type: "text", Text: " three "}, html("<!-- c -->"), {Type: "text", Text: " after."},
		}}},
		{"a block-level tag opening a line after a hard break", &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Before"}, {Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}},
			html("<div>"), {Type: "text", Text: " after."},
		}}},
	} {
		rows = append(rows, editCostGuardedRow{
			name:    "narrowed: " + readsBack.name,
			tree:    &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{readsBack.block, alpha(), bravo()}},
			ops:     replaceAlpha,
			splices: true,
		})
	}
	for _, start := range []struct{ kind, open string }{
		{"kind 1", "<pre>"}, {"kind 1", "<script>"}, {"kind 1", "<style>"}, {"kind 1", "<textarea>"},
		{"kind 2", "<!--"}, {"kind 3", "<?php"}, {"kind 4", "<!DOCTYPE html"}, {"kind 5", "<![CDATA[x"},
	} {
		opener := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{html(start.open), {Type: "text", Text: " opening paragraph."}}}
		rows = append(rows, editCostGuardedRow{
			name:  fmt.Sprintf("narrowed: an html block start %s (%s) at a line's start", start.open, start.kind),
			tree:  &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{opener, alpha(), bravo()}},
			ops:   replaceAlpha,
			cause: "verbatim text",
		})
	}
	folded := func(longSFirst bool) *pmdoc.Node {
		definition := func(label, note string) *pmdoc.Node {
			return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "[^"}, {Type: "text", Text: label, Marks: []pmdoc.Mark{{Type: "inlineCode"}}}, {Type: "text", Text: "]: " + note},
			}}
		}
		lines := []*pmdoc.Node{definition("&sect;", "outside"), definition("&ſect;", "second")}
		if longSFirst {
			lines[0], lines[1] = lines[1], lines[0]
		}
		return &pmdoc.Node{Type: "blockquote", Children: lines}
	}
	for _, labels := range []struct {
		name       string
		longSFirst bool
	}{
		{"folded labels: two definitions of one key before plain paragraphs", false},
		{"folded labels: the same definitions with the long s first", true},
	} {
		rows = append(rows, editCostGuardedRow{
			name:  labels.name,
			tree:  &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{folded(labels.longSFirst), alpha(), bravo()}},
			ops:   replaceAlpha,
			cause: "a footnote label added or removed",
		})
	}
	// A block replacement reaches the write's read-back verdict before the growth weigh.
	// Literal HTML can emit padding the table-node walk misses; its refusal remains classified.
	// Spell out wholeCauseBlocksUndecided so the Job's copied test source does not import
	// a constant unavailable in its comparison checkout.
	literalPadding := "|" + strings.Repeat(" h |", 1001) + "\n|" + strings.Repeat(" - |", 1001) + "\n" + strings.Repeat("| b |\n", 101)
	rows = append(rows, editCostGuardedRow{
		name:  "literal HTML tables past the read-back padding budget",
		tree:  &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{alpha(), midLine(html("\n\n" + literalPadding)), bravo()}},
		ops:   []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds the words the edit rewrites.", With: "- First item.\n- Second item."}},
		cause: "the blocks do not decide the read-back",
	})
	// The table cases: a render that spends exactly the span budget writes every cell, one that
	// spends a cell more and one whose gap fill the budget stops each leave cells out, and the
	// edit beside them answers and stores what this tree's own operations do. Each row's document
	// holds a table of a hundred thousand cells, the spans unpadded, which the Job runs rather
	// than a pod shared with other work.
	for _, table := range []struct {
		name   string
		tables func() []*pmdoc.Node
	}{
		{"a table spending the whole span budget", func() []*pmdoc.Node { return []*pmdoc.Node{editCostWholeBudgetTable()} }},
		{"a table spending a cell past the span budget", func() []*pmdoc.Node { return []*pmdoc.Node{editCostOverBudgetTable()} }},
		{"a table whose gap fill the span budget stops", func() []*pmdoc.Node { return []*pmdoc.Node{editCostWholeBudgetTable(), editCostGapFilledTable()} }},
	} {
		blocks := []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}}}
		blocks = append(blocks, table.tables()...)
		blocks = append(blocks, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bravo paragraph stands untouched beside it."}}})
		rows = append(rows, editCostGuardedRow{
			name: table.name,
			tree: &pmdoc.Node{Type: "doc", Children: blocks},
			ops:  replaceBravo,
		})
	}
	// Rows whose change is none of the splice's declines, though each stands beside one: the
	// splice takes them, and TestAGuardedEditRendersWholeAndSaysSo holds the answer to the whole
	// render's.
	//   - a footnote label added: the edit adds a call to a label the document already defines,
	//     so the labels the document defines are the ones it defined;
	//   - a blank empty code block: the empty code block stands at the top level, where it is
	//     written with its fences as any code block is; the declined case is the one written
	//     with a line between its fences, in a typed block in a list item (render.go's
	//     wroteBlankEmptyCode);
	//   - an insert of a paragraph before front matter and a delete of the first paragraph that
	//     leaves front-matter text first: the edit inserts or deletes after the front-matter
	//     block, which stays the document's first;
	//   - front matter opening an HTML block it does not close, and a first front-matter node
	//     holding a list item: the parser reads each whole as closed front matter;
	//   - a table spending the whole span budget: no span is past the budget.
	splicing := map[string]bool{
		"a footnote label added":                                              true,
		"a blank empty code block":                                            true,
		"an insert of a paragraph before front matter":                        true,
		"a delete of the first paragraph that leaves front-matter text first": true,
		"front matter opening an HTML block it does not close":                true,
		"a first front-matter node holding a list item":                       true,
		"a table spending the whole span budget":                              true,
	}
	for index := range rows {
		rows[index].splices = rows[index].splices || splicing[rows[index].name]
		switch rows[index].name {
		case "a code block whose language opens a longer fence",
			"a paragraph whose only content is one complete tag":
			rows[index].cause = "verbatim text"
		}
	}
	return rows
}

// editCostWholeBudgetTable is a table of 125 rows, each one cell holding `x` and spanning 801
// columns, so its spans add all the empty cells one render writes for spans (100,000) and every row
// is as wide as the next.
func editCostWholeBudgetTable() *pmdoc.Node {
	table := &pmdoc.Node{Type: "table"}
	for index := range 125 {
		kind, row := "table_cell", "table_row"
		if index == 0 {
			kind, row = "table_header", "table_header_row"
		}
		table.Children = append(table.Children, &pmdoc.Node{Type: row, Children: []*pmdoc.Node{{
			Type: kind,
			Attrs: pmdoc.Attrs{Core: pmdoc.TableCellAttrs{
				Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(801.0),
				Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0),
			}},
			Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}},
		}}})
	}
	return table
}

// editCostOverBudgetTable is editCostWholeBudgetTable with one cell more: 100,001 cells the spans
// add, one past the budget one render writes.
func editCostOverBudgetTable() *pmdoc.Node {
	table := editCostWholeBudgetTable()
	table.Children = append(table.Children, &pmdoc.Node{Type: "table_row", Children: []*pmdoc.Node{{
		Type:     "table_cell",
		Attrs:    pmdoc.Attrs{Core: pmdoc.TableCellAttrs{Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(801.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0)}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}},
	}}})
	return table
}

// editCostGapFilledTable is the shape of pmdoc/render_table_test.go's "gaps up to a rowspan", put
// after a table that spends the whole span budget (editCostWholeBudgetTable): its last row stands
// one cell wide under a rowspan in the fourth column, so the render fills the two cells between
// them, and the spent budget stops that fill. A gap of its own past the budget, as a table whose
// thousand rows each fill 998 cells, pads more cells than one write may, so the growth weigh
// refuses any edit of it before a splice could decline.
func editCostGapFilledTable() *pmdoc.Node {
	cell := func(kind string, rowspan int) *pmdoc.Node {
		return &pmdoc.Node{
			Type:     kind,
			Attrs:    pmdoc.Attrs{Core: pmdoc.TableCellAttrs{Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(1.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(float64(rowspan))}},
			Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}},
		}
	}
	return &pmdoc.Node{Type: "table", Children: []*pmdoc.Node{
		{Type: "table_header_row", Children: []*pmdoc.Node{cell("table_header", 1), cell("table_header", 1), cell("table_header", 1), cell("table_header", 1)}},
		{Type: "table_row", Children: []*pmdoc.Node{cell("table_cell", 1), cell("table_cell", 1), cell("table_cell", 1), cell("table_cell", 2)}},
		{Type: "table_row", Children: []*pmdoc.Node{cell("table_cell", 1)}},
	}}
}

// editCostBody is the two paragraphs most rows edit: one the edit rewrites and one it leaves.
const editCostBody = "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"

// editCostRoomState is what a row reads of the live room and of the store before its edit and
// after it: the room's encoded state and state vector, the rendering a reader gets, the text a
// connected browser holds, and the markdown the store holds.
type editCostRoomState struct {
	update   []byte
	vector   crdt.StateVector
	markdown string
	peer     string
	stored   string
}

// editCostCapture reads that state. peer is nil for a row with no browser connected.
func editCostCapture(t *testing.T, service *Service, artifactID string, peer *docstest.Peer) editCostRoomState {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room holds the document; the row measures what a refusal leaves a live room")
	}
	state := editCostRoomState{
		update:   crdt.EncodeStateAsUpdateV1(live, nil),
		vector:   live.StateVector(),
		markdown: documentText(t, service, artifactID),
		stored:   editCostStoredText(t, service, artifactID),
	}
	if peer != nil {
		state.peer = peerMarkdown(peer)
	}
	return state
}

// requireUnchanged fails for every part of the room or the store that what was done since
// changed.
func (before editCostRoomState) requireUnchanged(t *testing.T, what string, now editCostRoomState) {
	t.Helper()
	if !bytes.Equal(before.update, now.update) {
		t.Errorf("%s left the room's state %d bytes, want the %d bytes it held", what, len(now.update), len(before.update))
	}
	if !maps.Equal(before.vector, now.vector) {
		t.Errorf("%s left the room's state vector %v, want %v", what, now.vector, before.vector)
	}
	if now.markdown != before.markdown {
		t.Errorf("%s left the room reading %q, want %q", what, now.markdown, before.markdown)
	}
	if now.peer != before.peer {
		t.Errorf("%s left the connected browser holding %q, want %q", what, now.peer, before.peer)
	}
	if now.stored != before.stored {
		t.Errorf("%s left the store holding %q, want %q", what, now.stored, before.stored)
	}
}

// editCostHeadings is count headings, each with words of its own so a quote selects one.
func editCostHeadings(count int) string {
	var markdown strings.Builder
	for index := range count {
		fmt.Fprintf(&markdown, "# Heading %d of the document\n", index)
	}
	return markdown.String()
}

// editCostHeadingTree is a document of count headings, with after's blocks under them, built as
// nodes rather than parsed: markdown this heavy is more than one write's parse may make
// (pmdoc.NewWriteBudget), and what a row needs is a document a browser left at that weight.
func editCostHeadingTree(count int, after ...*pmdoc.Node) *pmdoc.Node {
	tree := &pmdoc.Node{Type: "doc", Children: make([]*pmdoc.Node, 0, count+len(after))}
	for index := range count {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type:     "heading",
			Attrs:    pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(1.0)}},
			Children: []*pmdoc.Node{{Type: "text", Text: fmt.Sprintf("Heading %d of the document", index)}},
		})
	}
	tree.Children = append(tree.Children, after...)
	return tree
}

// editCostParagraphs is the blocks markdown holds, parsed, for a tree a row builds by hand.
func editCostParagraphs(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree.Children
}

// An edit refused after it changed the document, one whose change panics, and one whose
// transaction rolls back after its write phase each leave the live room, a connected browser and
// the store exactly as they were, and the operation after each sees the document those hold.
// A speculation hook raises the panic where available;
// the comparison checkout instead uses a text observer on its private write document.
func TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged(t *testing.T) {
	t.Parallel()
	// The operation after the refusal, which must see the document the room holds.
	nextOps := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
	for _, row := range []struct {
		name string
		// document is what the row's room holds, as markdown or as the tree a row seeds whose
		// weight a new document's weigh would refuse (editCostPeerRoom).
		document string
		tree     *pmdoc.Node
		// run makes the row's refusal, panic or rollback and reads what it left, and commits is
		// set where the row ends with an edit of its own that committed, so the room it leaves is
		// the state before with that edit and not the state before.
		run     func(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, before editCostRoomState)
		commits bool
	}{
		{
			name: "a refusal after the change",
			// A document already at the weight one may hold, so an insert of one heading more
			// is refused by the weigh after the write has made it on its fork, and not by the
			// parse of what it writes.
			tree: editCostHeadingTree(13_150, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}},
				&pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bravo paragraph stands untouched beside it."}}}),
			run: func(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, before editCostRoomState) {
				grow := []model.EditOp{{Op: "insert", After: "end", Markdown: "# Heading 13150 of the document"}}
				rolled := errors.New("the row rolls its transaction back, so nothing it took commits")
				if size := pmdoc.MeasureDocument(before.markdown); !size.TooHeavy() {
					t.Fatalf("the row's document measures %+v, want a weight one document may not grow past", size)
				}
				err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, artifactID, grow, editCostActor, nil); !IsTooLarge(err) {
						t.Fatalf("the growing edit answered %v, want the growth refusal", err)
					}
					before.requireUnchanged(t, "the refused edit", editCostCapture(t, service, artifactID, peer))
					outcome, err := service.ApplyOps(ctx, artifactID, nextOps, editCostActor, nil)
					if err != nil || !outcome.Changed {
						t.Fatalf("the operation after the refusal answered %v (changed %t), want it taken on the document the room holds", err, outcome.Changed)
					}
					return rolled
				})
				if !errors.Is(err, rolled) {
					t.Fatalf("the row's transaction answered %v, want it rolled back", err)
				}
			},
		},
		{
			name:     "a panic after the local change",
			document: editCostBody,
			run: func(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, before editCostRoomState) {
				const marker = "PANICKED"
				rolled := errors.New("the row rolls its transaction back, so nothing it took commits")
				err := joinedWrite(service, func(ctx context.Context) error {
					// Open the live write before installing a document observer or speculation hook.
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph firmly holds"}}, editCostActor, nil); err != nil {
						t.Fatalf("the operation before the panic: %v", err)
					}
					write := joinedLiveWrite(ctx, artifactID)
					if write == nil {
						t.Fatal("the transaction holds no live write to panic in")
					}
					stop := func() {}
					panicking := func() { panic("the row panics after the speculative mutation") }
					if _, held := callServiceHookForTest(t, service, "SetAfterSpeculativeMutationForTest", panicking); !held {
						fork := baseForkOf(write)
						if fork == nil {
							t.Fatal("the transaction holds no fork to panic on")
						}
						text := openingText(fork, "Bravo paragraph")
						if text == nil {
							t.Fatal("the fork holds no paragraph for the observer to panic in")
						}
						stop = text.Observe(func(crdt.YTextEvent) { panicking() })
					}
					_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: marker + " Bravo paragraph stands"}}, editCostActor, nil)
					stop()
					callServiceHookForTest(t, service, "SetAfterSpeculativeMutationForTest", (func())(nil))
					if err == nil || !strings.Contains(err.Error(), "document mutation panicked") {
						t.Fatalf("the panicking edit answered %v, want the panic", err)
					}
					before.requireUnchanged(t, "the panicked edit", editCostCapture(t, service, artifactID, peer))
					outcome, err := service.ApplyOps(ctx, artifactID, nextOps, editCostActor, nil)
					if err != nil || !outcome.Changed {
						t.Fatalf("the operation after the panic answered %v (changed %t), want it taken", err, outcome.Changed)
					}
					if strings.Contains(outcome.Written, marker) {
						t.Fatalf("the operation after the panic read back %q, which holds the panicked text", outcome.Written)
					}
					return rolled
				})
				if !errors.Is(err, rolled) {
					t.Fatalf("the row's transaction answered %v, want it rolled back", err)
				}
			},
		},
		{
			name:     "a SQL rollback after the write phase",
			document: editCostBody,
			run: func(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, before editCostRoomState) {
				ctx := context.Background()
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the row's transaction: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph firmly holds"}}, editCostActor, nil); err != nil {
					t.Fatalf("the edit the rollback follows: %v", err)
				}
				version, err := service.SnapshotVersion(joined, artifactID, editCostActor)
				if err != nil {
					t.Fatalf("the version the rollback follows: %v", err)
				}
				read := errors.New("the row's read of the version row the write phase wrote fails")
				err = ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
					var rows int
					if err := tx.QueryRow(ctx, `
						select count(*) from artifact_versions where artifact_id = $1 and number = $2
					`, artifactID, version.Version.Number).Scan(&rows); err != nil {
						return err
					}
					if rows != 1 {
						return fmt.Errorf("the write phase wrote %d rows of version %d, want one", rows, version.Version.Number)
					}
					return read
				})
				if !errors.Is(err, read) {
					t.Fatalf("the commit answered %v, want the read's own error", err)
				}
				before.requireUnchanged(t, "the rolled-back edit", editCostCapture(t, service, artifactID, peer))
				// The next edit, in a new transaction, is taken on the state before.
				outcome, err := editCostApply(service, artifactID, nextOps, nil)
				if err != nil || !outcome.Changed {
					t.Fatalf("the edit after the rollback answered %v (changed %t), want it taken on the state before", err, outcome.Changed)
				}
				want, answerErr := editCostAnswer(t, before.markdown, nextOps...)
				if answerErr != nil {
					t.Fatalf("this tree's own operations refused the edit after the rollback: %v", answerErr)
				}
				editCostStoredTextIs(t, service, artifactID, want)
			},
			commits: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, peer := editCostPeerRoom(t, row.document, row.tree)
			before := editCostCapture(t, service, artifactID, peer)
			row.run(t, service, artifactID, peer, before)
			if t.Failed() {
				return
			}
			if row.commits {
				// The row ended with an edit that committed on the state before, which it
				// compared itself; the room holds that edit now.
				return
			}
			// What the row's refusal, panic or rollback left the room and the browser, read once
			// the connected browser has had the chance to be sent anything the row published.
			if err := peer.AwaitText(t, peerMarkdown, before.peer); err != nil {
				t.Fatalf("the browser no longer holds the document it held: %v", err)
			}
			before.requireUnchanged(t, "the row", editCostCapture(t, service, artifactID, peer))
		})
	}
}

// editCostPeerRoom is a service holding markdown, or tree where a row seeds one, as its
// document, with a browser connected to its room and holding the same text: the room a row reads
// before and after its refusal. A tree is stored as the document's whole history, as a browser
// leaves one, since a document whose weight passes what one write may hold is one SeedText
// refuses.
func editCostPeerRoom(t *testing.T, markdown string, tree *pmdoc.Node) (*Service, string, *docstest.Peer) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	held := markdown
	if tree != nil {
		pmdoc.EnsureBlockIDs(tree)
		update, err := encodeDocumentTree(tree)
		if err != nil {
			t.Fatalf("encode the row's document: %v", err)
		}
		if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
			t.Fatalf("store the row's document: %v", err)
		}
		if held, err = documentMarkdown(tree); err != nil {
			t.Fatalf("render the row's document: %v", err)
		}
	}
	service, server := newTestServiceInstance(t, database)
	if tree == nil {
		seedServiceText(t, service, artifactID, markdown)
		waitForLandedAppends(t, service, artifactID)
	}
	peer := connectPeer(t, server.URL, artifactID, "alice")
	if err := peer.AwaitText(t, peerMarkdown, held); err != nil {
		t.Fatalf("the browser never held the document: %v", err)
	}
	return service, artifactID, peer
}

// editCostGrowthRow is one weighed edit: the document it meets, as markdown or as a seeded tree,
// and the operations sent to it.
type editCostGrowthRow struct {
	name     string
	markdown string
	tree     *pmdoc.Node
	ops      []model.EditOp
	// opsOf is the operations of a row that names a block of the document it meets, where ops is
	// empty.
	opsOf func(met *pmdoc.Node) []model.EditOp
	// uncounted says the row's document is one the measure does not count, which the row checks
	// before it edits, so a fixture that stopped being uncounted fails rather than passing for
	// another reason.
	uncounted bool
	// tooHeavy says the measure reads the row's document as one past what a document may hold,
	// which the row checks before it edits.
	tooHeavy        bool
	refusedTooLarge bool
}

// editCostNestedQuote is a paragraph under depth blockquotes, the shape a browser can write and
// the parse of its markdown refuses at the nesting limit.
func editCostNestedQuote(depth int) *pmdoc.Node {
	node := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Quoted."}}}
	for range depth {
		node = &pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{node}}
	}
	return node
}

// The growth weigh answers what pmdoc.MeasureDocument answers of the markdown before the edit and
// the markdown after it, which each row names as its verdict, for every edit a row
// sends through ApplyOps. The rows cover each arm of that
// rule: a counted document that grows, an uncounted one that lengthens, a document already past
// the limit, an edit that crosses it, and the measure's own answers where it counts nothing.
func TestTheGrowthWeighAnswersFromTheLayout(t *testing.T) {
	t.Parallel()
	t.Run("what the measure answers", func(t *testing.T) {
		t.Parallel()
		// A document of many blocks, each countable alone, whose summed node count crosses the
		// parse's guard: counted no longer, and no elements. How many blocks that takes is the
		// parse's own business, so the row grows the document until the measure stops counting
		// rather than naming a number a change to the guard would make meaningless.
		blocks, size := 50_000, pmdoc.DocumentSize{}
		many := ""
		for ; blocks <= 400_000; blocks *= 2 {
			many = strings.Repeat("x\n\n", blocks)
			size = pmdoc.MeasureDocument(many)
			if !size.Counted {
				break
			}
		}
		t.Logf("the measure reads %d blocks as %+v", blocks, size)
		if size.Counted || size.Elements != 0 {
			t.Errorf("the measure counts %d blocks as %+v, want a document past its guard uncounted with no elements", blocks, size)
		}
		// The same bytes as the document's first block and as its second: front matter the parse
		// reads only at the start weighs nothing there, and weighs as a block of its own after a
		// paragraph.
		first := pmdoc.MeasureDocument("---\nx\n---\n\nA paragraph follows it.\n")
		second := pmdoc.MeasureDocument("A paragraph opens the document.\n\n---\nx\n---\n")
		t.Logf("`---\\nx\\n---` as the first block measures %+v, as the second %+v", first, second)
		if !first.Counted || !second.Counted {
			t.Fatalf("the measure counts neither %+v nor %+v, want both counted", first, second)
		}
		if first.Elements >= second.Elements {
			t.Errorf("front matter at the start weighs %d elements and the same bytes after a paragraph %d, want the first to weigh less", first.Elements, second.Elements)
		}
		// The move from counted to uncounted, and back: a document the parse counts beside one
		// it does not is weighed by the arm that reads the counted side (heavier), whichever way
		// the change goes.
		counted, err := documentMarkdown(&pmdoc.Node{Type: "doc", Children: editCostParagraphs(t, editCostBody)})
		if err != nil {
			t.Fatalf("render the counted document: %v", err)
		}
		if err := weighRendering(pmdoc.CurrentSchemaContext(), counted, many); err == nil {
			t.Error("a counted document rewritten as one the parse does not count was taken, want it refused as heavier")
		}
		if err := weighRendering(pmdoc.CurrentSchemaContext(), many, counted); err != nil {
			t.Errorf("a document the parse does not count rewritten as a counted one answered %v, want it taken", err)
		}
	})
	for _, row := range []editCostGrowthRow{
		{
			name:     "a one-block edit that adds elements to a counted document",
			markdown: editCostBody,
			ops:      []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds the words the edit rewrites.", With: "- the first item\n- the second item\n- the third item"}},
		},
		{
			name: "a byte-only lengthening of a paragraph in an uncounted document",
			// The blockquote a browser nested 101 deep, whose markdown the parse refuses: both
			// the document and what the edit leaves measure uncounted, and the lengthening is
			// refused by the byte rule heavier reads for two uncounted documents.
			tree: &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}},
				editCostNestedQuote(101),
			}},
			ops:             []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds rather more words than it held"}},
			uncounted:       true,
			refusedTooLarge: true,
		},
		{
			name: "a lengthening of one heading, adding no element, in a counted document past the limit",
			tree: editCostHeadingTree(13_200),
			ops:  []model.EditOp{{Op: "replace", Find: "Heading 100 of the document", With: "Heading 100 of the document, at greater length"}},
		},
		{
			name: "a document over the limit edited without growing",
			tree: editCostHeadingTree(13_200),
			ops:  []model.EditOp{{Op: "replace", Find: "Heading 100 of the document", With: "Heading 999 of the document"}},
		},
		{
			name:            "an edit crossing the limit",
			tree:            editCostHeadingTree(13_000),
			ops:             []model.EditOp{{Op: "insert", After: "end", Markdown: editCostHeadings(400)}},
			refusedTooLarge: true,
		},
		{
			name: "a write of two operations that deletes a heading and then adds one",
			tree: editCostHeadingTree(13_200),
			ops: []model.EditOp{
				{Op: "delete", Find: "Heading 100 of the document"},
				{Op: "insert", After: "end", Markdown: "# Heading 13200 of the document"},
			},
		},
		{
			name: "an uncounted document that becomes counted",
			tree: &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}},
				editCostNestedQuote(101),
			}},
			opsOf: func(met *pmdoc.Node) []model.EditOp {
				ids := editCostTreeIDs(met)
				return []model.EditOp{{Op: "delete", Block: ids[len(ids)-1]}}
			},
			uncounted: true,
		},
		{
			name: "a table whose padding passes the write budget",
			tree: &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}},
				spannedTable(1000, 101),
			}},
			ops:      []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds rather more words than it held"}},
			tooHeavy: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var service *Service
			var artifactID string
			var met *pmdoc.Node
			if row.tree != nil {
				service, artifactID = editCostTreeRoom(t, row.tree)
				met = row.tree
			} else {
				service, artifactID = editCostRoom(t, row.markdown)
				parsed, err := parseInput(documentText(t, service, artifactID))
				if err != nil {
					t.Fatalf("parse the document the row edits: %v", err)
				}
				met = parsed
			}
			ops := row.ops
			if ops == nil {
				ops = row.opsOf(met)
			}
			before, err := documentMarkdown(met)
			if err != nil {
				t.Fatalf("render the document the row edits: %v", err)
			}
			size := pmdoc.MeasureDocument(before)
			t.Logf("the document the row edits: %d bytes, %+v", len(before), size)
			if row.uncounted && size.Counted {
				t.Fatalf("the document the row edits measures %+v, want the parse not to count it", size)
			}
			if row.tooHeavy && !size.TooHeavy() {
				t.Fatalf("the document the row edits measures %+v, want a weight past what one document may hold", size)
			}
			_, want, wantErr := editCostAnswerOf(t, met, ops...)
			if wantErr != nil {
				t.Fatalf("this tree's own operations refused the row's edit: %v", wantErr)
			}
			verdict := "taken"
			if row.refusedTooLarge {
				verdict = "a document too large"
			}
			versions := latestVersionNumber(t, service, artifactID)

			_, err = editCostApply(service, artifactID, ops, nil)
			if got := editCostRefusalClass(err); got != verdict {
				t.Fatalf("the edit answered %s (%v), want %s: what weigh answers of the markdown before it and after it", got, err, verdict)
			}
			if row.refusedTooLarge {
				if now := latestVersionNumber(t, service, artifactID); now != versions {
					t.Fatalf("the refused edit left version %d, want the document at version %d", now, versions)
				}
				return
			}
			editCostStoredTextIs(t, service, artifactID, want)
		})
	}
}

// An edit whose find selects a list item by its marker is taken as this tree's own operations
// take it, and stores their bytes: `5. deploy` replacing `1. deploy` beside an untouched
// paragraph. The answer is compared independently; TestAgentEditsTouchOnlyTheirBlocks checks
// that only the selected list was read.
func TestAListItemSelectorEditsWithoutAWholeRead(t *testing.T) {
	t.Parallel()
	const markdown = "1. deploy\n\nAn untouched paragraph stands beside the list.\n"
	service, artifactID := editCostRoom(t, markdown)
	before := documentText(t, service, artifactID)
	ops := []model.EditOp{{Op: "replace", Find: "5. deploy", With: "ship"}}
	want, wantErr := editCostAnswer(t, before, ops...)
	if wantErr != nil {
		t.Fatalf("this tree's own operations refused the selector's edit: %v", wantErr)
	}

	outcome, err := editCostApply(service, artifactID, ops, nil)
	if err != nil {
		t.Fatalf("the selector's edit answered %v, want it taken as this tree's own operations take it", err)
	}
	editCostStoredTextIs(t, service, artifactID, want)
	number := latestVersionNumber(t, service, artifactID)
	if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
		t.Fatalf("version %d holds %q, want %q", number, stored, want)
	}
	if !strings.Contains(outcome.Written, "ship") {
		t.Fatalf("the edit read back %q, want the item it wrote", outcome.Written)
	}
}

// editCostTopLevelIDs is the block id of each top-level block of the document the service holds,
// in document order, read from the document itself (TextWithBlocks, as index_test.go's
// editIndexTopLevelIDs reads them). A parse of the document's markdown would not do: parseInput
// mints an id for every block whose markdown names none, and those ids are not the document's.
func editCostTopLevelIDs(t *testing.T, service *Service, artifactID string) []string {
	t.Helper()
	_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's blocks: %v", err)
	}
	ids := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if !editCostHeldByAnother(blocks, block) {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

// editCostHeldByAnother reports whether another of blocks covers block's whole span, which is
// what makes block a nested one rather than a top-level one.
func editCostHeldByAnother(blocks []model.ArtifactBlock, block model.ArtifactBlock) bool {
	for _, other := range blocks {
		if other.ID != block.ID && other.From <= block.From && block.To <= other.To {
			return true
		}
	}
	return false
}

// editCostTreeIDs is the identified top-level blocks of tree, in order. It is for a tree the
// document itself holds - the tree a row seeded, or one read off the room (liveTree) - never a
// parse of the document's markdown, whose minted ids the document does not hold.
func editCostTreeIDs(tree *pmdoc.Node) []string {
	ids := make([]string, 0, len(tree.Children))
	for _, child := range tree.Children {
		if id := child.ID(); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// A write whose first operation leaves the document reading back otherwise is refused there, and
// the operation after it does not take the refusal away: a replace writing a list beside a stored
// table whose spans pad 100,899 cells, with a delete of that table after it, is refused on `with`
// naming the read-back limit, and writes no version, warm and cold through ApplyOps.
func TestAnEarlierOperationsReadBackRefusalStands(t *testing.T) {
	t.Parallel()
	for _, mode := range forkReadsModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Before."}}},
				spannedTable(1000, 101),
			}}
			service, artifactID := editCostTreeRoom(t, tree)
			if !mode.cold {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
			} else if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("a room holds the document; the cold row's write must fork the store")
			}
			versions := latestVersionNumber(t, service, artifactID)
			table := tree.Children[1].ID()
			if table == "" {
				t.Fatal("the seeded table has no block id")
			}
			ops := []model.EditOp{
				{Op: "replace", Find: "Before.", With: "- first\n- second"},
				{Op: "delete", Block: table},
			}

			_, err := editCostApply(service, artifactID, ops, nil)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" || !strings.Contains(invalid.Reason, "reads back otherwise") {
				t.Fatalf("the write answered %v, want operation 0 refused on `with` as reading back otherwise", err)
			}
			t.Logf("the write was refused: %v", err)
			if !strings.Contains(invalid.Reason, "limit 100000") {
				t.Fatalf("the refusal says %q, want it to name the read-back limit", invalid.Reason)
			}
			if now := latestVersionNumber(t, service, artifactID); now != versions {
				t.Fatalf("the refused write left version %d, want the document at version %d", now, versions)
			}
		})
	}
}

// editCostCalloutID is the id the held callout of the repeated-id rows carries.
const editCostCalloutID = "11111111-1111-4111-8111-111111111111"

// A block id a write names is judged over the whole document, not over the blocks the write
// touched: a `with` or an `insert` naming the held callout's id is refused with this tree's own
// words, the callout rewritten under its own id is written, and a batch that deletes the callout
// before it inserts one under that id is written, since operation 1 is judged on the tree
// operation 0 left. Warm and cold, with the held
// callout standing among untouched blocks far from the edit.
func TestARepeatedBlockIDIsJudgedOverTheWholeDocument(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#" + editCostCalloutID + " kind=\"note\" title=\"T\"}\nHeld.\n:::\n"
	far := strings.Repeat("A paragraph stands between the edit and the callout.\n\n", 8)
	document := "Intro.\n\n" + far + callout + "\n" + far + "Body.\n"
	for _, mode := range forkReadsModes {
		for _, row := range []struct {
			name    string
			ops     []model.EditOp
			refused string
		}{
			{
				name:    "a replace whose with names the held callout's id",
				ops:     []model.EditOp{{Op: "replace", Find: "Body.", With: ":::callout{#" + editCostCalloutID + " kind=\"note\" title=\"T\"}\nNew.\n:::"}},
				refused: "with",
			},
			{
				name:    "an insert whose markdown names the held callout's id",
				ops:     []model.EditOp{{Op: "insert", After: "end", Markdown: ":::callout{#" + editCostCalloutID + " kind=\"note\" title=\"T\"}\nNew.\n:::"}},
				refused: "markdown",
			},
			{
				name: "the held callout rewritten under its own id",
				ops:  []model.EditOp{{Op: "replace", Find: "Held.", With: ":::callout{#" + editCostCalloutID + " kind=\"note\" title=\"T\"}\nNew.\n\nMore.\n:::"}},
			},
			{
				name: "a delete of the held callout and an insert under its id",
				ops: []model.EditOp{
					{Op: "delete", Block: editCostCalloutID},
					{Op: "insert", After: "end", Markdown: ":::callout{#" + editCostCalloutID + " kind=\"note\" title=\"T\"}\nNew.\n:::"},
				},
			},
		} {
			t.Run(mode.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := editCostRoom(t, document)
				if mode.cold {
					closeDocumentRoom(t, service, artifactID)
				}
				before := documentText(t, service, artifactID)
				versions := latestVersionNumber(t, service, artifactID)
				want, wantErr := editCostAnswer(t, before, row.ops...)

				_, err := editCostApply(service, artifactID, row.ops, nil)
				if got, want := editCostRefusalClass(err), editCostRefusalClass(wantErr); got != want {
					t.Fatalf("the write answered %s (%v), want %s, what this tree's own operations answer", got, err, want)
				}
				if row.refused != "" {
					var invalid *ErrInvalidOp
					if !errors.As(err, &invalid) || invalid.Field != row.refused {
						t.Fatalf("the write answered %v, want it refused on %q", err, row.refused)
					}
					if !strings.Contains(invalid.Reason, "would name two blocks") {
						t.Fatalf("the refusal says %q, want it to say the id would name two blocks", invalid.Reason)
					}
					if now := latestVersionNumber(t, service, artifactID); now != versions {
						t.Fatalf("the refused write left version %d, want the document at version %d", now, versions)
					}
					return
				}
				if err != nil {
					t.Fatalf("the write answered %v, want it taken", err)
				}
				editCostStoredTextIs(t, service, artifactID, want)
			})
		}
	}
}

// A move of one paragraph past another of the same type is named in the read-back as this tree
// names it, and leaves the document's top-level child list as long as it was with the two touched
// ids swapped. TestAgentEditsTouchOnlyTheirBlocks checks the touched-block work separately.
func TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks(t *testing.T) {
	t.Parallel()
	const markdown = "Alpha paragraph opens the document.\n\nMiddle paragraph stands between them.\n\nBravo paragraph closes it.\n"
	service, artifactID := editCostRoom(t, markdown)
	// The operations are judged on the tree the room holds, whose blocks carry the ids the move
	// names: a parse of the document's markdown mints none for a paragraph.
	met := liveTree(t, service, artifactID)
	ids := editCostTreeIDs(met)
	if len(ids) != 3 {
		t.Fatalf("the document holds %d identified blocks, want three", len(ids))
	}
	ops := []model.EditOp{{Op: "move", Block: ids[0], After: "Middle paragraph stands between them."}}
	_, want, wantErr := editCostAnswerOf(t, met, ops...)
	if wantErr != nil {
		t.Fatalf("this tree's own operations refused the move: %v", wantErr)
	}

	outcome, err := editCostApply(service, artifactID, ops, nil)
	if err != nil {
		t.Fatalf("the move answered %v, want it taken", err)
	}
	editCostStoredTextIs(t, service, artifactID, want)
	if !strings.Contains(outcome.Written, "moved") {
		t.Fatalf("the move read back %q, want it named as a move, as this tree names one", outcome.Written)
	}
	moved := editCostTopLevelIDs(t, service, artifactID)
	if want := []string{ids[1], ids[0], ids[2]}; !slices.Equal(moved, want) {
		t.Fatalf("the document's blocks read %v, want %v: the two touched ids swapped and the list as long as it was", moved, want)
	}
}

// The wording digest agrees with the exact askBlock.asks comparison, field for field.
// In comparison checkouts without AskWordingDigestForTest the exact comparison supplies
// the stand-in, allowing the same parity test source to run.
func TestTheAskWordingDigestMatchesAsTheWordingMatch(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	options := []model.AskOption{{Label: "East", Description: "The quiet one."}, {Label: "We\nst", Description: "The busy\none."}}
	held := askBlock{question: "Which\nregion goes first?", options: options, multiple: false, urgency: "low"}
	wording := func(block askBlock) model.AskEditPrevious {
		return model.AskEditPrevious{Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency}
	}
	for _, row := range []struct {
		name      string
		candidate askBlock
		equal     bool
	}{
		{"the same fields", held, true},
		{"carriage returns and line feeds", askBlock{question: strings.ReplaceAll(held.question, "\n", "\r"), options: []model.AskOption{options[0], {Label: "We\rst", Description: "The busy\rone."}}, urgency: held.urgency}, true},
		{"an option id differs", askBlock{question: held.question, options: []model.AskOption{{ID: "east", Label: options[0].Label, Description: options[0].Description}, options[1]}, urgency: held.urgency}, false},
		{"the same options in another order", askBlock{question: held.question, options: []model.AskOption{options[1], options[0]}, urgency: held.urgency}, false},
		{"a question differing by one trailing space", askBlock{question: held.question + " ", options: options, urgency: held.urgency}, false},
		{"multiple flipped", askBlock{question: held.question, options: options, multiple: true, urgency: held.urgency}, false},
		{"urgency flipped", askBlock{question: held.question, options: options, urgency: "high"}, false},
		{"an option split in two that joins to the same text", askBlock{question: held.question, options: []model.AskOption{{Label: "Ea", Description: "The quiet one."}, {Label: "st", Description: ""}, options[1]}, urgency: held.urgency}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := held.asks(wording(row.candidate)); got != row.equal {
				t.Fatalf("the exact comparison answers %t, want %t", got, row.equal)
			}
			if got := editCostWordingDigestsMatch(t, service, wording(held), wording(row.candidate)); got != row.equal {
				t.Fatalf("the digest comparison answers %t, want %t: what the exact comparison answers", got, row.equal)
			}
		})
	}
}

// editCostWordingDigestsMatch compares digests through AskWordingDigestForTest, or falls back
// to the exact wording comparison when that probe method is unavailable.
func editCostWordingDigestsMatch(t *testing.T, service *Service, held, candidate model.AskEditPrevious) bool {
	t.Helper()
	digest := func(wording model.AskEditPrevious) ([]byte, bool) {
		t.Helper()
		encoded, err := json.Marshal(wording)
		if err != nil {
			t.Fatalf("encode the wording: %v", err)
		}
		values, got := callServiceHookForTest(t, service, "AskWordingDigestForTest", encoded)
		if !got {
			return nil, false
		}
		answer, _ := values[0].Interface().([]byte)
		return answer, true
	}
	first, held2 := digest(held)
	second, candidate2 := digest(candidate)
	if !held2 || !candidate2 {
		block := askBlock{question: held.Question, options: held.Options, multiple: held.Multiple, urgency: held.Urgency}
		return block.asks(candidate)
	}
	return bytes.Equal(first, second)
}

// editCostAskDocument is the document the stored-attribute rows edit: a paragraph the edit
// rewrites, an ask block no settlement has indexed, and an ask block settlement indexes and a
// person answers.
const editCostAskDocument = "Alpha paragraph holds the words the edit rewrites.\n\n" +
	":::ask{#loose urgency=\"low\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n\n" +
	":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

type editCostCopyWordingRow struct {
	name, id string
	keeps    bool
	change   func(*model.AskEditPrevious)
}

func editCostCopyWordingRows() []editCostCopyWordingRow {
	return []editCostCopyWordingRow{
		{name: "the same wording", id: "copy-wording", keeps: true},
		{name: "carriage returns and line feeds", id: "copy-cr", keeps: true, change: func(wording *model.AskEditPrevious) {
			wording.Question = strings.ReplaceAll(wording.Question, "\n", "\r")
			for index := range wording.Options {
				wording.Options[index].Label = strings.ReplaceAll(wording.Options[index].Label, "\n", "\r")
				wording.Options[index].Description = strings.ReplaceAll(wording.Options[index].Description, "\n", "\r")
			}
		}},
		{name: "a different option id", id: "copy-option-id", change: func(wording *model.AskEditPrevious) {
			wording.Options[0].ID = "source-option"
		}},
	}
}

func (row editCostCopyWordingRow) document() string {
	return "Alpha paragraph holds the words the edit rewrites.\n\n" +
		":::ask{#" + row.id + " urgency=\"low\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-10-08T12:00:00Z\" copied_from=\"source-ask\" copied_from_document=\"dispatch://DOC-1/artifact/source-md\"}\n" +
		"Ship on&#13;Monday?\n\n- Yes: Mon&#13;day.\n- Not&#13;yet: Later.\n:::\n"
}

// seedEditCostCopySource gives the copy a real transaction-visible source on another document of
// its owner. A row with no node represents a source whose answer still lives in its ask row.
func seedEditCostCopySource(t *testing.T, service *Service, artifactID, blockID string, change func(*model.AskEditPrevious)) {
	t.Helper()
	node := blockByID(liveTree(t, service, artifactID), blockID)
	if node == nil {
		t.Fatalf("the copy has no ask block %q", blockID)
	}
	// SeedText removes server-owned attributes, whereas replay documents encode the seeded tree
	// directly. Put the stored state on the live block only where it is absent, so the edit
	// meets a no-op copied-ask strip without a no-op Yjs transaction.
	if state, _ := pmdoc.AskOf(node).State(); state != pmdoc.AskStateAnswered {
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			target := blockByID(tree, blockID)
			target.Attrs.Block["state"] = "answered"
			for name, value := range map[string]string{
				"answered_by": "alice", "answered_at": "2026-10-08T12:00:00Z",
				"copied_from": "source-ask", "copied_from_document": "dispatch://DOC-1/artifact/source-md",
			} {
				if _, held := target.Attrs.Block[name]; !held {
					target.Attrs.Block[name] = value
				}
			}
			return tree
		})
		node = blockByID(liveTree(t, service, artifactID), blockID)
	}
	block, err := parseAskBlock(node)
	if err != nil {
		t.Fatalf("read the copy's wording: %v", err)
	}
	wording := model.AskEditPrevious{Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency}
	if change != nil {
		change(&wording)
	}
	options, err := json.Marshal(wording.Options)
	if err != nil {
		t.Fatal(err)
	}
	var source string
	ctx := context.Background()
	if err := service.store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select issue_key, project_key, 'wording-source-' || id::text, 'source.md', 'doc', created_by
		from artifacts where id = $1
		returning id::text
	`, artifactID).Scan(&source); err != nil {
		t.Fatalf("create the copy's source document: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, options, multiple, urgency, state, answer, block_id, block_artifact_id)
		select issue_key, '{"kind":"user","id":"alice"}', $2, $3, $4, $5, 'answered',
			'{"user":"alice","selected":["Yes"],"at":"2026-10-08T12:00:00Z"}', $6, id
		from artifacts where id = $1
	`, source, wording.Question, options, wording.Multiple, wording.Urgency, blockID); err != nil {
		t.Fatalf("seed the copy's source row: %v", err)
	}
}

// An answered copy with unchanged stored attributes needs no holder read or copy.
// The test first checks whole-state reads, then checks recorder data for extra holder reads.
func TestAnOrdinaryEditDoesNotReadAMatchedAskCopy(t *testing.T) {
	t.Parallel()
	row := editCostCopyWordingRows()[0]
	service, artifactID := editCostRoom(t, row.document())
	seedEditCostCopySource(t, service, artifactID, row.id, row.change)
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	ids := editCostTopLevelIDs(t, service, artifactID)
	before := readForkReads(service)
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
		t.Fatal(err)
	}
	if reads := readForkReads(service).minus(before); reads.read != 1 {
		failAsExpectedAtBase(t, "copy matching", "an untouched answered holder", "the edit read the fork %d times, want one", reads.read)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("the edit has no block-work record")
	}
	want := map[string]int{ids[0]: 1}
	if !maps.Equal(work.Read, want) || !maps.Equal(work.Copied, want) {
		failAsExpectedAtBase(t, "copy matching", "an untouched answered holder", "the edit read %v and copied %v, want the edited paragraph alone %v", work.Read, work.Copied, want)
	}
	if len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("the warm edit did whole work %v and loaded %v", work.Whole, work.Loaded)
	}
	stored := versionMarkdown(t, service.store, artifactID, latestVersionNumber(t, service, artifactID))
	if opener := askOpeningLine(stored, row.id); !strings.Contains(opener, `state="answered"`) {
		t.Fatalf("the copy opens %q, want its answered state kept", opener)
	}
	if values, hasLayout := callServiceHookForTest(t, service, "LayoutAddedBytesForTest", artifactID); hasLayout {
		encoded, _ := values[0].Interface().([]byte)
		var added struct {
			Parts map[string]int `json:"parts"`
		}
		if err := json.Unmarshal(encoded, &added); err != nil {
			t.Fatalf("decode the room's layout bytes: %v", err)
		}
		if added.Parts["ask wording digests"] <= 0 {
			t.Fatalf("the room's layout holds a copied ask but reports %d ask wording digest bytes (%v)", added.Parts["ask wording digests"], added.Parts)
		}
	}
}

// A paragraph edit of a document holding ask blocks that carry stored attributes writes the
// bytes this tree's own whole render of the edited tree writes, with the ask blocks' attributes
// as that render leaves them - on a fleet of one build, and while another build serves.
// TestAgentEditsTouchOnlyTheirBlocks separately checks that only the paragraph and required ask
// blocks were read and rendered.
func TestAStoredAskAttributeIsStrippedBySplice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		twoBuilds bool
		unindexed bool
	}{
		{name: "a fleet of one build"},
		{name: "another build serving", twoBuilds: true},
		{name: "another build serving, an unindexed ask holding a forged state", twoBuilds: true, unindexed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := editCostRoom(t, editCostAskDocument)
			// The indexed ask: settlement opens it, and alice answers it, so its node holds the
			// state, answerer and time a version keeps.
			service.SettleNow(artifactID)
			testwait.Until(t, "settlement to index the ask blocks", func() (int, bool) {
				var rows int
				if err := service.store.Pool.QueryRow(context.Background(), `
					select count(*) from asks where block_artifact_id = $1
				`, artifactID).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows, rows == 2
			})
			answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
			forged, err := pmdoc.Parse(":::ask{#forged urgency=\"low\" multiple=\"false\"}\nWhich queue drains first?\n\n- Fast: The short one.\n- Slow: The long one.\n:::\n")
			if err != nil {
				t.Fatalf("parse the unindexed ask block: %v", err)
			}
			// A browser forges stored attributes onto both blocks: an answerer the ask's node
			// does not hold, and a state on a block whose ask is open.
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				loose, indexed := blockByID(tree, "loose"), blockByID(tree, "region")
				if loose == nil || indexed == nil {
					t.Fatal("the document lost one of its ask blocks")
				}
				loose.Attrs.Block["state"], loose.Attrs.Block["answered_by"] = "answered", "mallory"
				indexed.Attrs.Block["answered_by"] = "mallory"
				if row.unindexed {
					block := forged.Children[0]
					block.Attrs.Block["state"], block.Attrs.Block["answered_by"] = "answered", "mallory"
					tree.Children = append(tree.Children, block)
				}
				return tree
			})
			if row.twoBuilds {
				serveTwoBuilds(t, service.store)
			}

			ops := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			// The expectation comes from the tree the room holds, which carries the ask blocks'
			// stored attributes; the text an agent reads has them taken off (asUploaded), and a
			// version keeps them.
			_, want, wantErr := editCostAnswerOf(t, liveTree(t, service, artifactID), ops...)
			if wantErr != nil {
				t.Fatalf("this tree's own operations refused the paragraph edit: %v", wantErr)
			}
			if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
				t.Fatalf("the paragraph edit answered %v, want it taken", err)
			}
			stored := versionMarkdown(t, service.store, artifactID, latestVersionNumber(t, service, artifactID))
			t.Logf("the version the edit wrote:\n%s", stored)
			if stored != want {
				t.Fatalf("the version holds %q, want %q, the whole render of the tree the operations leave", stored, want)
			}
			var renderer *int
			if err := service.store.Pool.QueryRow(context.Background(), `
				select renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, artifactID).Scan(&renderer); err != nil {
				t.Fatalf("read the stripped version's render stamp: %v", err)
			}
			if renderer == nil || *renderer != pmdoc.RendererVersion {
				t.Errorf("the stripped version's renderer is %v, want %d", renderer, pmdoc.RendererVersion)
			}
			for _, block := range []string{"loose", "region"} {
				t.Logf("the %s ask block opens %q", block, askOpeningLine(stored, block))
			}
			// The indexed, answered ask keeps the state its node holds, whichever tree wrote the
			// version.
			if indexed := askOpeningLine(stored, "region"); !strings.Contains(indexed, `state="answered"`) {
				t.Errorf("the indexed ask block opens %q, want it to hold the state its node holds", indexed)
			}
			editCostStoredTextIs(t, service, artifactID, want)
		})
	}
	for _, row := range editCostCopyWordingRows() {
		t.Run("copy/"+row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := editCostRoom(t, row.document())
			seedEditCostCopySource(t, service, artifactID, row.id, row.change)
			ops := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			tree, _, err := editCostAnswerOf(t, liveTree(t, service, artifactID), ops...)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := service.store.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			stripped, err := currentStorableVersionTree(tx, artifactID, tree)
			if err != nil {
				t.Fatal(err)
			}
			want, err := documentMarkdown(stripped)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
				t.Fatal(err)
			}
			stored := versionMarkdown(t, service.store, artifactID, latestVersionNumber(t, service, artifactID))
			if stored != want {
				t.Fatalf("the copy's version is %q, want the whole strip's %q", stored, want)
			}
			opener := askOpeningLine(stored, row.id)
			if got := strings.Contains(opener, `state="answered"`); got != row.keeps {
				t.Fatalf("the copy opens %q, kept its state=%t, want %t", opener, got, row.keeps)
			}
		})
	}
}

// editCostChecksDocument is a document of a paragraph the browser and the agent write in turn and
// one check block, whose attributes marks adds to and whose words are words.
func editCostChecksDocument(paragraph, marks, words string) string {
	return paragraph + "\n\n:::check{#c-first " + firstCheck + marks + "}\n" + words + "\n:::\n"
}

// Approval carries over an untouched check gaining marks, but not over changed check words
// or unrelated changed text, and each agent edit makes the carry decision the base makes under an
// approved version another renderer stamped, one this renderer stored in another spelling, and one
// in a room opened after a newer version was stored. Each row approves a version, applies a
// browser change, and inspects the carried approval of each agent edit after it.
func TestAnApprovalCarriesOverAnUntouchedMarkedCheck(t *testing.T) {
	t.Parallel()
	const approvedParagraph = "Intro paragraph stands as the approval found it."
	const browserParagraph = "Intro paragraph stands as the browser left it."
	for _, row := range []struct {
		name         string
		marks, words string
		carries      bool
	}{
		{
			name:    "a check the browser marked, the paragraph restored",
			marks:   gainedMarks,
			words:   firstWords,
			carries: true,
		},
		{
			name:    "the check's words changed beside the mark",
			marks:   gainedMarks,
			words:   "The first check passes twice.",
			carries: false,
		},
		{
			name:    "no mark, the check's words changed",
			marks:   "",
			words:   "The first check passes twice.",
			carries: false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			approved := editCostChecksDocument(approvedParagraph, "", firstWords)
			database, service, artifactID := seededChecksDocument(t, approved)
			if stored := storedVersionMarkdown(t, database, artifactID, 1); stored != approved {
				t.Fatalf("version 1 = %q, want the approved text %q byte for byte", stored, approved)
			}
			approveStoredVersion(t, database, artifactID, 1, "alice")

			// The browser writes: the check's marks and words as the row says, and the paragraph
			// it leaves for the agent to restore.
			browser, err := pmdoc.Parse(editCostChecksDocument(browserParagraph, row.marks, row.words))
			if err != nil {
				t.Fatalf("parse the browser's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return browser })

			ops := []model.EditOp{{Op: "replace", Find: browserParagraph, With: approvedParagraph}}
			if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
				t.Fatalf("the agent's edit answered %v, want it taken", err)
			}
			number := latestVersionNumber(t, service, artifactID)
			if number != 2 {
				t.Fatalf("the agent's edit left version %d, want version 2", number)
			}
			t.Logf("version 2:\n%s", storedVersionMarkdown(t, database, artifactID, number))
			reviews, approvals := carriedReviews(t, database, artifactID)
			if row.carries {
				if reviews != 2 || approvals != 1 {
					t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version %d", reviews, approvals, number)
				}
				requireCarriesVersion(t, database, artifactID, number, 1)
				return
			}
			if reviews != 1 || approvals != 0 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
			}
		})
	}
	for _, row := range editCostCarryCases() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, approved := editCostCarryRoom(t, row)
			database := service.store
			reviews, approvals := 1, 0
			for index, edit := range row.edits {
				before := latestVersionNumber(t, service, artifactID)
				if _, err := editCostApply(service, artifactID, edit.ops, nil); err != nil {
					t.Fatalf("the agent's edit %d answered %v, want it taken", index+1, err)
				}
				number := latestVersionNumber(t, service, artifactID)
				if number <= before {
					t.Fatalf("the agent's edit %d left version %d, want the version it wrote past %d", index+1, number, before)
				}
				t.Logf("version %d:\n%s", number, versionMarkdown(t, database, artifactID, number))
				if edit.carries {
					reviews, approvals = reviews+1, approvals+1
				}
				if got, events := carriedReviews(t, database, artifactID); got != reviews || events != approvals {
					t.Fatalf("after the agent's edit %d, reviews = %d and artifact.approved events = %d; want %d and %d, the base's carry decision (carried %t)", index+1, got, events, reviews, approvals, edit.carries)
				}
				if edit.carries {
					requireCarriesVersion(t, database, artifactID, number, approved)
				}
			}
		})
	}
}

type editCostCarryCase struct {
	name     string
	approved string
	stamp    int
	respell  func(stored string) string
	answer   string
	browse   func(t *testing.T, tree *pmdoc.Node) *pmdoc.Node
	reopened bool
	edits    []editCostCarryEdit
}

type editCostCarryEdit struct {
	ops     []model.EditOp
	carries bool
}

func editCostCarryCases() []editCostCarryCase {
	const approvedParagraph = "Intro paragraph stands as the approval found it."
	const browserParagraph = "Intro paragraph stands as the browser left it."
	const reworded = "The first check passes twice."
	restore := []model.EditOp{{Op: "replace", Find: browserParagraph, With: approvedParagraph}}
	approved := editCostChecksDocument(approvedParagraph, "", firstWords)
	browser := func(marks, words string) func(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
		return func(t *testing.T, _ *pmdoc.Node) *pmdoc.Node {
			t.Helper()
			tree, err := pmdoc.Parse(editCostChecksDocument(browserParagraph, marks, words))
			if err != nil {
				t.Fatalf("parse the browser's text: %v", err)
			}
			return tree
		}
	}
	return []editCostCarryCase{
		{
			name:     "a warm room under an approval another renderer stamped, two edits",
			approved: approved,
			stamp:    pmdoc.RendererVersion - 1,
			browse:   browser(gainedMarks, reworded),
			edits: []editCostCarryEdit{
				{ops: restore, carries: false},
				{ops: []model.EditOp{{Op: "replace", Find: reworded, With: firstWords}}, carries: true},
			},
		},
		{
			name:     "an approval this renderer stamped and stored in another spelling, the spelling restored",
			approved: approved,
			stamp:    pmdoc.RendererVersion,
			respell:  func(stored string) string { return strings.Replace(stored, "found it.", `found it\.`, 1) },
			browse:   browser("", firstWords),
			edits:    []editCostCarryEdit{{ops: restore, carries: false}},
		},
		{
			name:     "a room opened after a newer version, a check the browser marked",
			approved: approved,
			stamp:    pmdoc.RendererVersion,
			browse:   browser(gainedMarks, firstWords),
			reopened: true,
			edits:    []editCostCarryEdit{{ops: restore, carries: true}},
		},
		{
			name:     "a room opened after a newer version, the check's words changed beside the mark",
			approved: approved,
			stamp:    pmdoc.RendererVersion,
			browse:   browser(gainedMarks, reworded),
			reopened: true,
			edits:    []editCostCarryEdit{{ops: restore, carries: false}},
		},
		{
			name: "a room opened after a newer version, answered asks and no check mark",
			approved: approvedParagraph + "\n\n" +
				":::ask{#ship urgency=\"low\" multiple=\"false\"}\nShip it on Friday?\n\n- Yes: On Friday.\n- No: Later.\n:::\n\n" +
				":::check{#c-first " + firstCheck + "}\n" + firstWords + "\n:::\n",
			stamp:  pmdoc.RendererVersion,
			answer: "ship",
			browse: func(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
				t.Helper()
				tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: browserParagraph}}
				return tree
			},
			reopened: true,
			edits:    []editCostCarryEdit{{ops: restore, carries: true}},
		},
	}
}

func editCostCarryRoom(t *testing.T, row editCostCarryCase) (*Service, string, int) {
	t.Helper()
	database, service, artifactID := seededChecksDocument(t, row.approved)
	if row.answer != "" {
		service.SettleNow(artifactID)
		testwait.Until(t, "settlement to index the ask block", func() (int, bool) {
			var rows int
			if err := database.Pool.QueryRow(context.Background(), `
				select count(*) from asks where block_artifact_id = $1 and block_id = $2
			`, artifactID, row.answer).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows, rows == 1
		})
	}
	approved := latestVersionNumber(t, service, artifactID)
	if row.respell != nil {
		stored := versionMarkdown(t, database, artifactID, approved)
		respelled := row.respell(stored)
		if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != stored || respelled == stored {
			t.Fatalf("the respelled approved version %q renders %q (%v), want another spelling of %q", respelled, again, err, stored)
		}
		if _, err := database.Pool.Exec(context.Background(), `
			update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2
		`, artifactID, approved, respelled); err != nil {
			t.Fatalf("store the approved version %d in another spelling: %v", approved, err)
		}
	}
	stampVersionRenderer(t, service, artifactID, approved, row.stamp)
	approveStoredVersion(t, database, artifactID, approved, "alice")
	if row.answer != "" {
		answerBlockAs(t, service, artifactID, row.answer, "alice", []string{"Yes"})
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node { return row.browse(t, tree) })
	if row.reopened {
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest <= approved {
			t.Fatalf("the document's latest version is %d, want one past the approved version %d", latest, approved)
		}
		closeDocumentRoom(t, service, artifactID)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("open the document's room again: %v", err)
		}
	}
	return service, artifactID, approved
}

// editCostCraftedRoom is a service whose document holds the two paragraphs of editCostBody, with
// craft run on the text of the first one inside one transaction, so a row can put content in a
// text that no write of this package writes: what a crafted browser client can send. The document
// is stored as its whole history, and no room holds it when the service starts.
func editCostCraftedRoom(t *testing.T, craft func(txn *crdt.Transaction, text *crdt.YXmlText)) (*Service, string) {
	t.Helper()
	return editCostCraftedRoomTo(t, nil, craft)
}

// editCostCraftedRoomTo is editCostCraftedRoom with the service writing its lines to logger, for
// a row that reads the lines one edit of that document logs.
func editCostCraftedRoomTo(t *testing.T, logger *slog.Logger, craft func(txn *crdt.Transaction, text *crdt.YXmlText)) (*Service, string) {
	t.Helper()
	tree, err := parseInput(editCostBody)
	if err != nil {
		t.Fatalf("parse the crafted room's document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the crafted room's document: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the crafted room's document: %v", err)
	}
	text := openingText(doc, "Alpha paragraph")
	if text == nil {
		t.Fatal("the crafted room's document holds no first paragraph")
	}
	doc.Transact(func(txn *crdt.Transaction) { craft(txn, text) }, nil)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("store the crafted room's document: %v", err)
	}
	service := newTestServiceOnTo(t, database, logger)
	service.settle = stagedAhead
	return service, artifactID
}

// editCostContentRow is one row of the content-type inventory: the ygo content type it puts in
// paragraph A's text, how it puts it there, and whether the layout flags the block for a reader
// the transaction refuses.
type editCostContentRow struct {
	// types are the ygo content types this row stands for.
	types []string
	name  string
	// craft puts the row's content in the text, and answers the refusal where ygo will not let a
	// text hold it at all.
	craft func(txn *crdt.Transaction, text *crdt.YXmlText)
	// craftDoc puts the row's content in the text when crafting needs a remote V1 update on doc.
	craftDoc func(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText)
	// refused says ygo refuses the content a text is asked to hold, so the row asserts that
	// refusal and no flag.
	refused bool
	// flagged says the layout flags paragraph A for the transaction reader.
	flagged bool
}

// editCostContentRows is one row for each text content type ygo holds, built by hand and checked
// against the inventory of the ygo version this build pins (TestEveryTextContentTypeHasAFlagRow).
func editCostContentRows() []editCostContentRow {
	return []editCostContentRow{
		{
			types: []string{"ContentString"},
			name:  "a string",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) { text.Insert(txn, 0, "Crafted ", nil) },
		},
		{
			types: []string{"ContentDeleted"},
			name:  "deleted content",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.Insert(txn, 0, "gone ", nil)
				text.Delete(txn, 0, 5)
			},
		},
		{
			types: []string{"ContentFormat"},
			name:  "a format marker",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				// Use a valid mark-attribute object so this row flags the content type,
				// not a malformed mark.
				text.Format(txn, 0, 5, crdt.Attributes{"strong": crdt.Attributes{"marker": "**"}})
			},
		},
		{
			types: []string{"ContentEmbed"},
			name:  "a string embed",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, "an embedded string", nil)
			},
			flagged: true,
		},
		{
			types: []string{"ContentEmbed"},
			name:  "a map embed",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, map[string]any{"kind": "image"}, nil)
			},
			flagged: true,
		},
		{
			types: []string{"ContentBinary"},
			name:  "binary content",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, []byte{0x01, 0x02, 0x03}, nil)
			},
			flagged: true,
		},
		{
			types: []string{"ContentAny", "ContentJSON"},
			name:  "a list of values",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, []any{"one", 2.0}, nil)
			},
			flagged: true,
		},
		{
			types: []string{"ContentType"},
			name:  "a shared type",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, crdt.NewMapPrelim(), nil)
			},
			refused: true,
		},
		{
			types: []string{"ContentDoc"},
			name:  "a subdocument",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, crdt.New(), nil)
			},
			refused: true,
		},
		{
			types:    []string{"ContentMove"},
			name:     "a move",
			craftDoc: editCostCraftContentMove,
			flagged:  true,
		},
	}
}

// Every text content type ygo holds has a row here, and each row says whether the layout flags
// the block whose text holds it for a reader the transaction refuses. The inventory is built from
// ygo's own source at the tag this build pins, so a type a later ygo adds fails this test until
// it has a row. The test requires LayoutFlagsForTest rather than a whole-document stand-in.
func TestEveryTextContentTypeHasAFlagRow(t *testing.T) {
	t.Parallel()
	held := editCostYgoContentTypes(t)
	covered := map[string]bool{}
	for _, row := range editCostContentRows() {
		for _, name := range row.types {
			covered[name] = true
		}
	}
	for _, name := range held {
		if !covered[name] {
			t.Errorf("ygo's %s has no row here: every text content type needs one", name)
		}
	}
	for name := range covered {
		if !slices.Contains(held, name) {
			t.Errorf("this test holds a row for %s, which the ygo it pins does not name", name)
		}
	}
	t.Logf("ygo's text content types: %v", held)

	for _, row := range editCostContentRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.refused {
				if refusal := editCostCraftRefusal(t, row.craft); refusal == nil {
					t.Fatalf("ygo let a text hold %s, want it refused", row.name)
				} else {
					t.Logf("ygo refuses a text %s: %v", row.name, refusal)
				}
				return
			}
			var service *Service
			var artifactID string
			if row.craftDoc != nil {
				service, artifactID = editCostCraftedDocRoom(t, row.craftDoc)
			} else {
				service, artifactID = editCostCraftedRoom(t, row.craft)
			}
			ops := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
			_, editErr := editCostApply(service, artifactID, ops, nil)
			flags, flagged := editCostLayoutFlags(t, service, artifactID)
			if !flagged {
				t.Fatalf("this tree's *Service holds no LayoutFlagsForTest(string) []byte method, which the flag of each block is read through: the per-block flag is the head's (head only). The edit of the block beside %s answered %v", row.name, editErr)
			}
			alpha := editCostAlphaBlock(t, service, artifactID)
			if flags[alpha] != row.flagged {
				t.Fatalf("the layout flags the block holding %s = %t, want %t", row.name, flags[alpha], row.flagged)
			}
		})
	}
}

// editCostCraftRefusal is the refusal, as an error or a recovered panic, of asking a text to hold
// what craft writes, and nil where ygo wrote it.
func editCostCraftRefusal(t *testing.T, craft func(txn *crdt.Transaction, text *crdt.YXmlText)) (refusal error) {
	t.Helper()
	defer func() {
		if raised := recover(); raised != nil {
			refusal = fmt.Errorf("%v", raised)
		}
	}()
	tree, err := parseInput(editCostBody)
	if err != nil {
		t.Fatalf("parse the refusal row's document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the refusal row's document: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the refusal row's document: %v", err)
	}
	text := openingText(doc, "Alpha paragraph")
	if text == nil {
		t.Fatal("the refusal row's document holds no first paragraph")
	}
	doc.Transact(func(txn *crdt.Transaction) { craft(txn, text) }, nil)
	return nil
}

// editCostCraftedDocRoom is editCostCraftedRoom for a content row that injects a remote V1 update
// into doc rather than calling a local YXmlText method.
func editCostCraftedDocRoom(t *testing.T, craftDoc func(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText)) (*Service, string) {
	t.Helper()
	tree, err := parseInput(editCostBody)
	if err != nil {
		t.Fatalf("parse the crafted room's document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the crafted room's document: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the crafted room's document: %v", err)
	}
	text := openingText(doc, "Alpha paragraph")
	if text == nil {
		t.Fatal("the crafted room's document holds no first paragraph")
	}
	craftDoc(t, doc, text)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("store the crafted room's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	return service, artifactID
}

// editCostCraftContentMove applies a real V1 update carrying a wireMove (tag 11, ContentMove) item
// whose origin is a live item inside text, so ygo decodes and integrates a ContentMove into text.
func editCostCraftContentMove(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText) {
	t.Helper()
	originClient := doc.ClientID()
	originClock := doc.StateVector()[originClient]
	doc.Transact(func(txn *crdt.Transaction) {
		text.Insert(txn, 0, "m", nil)
	}, nil)
	sv := doc.StateVector()
	moveClient := originClient + 1
	for sv[moveClient] != 0 || moveClient == 0 {
		moveClient++
	}
	// V1 update: 1 client, 1 struct, client=moveClient, clock=0, info=wireMove(11)|flagHasOrigin(0x80),
	// origin=(originClient, originClock) to inherit text as parent, ContentMove target=(originClient, originClock, len=1),
	// and an empty delete set (0 clients).
	var update []byte
	update = binary.AppendUvarint(update, 1)
	update = binary.AppendUvarint(update, 1)
	update = binary.AppendUvarint(update, uint64(moveClient))
	update = binary.AppendUvarint(update, 0)
	update = append(update, 11|0x80)
	update = binary.AppendUvarint(update, uint64(originClient))
	update = binary.AppendUvarint(update, originClock)
	update = binary.AppendUvarint(update, uint64(originClient))
	update = binary.AppendUvarint(update, originClock)
	update = binary.AppendUvarint(update, 1)
	update = binary.AppendUvarint(update, 0)
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("apply crafted ContentMove update: %v", err)
	}
	sawMove := false
	doc.View(func(*crdt.ApplyView) {
		text.EachContentKind(func(kind crdt.ContentKind, _ reflect.Kind) bool {
			if kind == crdt.ContentKindMove {
				sawMove = true
				return false
			}
			return true
		})
	})
	if !sawMove {
		t.Fatal("crafted ContentMove update did not integrate a ContentMove item into the paragraph text")
	}
}

const editCostYgoCRDTSourcesEnv = "DOCS_TEST_YGO_CRDT_SOURCES"

// editCostYgoContentTypes is every content type the ygo this build pins holds: the types of its
// crdt package whose name opens with Content and which have a Len() uint64 method, read from the
// module's own source with go/parser, so the inventory is ygo's and not a list copied here. Under
// Bazel it reads the declared runfile sources filtered with the running binary's build constraints;
// outside Bazel, go list names the package's directory and active non-test files.
func editCostYgoContentTypes(t *testing.T) []string {
	t.Helper()
	files := editCostYgoCRDTSourceFiles(t)
	fileSet := token.NewFileSet()
	named := map[string]bool{}
	lengths := map[string]bool{}
	for _, path := range files {
		file, err := parser.ParseFile(fileSet, path, nil, 0)
		if err != nil {
			t.Fatalf("parse ygo's crdt package: %v", err)
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					typed, ok := spec.(*ast.TypeSpec)
					if ok && strings.HasPrefix(typed.Name.Name, "Content") {
						named[typed.Name.Name] = true
					}
				}
			case *ast.FuncDecl:
				if declaration.Name.Name != "Len" || declaration.Recv == nil || len(declaration.Recv.List) != 1 {
					continue
				}
				star, ok := declaration.Recv.List[0].Type.(*ast.StarExpr)
				if !ok {
					continue
				}
				receiver, ok := star.X.(*ast.Ident)
				if ok {
					lengths[receiver.Name] = true
				}
			}
		}
	}
	types := make([]string, 0, len(named))
	for name := range named {
		if lengths[name] {
			types = append(types, name)
		}
	}
	slices.Sort(types)
	return types
}

func editCostYgoCRDTSourceFiles(t *testing.T) []string {
	t.Helper()
	srcdir := os.Getenv("TEST_SRCDIR")
	declared, declaredSet := os.LookupEnv(editCostYgoCRDTSourcesEnv)
	if srcdir != "" || declaredSet || os.Getenv("GO_TEST_RUN_FROM_BAZEL") != "" || os.Getenv("BAZEL_TEST") != "" {
		return editCostYgoDeclaredCRDTSources(t, srcdir, declared)
	}
	out, err := exec.Command("go", "list", "-f", "{{.Dir}}{{range .GoFiles}}\n{{.}}{{end}}", "github.com/reearth/ygo/crdt").Output()
	if err != nil {
		t.Fatalf("find the crdt package of the ygo module this build pins: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 || lines[0] == "" {
		t.Fatalf("go list names no directory or no file of ygo's crdt package: %q", out)
	}
	dir, names := lines[0], lines[1:]
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

func editCostYgoDeclaredCRDTSources(t *testing.T, srcdir, declared string) []string {
	t.Helper()
	if srcdir == "" {
		t.Fatalf("TEST_SRCDIR must be set when reading declared ygo crdt sources")
	}
	entries := strings.Fields(declared)
	if len(entries) == 0 {
		t.Fatalf("%s must name ygo's crdt source runfiles under TEST_SRCDIR", editCostYgoCRDTSourcesEnv)
	}
	ctx, archTagsKnown, err := editCostBinaryBuildContext()
	if err != nil {
		t.Fatalf("determine effective build context for ygo crdt sources: %v", err)
	}
	dir := ""
	files := make([]fs.FileInfo, 0, len(entries))
	for _, rel := range entries {
		path := filepath.Join(srcdir, filepath.FromSlash(rel))
		if dir == "" {
			dir = filepath.Dir(path)
		} else if filepath.Dir(path) != dir {
			t.Fatalf("%s must name files in one directory, got %q and %q", editCostYgoCRDTSourcesEnv, dir, filepath.Dir(path))
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat declared ygo crdt source %q: %v", rel, err)
		}
		files = append(files, info)
	}
	slices.SortFunc(files, func(a, b fs.FileInfo) int {
		return strings.Compare(a.Name(), b.Name())
	})
	ctx.ReadDir = func(path string) ([]fs.FileInfo, error) {
		if path != dir {
			return nil, fmt.Errorf("ygo crdt source directory %q is not the declared directory %q", path, dir)
		}
		return files, nil
	}
	pkg, err := ctx.ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("select declared ygo crdt sources: %v", err)
	}
	for _, tag := range pkg.AllTags {
		if strings.HasPrefix(tag, "goexperiment.") || tag == "boringcrypto" ||
			(!archTagsKnown && strings.HasPrefix(tag, ctx.GOARCH+".")) {
			t.Fatalf("ygo's crdt package uses build tag %q whose effective value cannot be established from binary build info", tag)
		}
	}
	if len(pkg.GoFiles) == 0 {
		t.Fatalf("%s selected no active non-test Go files from %d declared runfiles", editCostYgoCRDTSourcesEnv, len(entries))
	}
	paths := make([]string, 0, len(pkg.GoFiles))
	for _, name := range pkg.GoFiles {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

func editCostBinaryBuildContext() (build.Context, bool, error) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return build.Context{}, false, errors.New("test binary carries no build info")
	}
	ctx := build.Context{
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		Compiler:    runtime.Compiler,
		ReleaseTags: build.Default.ReleaseTags,
	}
	cgoSet := false
	archTagsKnown := false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "CGO_ENABLED":
			switch setting.Value {
			case "1":
				ctx.CgoEnabled = true
				cgoSet = true
			case "0":
				ctx.CgoEnabled = false
				cgoSet = true
			default:
				return build.Context{}, false, fmt.Errorf("invalid CGO_ENABLED build setting %q", setting.Value)
			}
		case "-tags":
			ctx.BuildTags = append(ctx.BuildTags, strings.Split(setting.Value, ",")...)
		case "-race", "-msan", "-asan":
			if setting.Value == "true" {
				ctx.BuildTags = append(ctx.BuildTags, strings.TrimPrefix(setting.Key, "-"))
			}
		default:
			tags, matched, err := editCostArchToolTags(runtime.GOARCH, setting.Key, setting.Value)
			if err != nil {
				return build.Context{}, false, err
			}
			if matched {
				ctx.ToolTags = append(ctx.ToolTags, tags...)
				archTagsKnown = true
			}
		}
	}
	if !cgoSet {
		return build.Context{}, false, errors.New("test binary build info omits CGO_ENABLED")
	}
	return ctx, archTagsKnown, nil
}

func editCostArchToolTags(goarch, key, value string) ([]string, bool, error) {
	switch goarch {
	case "amd64":
		if key != "GOAMD64" {
			return nil, false, nil
		}
		v, ok := strings.CutPrefix(value, "v")
		level, err := strconv.Atoi(v)
		if !ok || err != nil || level < 1 || level > 4 {
			return nil, false, fmt.Errorf("invalid GOAMD64 build setting %q", value)
		}
		tags := make([]string, 0, level)
		for i := 1; i <= level; i++ {
			tags = append(tags, fmt.Sprintf("amd64.v%d", i))
		}
		return tags, true, nil
	case "arm64":
		if key != "GOARM64" {
			return nil, false, nil
		}
		ver, _, _ := strings.Cut(value, ",")
		majorStr, minorStr, ok := strings.Cut(strings.TrimPrefix(ver, "v"), ".")
		major, err1 := strconv.Atoi(majorStr)
		minor, err2 := strconv.Atoi(minorStr)
		if !strings.HasPrefix(ver, "v") || !ok || err1 != nil || err2 != nil || (major != 8 && major != 9) || minor < 0 || minor > 9 {
			return nil, false, fmt.Errorf("invalid GOARM64 build setting %q", value)
		}
		var tags []string
		for i := 0; i <= minor; i++ {
			tags = append(tags, fmt.Sprintf("arm64.v%d.%d", major, i))
		}
		if major == 9 {
			for i := 0; i <= minor+5 && i <= 9; i++ {
				tags = append(tags, fmt.Sprintf("arm64.v8.%d", i))
			}
		}
		return tags, true, nil
	}
	return nil, false, nil
}

// editCostLayoutFlags reads the room's per-block transaction-reader flags through
// LayoutFlagsForTest, returning false when the method is unavailable.
func editCostLayoutFlags(t *testing.T, service *Service, artifactID string) (map[string]bool, bool) {
	t.Helper()
	values, held := callServiceHookForTest(t, service, "LayoutFlagsForTest", artifactID)
	if !held {
		return nil, false
	}
	encoded, _ := values[0].Interface().([]byte)
	flags := map[string]bool{}
	if err := json.Unmarshal(encoded, &flags); err != nil {
		t.Fatalf("decode the layout's flags %s: %v", encoded, err)
	}
	return flags, true
}

// editCostAlphaBlock is the id of the document's first paragraph, the one a crafted row's content
// stands in.
func editCostAlphaBlock(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		state := readPointStoredState(t, service, artifactID)
		var err error
		live, err = buildFork(crdt.NewClientID(), state)
		if err != nil {
			t.Fatalf("decode the crafted document to read its first block id: %v", err)
		}
	}
	fragment := live.GetXmlFragment(fragmentName)
	var id string
	live.View(func(view *crdt.ApplyView) {
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			if element, ok := child.(*crdt.YXmlElement); ok {
				value, _ := view.XMLAttribute(element, pmdoc.BlockIDAttr)
				id, _ = value.(string)
			}
			return false
		})
	})
	if id == "" {
		t.Fatal("the document holds no identified first block")
	}
	return id
}

// editCostLogFields is the key=value pairs of one line a slog text handler wrote, with each
// quoted value unquoted.
func editCostLogFields(t *testing.T, line string) map[string]string {
	t.Helper()
	fields := map[string]string{}
	rest := strings.TrimSuffix(line, "\n")
	for rest != "" {
		rest = strings.TrimLeft(rest, " ")
		key, after, found := strings.Cut(rest, "=")
		if !found {
			break
		}
		if strings.Contains(key, " ") {
			// The handler's message, which holds spaces and no `=` of its own.
			_, key, _ = strings.Cut(key, " ")
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				t.Fatalf("read the value of %s in %q: %v", key, line, err)
			}
			unquoted, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("read the value of %s in %q: %v", key, line, err)
			}
			value, rest = unquoted, after[len(quoted):]
		} else {
			value, rest, _ = strings.Cut(after, " ")
		}
		fields[key] = value
	}
	return fields
}

// editCostAgentEditLine is the one `dispatch: agent edit` line written since mark, with its
// fields, and false where none was written.
func editCostAgentEditLine(t *testing.T, logs *storetest.LockedLog, mark int) (map[string]string, bool) {
	t.Helper()
	logged := logs.String()
	if mark > len(logged) {
		mark = len(logged)
	}
	var lines []string
	for line := range strings.Lines(logged[mark:]) {
		if strings.Contains(line, "dispatch: agent edit") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil, false
	}
	if len(lines) > 1 {
		t.Fatalf("the edit logged %d `dispatch: agent edit` lines, want one:\n%s", len(lines), strings.Join(lines, ""))
	}
	return editCostLogFields(t, lines[0]), true
}

// Whole renders injected at read-back and writtenRendering must both appear in `whole`.
// The test requires the recorder and its site-control method.
func TestTheRecorderSeesAWholeRenderOnEveryPath(t *testing.T) {
	t.Parallel()
	for _, site := range []string{"read-back", "writtenRendering"} {
		t.Run(site, func(t *testing.T) {
			t.Parallel()
			service, artifactID := editCostRoom(t, editCostBody)
			if _, held := callServiceHookForTest(t, service, "SetWholeRenderSiteForTest", site); !held {
				t.Fatalf("this tree's *Service holds no SetWholeRenderSiteForTest(string) method, which puts a whole render at %s: the recorder's control is the head's (head only)", site)
			}
			ops := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
				t.Fatalf("the edit answered %v, want it taken", err)
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatal("this tree's *Service holds no BlockWorkForTest method: the recorder is the head's (head only)")
			}
			found := false
			for _, whole := range work.Whole {
				found = found || whole.Site == site
			}
			if !found {
				t.Fatalf("the recorder holds %+v, want a whole render at %s", work.Whole, site)
			}
		})
	}
}

// Weigh the layout's per-block metadata on the 1 MiB prose fixture and report its parts beside
// TestAnEditedRoomHoldsOneCopyOfItsDocument's heap bound. The required LayoutAddedBytesForTest
// method supplies the measurement; job.sh runs this large fixture away from shared issue pods.
func TestTheLayoutsAddedBytesOnTheProseFixture(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostRoom(t, proseMarkdown(t, 1<<20))
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	values, held := callServiceHookForTest(t, service, "LayoutAddedBytesForTest", artifactID)
	if !held {
		t.Fatal("this tree's *Service holds no LayoutAddedBytesForTest(string) []byte method: the per-block values this issue adds to the layout are the head's (head only)")
	}
	encoded, _ := values[0].Interface().([]byte)
	var added struct {
		Blocks int            `json:"blocks"`
		Bytes  int            `json:"bytes"`
		Parts  map[string]int `json:"parts"`
	}
	if err := json.Unmarshal(encoded, &added); err != nil {
		t.Fatalf("decode the layout's added bytes %s: %v", encoded, err)
	}
	if added.Blocks == 0 {
		t.Fatal("the layout holds no blocks, so there is nothing to weigh")
	}
	t.Logf("the layout of the 1 MiB prose fixture: %d blocks, %d added bytes (%d per block), by part: %v",
		added.Blocks, added.Bytes, added.Bytes/added.Blocks, added.Parts)
	for _, part := range []string{
		"carry inputs", "ask wording digests", "block records", "stored readings",
		"uncreatable elements", "carried state", "declared question blocks", "stored ask attributes",
		"marked check", "footnote labels", "marked blocks", "span charges", "transaction reader",
		"partial records", "stored task identities", "re-read cache",
	} {
		if _, named := added.Parts[part]; !named {
			t.Errorf("the layout's added bytes name no part %q, which this issue's values hold", part)
		}
	}
	total := 0
	for _, bytes := range added.Parts {
		total += bytes
	}
	if total != added.Bytes {
		t.Errorf("the parts weigh %d bytes and the whole %d, want them equal", total, added.Bytes)
	}
}

// A document with transaction-reader-refused text takes the whole path. An edit elsewhere
// returns the reader's refusal; deleting the offending paragraph stores the expected remaining
// text. The recorder reports `refused content`, as does the committed delete's log line;
// the refused edit logs nothing. Recorder and log observations are required.
func TestARefusedContentDocumentTakesTheWholePath(t *testing.T) {
	t.Parallel()
	const cause = "refused content"
	for _, content := range []struct {
		name  string
		craft func(txn *crdt.Transaction, text *crdt.YXmlText)
	}{
		{"a string embed", func(txn *crdt.Transaction, text *crdt.YXmlText) {
			text.InsertEmbed(txn, 0, "an embedded string", nil)
		}},
		{"binary content", func(txn *crdt.Transaction, text *crdt.YXmlText) {
			text.InsertEmbed(txn, 0, []byte{0x01, 0x02, 0x03}, nil)
		}},
	} {
		for _, mode := range forkReadsModes {
			t.Run(content.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				logs, logger := testLogger(slog.LevelInfo)
				service, artifactID := editCostCraftedRoomTo(t, logger, content.craft)
				if !mode.cold {
					if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
						t.Fatalf("load the document's room: %v", err)
					}
				}

				// Editing paragraph B is refused and logs no committed edit.
				mark := logs.Len()
				edit := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
				if _, err := editCostApply(service, artifactID, edit, nil); err == nil {
					t.Fatalf("the edit beside %s was taken, want the refusal the whole read gives", content.name)
				} else {
					t.Logf("the edit beside %s answered %v", content.name, err)
				}
				if fields, logged := editCostAgentEditLine(t, logs, mark); logged {
					t.Errorf("the refused edit logged %v, want no `dispatch: agent edit` line", fields)
				}
				work, held := readBlockWork(t, service)
				if !held {
					t.Fatalf("this tree's *Service holds no BlockWorkForTest method, which the cause %q is read through: the recorder is the head's (head only)", cause)
				}
				if !editCostHoldsCause(work, cause) {
					t.Fatalf("the recorder holds %+v for the refused edit, want a whole render with the cause %q", work.Whole, cause)
				}

				// Deleting paragraph A stores the remaining text and logs its whole-work cause.
				mark = logs.Len()
				alpha := editCostAlphaBlock(t, service, artifactID)
				if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "delete", Block: alpha}}, nil); err != nil {
					t.Fatalf("the write deleting the refused paragraph answered %v, want it taken", err)
				}
				if stored := editCostStoredText(t, service, artifactID); !strings.Contains(stored, "Bravo paragraph stands") || strings.Contains(stored, "Alpha paragraph holds") {
					t.Fatalf("the delete stored %q, want the document without the refused paragraph", stored)
				}
				work, held = readBlockWork(t, service)
				if !held {
					t.Fatal("this tree's *Service holds no BlockWorkForTest method: the recorder is the head's (head only)")
				}
				if !editCostHoldsCause(work, cause) {
					t.Fatalf("the recorder holds %+v for the delete, want a whole render with the cause %q", work.Whole, cause)
				}
				fields, logged := editCostAgentEditLine(t, logs, mark)
				if !logged {
					t.Fatalf("the committed delete logged no `dispatch: agent edit` line; the log held:\n%s", logs.String()[mark:])
				}
				if !strings.Contains(fields["whole_causes"], cause) {
					t.Errorf("the delete's line holds whole_causes=%q, want it to name %q", fields["whole_causes"], cause)
				}
			})
		}
	}
}

// editCostHoldsCause reports whether the recorder holds a whole render made for cause.
func editCostHoldsCause(work blockWork, cause string) bool {
	for _, whole := range work.Whole {
		if whole.Cause == cause {
			return true
		}
	}
	return false
}

// A phrase a document holds many times is edited at the occurrence the edit names, and what the
// selection answers is what this tree's own operations answer on the same document: the heading
// quote matching two headings with the second chosen and a browser's edit of the unselected
// first one before it, a replace at one occurrence where every paragraph holds the phrase, a
// match spanning two blocks refused, a two-operation write with a browser's commit to an
// unselected paragraph between its operations, and a batch of two replaces at occurrence 0 on
// two paragraphs that each hold the text.
//
// TestAgentEditsTouchOnlyTheirBlocks checks that only the chosen block was read.
// TestARepeatedPhraseAllocatesNothingPerUnselectedMatch measures unselected-match allocations;
// neither work nor allocation assertions belong to this answer test.
func TestARepeatedPhraseReadsOnlyTheChosenOccurrence(t *testing.T) {
	t.Parallel()
	const phrase = "the shared phrase"
	occurrence := func(index int) *int { return &index }
	t.Run("a heading quote matching two headings, the second chosen", func(t *testing.T) {
		t.Parallel()
		service, artifactID := editCostRoom(t, "# Deploy\n\nFirst body.\n\n# Deploy\n\nSecond body.\n")
		// A browser edits the unselected first heading's section before the operation that
		// selects the second, which commits all the same.
		editAsConnectedPeer(t, service, artifactID, 1, editCostBrowser, replaceRun("First body.", "First body, edited."))
		waitForLandedAppends(t, service, artifactID)
		before := documentText(t, service, artifactID)
		chosen := []model.EditOp{{Op: "replace", Find: "Deploy", With: "Ship", Occurrence: occurrence(1)}}
		want, wantErr := editCostAnswer(t, before, chosen...)
		if wantErr != nil {
			t.Fatalf("this tree's own operations refused the chosen occurrence: %v", wantErr)
		}
		if _, err := editCostApply(service, artifactID, chosen, nil); err != nil {
			t.Fatalf("the edit of the second heading answered %v, want it taken", err)
		}
		number := latestVersionNumber(t, service, artifactID)
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
			t.Fatalf("version %d holds %q, want %q, the edit of the chosen heading", number, stored, want)
		}
		editCostStoredTextIs(t, service, artifactID, want)
	})
	t.Run("a replace at one occurrence where every paragraph holds the phrase", func(t *testing.T) {
		t.Parallel()
		document := strings.Repeat("A paragraph holds "+phrase+" among its words.\n\n", 5)
		service, artifactID := editCostRoom(t, document)
		before := documentText(t, service, artifactID)
		chosen := []model.EditOp{{Op: "replace", Find: phrase, With: "another phrase", Occurrence: occurrence(2)}}
		want, wantErr := editCostAnswer(t, before, chosen...)
		if wantErr != nil {
			t.Fatalf("this tree's own operations refused the chosen occurrence: %v", wantErr)
		}
		if _, err := editCostApply(service, artifactID, chosen, nil); err != nil {
			t.Fatalf("the edit at occurrence 2 answered %v, want it taken", err)
		}
		number := latestVersionNumber(t, service, artifactID)
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
			t.Fatalf("version %d holds %q, want %q, the edit of the chosen occurrence", number, stored, want)
		}
		editCostStoredTextIs(t, service, artifactID, want)
	})
	t.Run("a match spanning two blocks", func(t *testing.T) {
		t.Parallel()
		service, artifactID := editCostRoom(t, "A"+strings.Repeat(" ", 10)+"\n\nB\n")
		before := documentText(t, service, artifactID)
		spanning := []model.EditOp{{Op: "replace", Find: "A B", With: "C", Occurrence: occurrence(0)}}
		_, wantErr := editCostAnswer(t, before, spanning...)
		_, err := editCostApply(service, artifactID, spanning, nil)
		if got, want := editCostRefusalClass(err), editCostRefusalClass(wantErr); got != want {
			t.Fatalf("the spanning replace answered %s (%v), want %s", got, err, want)
		}
		if err == nil {
			t.Fatal("the spanning replace was taken, want it refused as spanning blocks")
		}
	})
	t.Run("a browser commit to an unselected paragraph between two operations", func(t *testing.T) {
		t.Parallel()
		document := "Alpha paragraph holds " + phrase + " the edit rewrites.\n\nBravo paragraph holds " + phrase + " and stands unselected.\n"
		service, artifactID := editCostRoom(t, document)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: phrase, With: "the rewritten phrase", Occurrence: occurrence(0)}}, editCostActor, nil); err != nil {
				return fmt.Errorf("operation 0: %w", err)
			}
			// The browser's update reaches the room while the write holds its fork, as a
			// keystroke between two operations does (editAsPeer applies it to the room itself).
			editAsPeer(t, service, artifactID, replaceRun("and stands unselected", "and stands unselected still"))
			outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, editCostActor, nil)
			if err != nil {
				return fmt.Errorf("operation 1: %w", err)
			}
			if !outcome.Changed {
				t.Error("the second operation changed nothing, want it taken")
			}
			return nil
		}); err != nil {
			t.Fatalf("the two-operation write answered %v, want it committed", err)
		}
	})
	t.Run("two replaces at occurrence 0 on two paragraphs", func(t *testing.T) {
		t.Parallel()
		service, artifactID := editCostRoom(t, "First paragraph holds X here.\n\nSecond paragraph holds X too.\n")
		before := documentText(t, service, artifactID)
		batch := []model.EditOp{
			{Op: "replace", Find: "X", With: "Y", Occurrence: occurrence(0)},
			{Op: "replace", Find: "X", With: "Z", Occurrence: occurrence(0)},
		}
		want, wantErr := editCostAnswer(t, before, batch...)
		if wantErr != nil {
			t.Fatalf("this tree's own operations refused the batch: %v", wantErr)
		}
		if _, err := editCostApply(service, artifactID, batch, nil); err != nil {
			t.Fatalf("the batch answered %v, want it taken", err)
		}
		number := latestVersionNumber(t, service, artifactID)
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
			t.Fatalf("version %d holds %q, want %q, the two replaces in order", number, stored, want)
		}
		editCostStoredTextIs(t, service, artifactID, want)
	})
}

// Conditional ID repair takes an already recorded strict-reader refusal rather
// than reading an untouched block again. A normal one-block edit remains sparse,
// and removing the refused content clears its cached error with its block flag.
func TestAConditionalRepairUsesCachedReaderRefusalsWithoutAWholeRead(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			service, artifactID := editCostCreatedRoom(t, proseMarkdown(t, 1<<20))
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatal(err)
			}
			var lastID string
			if refused {
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					last := tree.Children[len(tree.Children)-1]
					lastID = last.ID()
					last.Attrs.BlockID = pmdoc.Attr[string]{}
					return tree
				})
				if err := editCostBrowserWrite(service, artifactID, "Paragraph 0 holds", func(txn *crdt.Transaction, text *crdt.YXmlText) {
					text.InsertEmbed(txn, 0, "an embedded string", nil)
				}); err != nil {
					t.Fatal(err)
				}
				waitForLandedAppends(t, service, artifactID)
			}
			ops := []model.EditOp{{Op: "replace", Find: "Paragraph 4 holds", With: "Paragraph 4 firmly holds"}}
			_, err := editCostApply(service, artifactID, ops, replayValidToken(t, service, artifactID))
			if refused && !errors.Is(err, ErrDocSchema) || !refused && err != nil {
				t.Fatalf("the conditional edit answered %v, refused=%t", err, refused)
			}
			requireSparse := func(label string) {
				t.Helper()
				work, held := readBlockWork(t, service)
				if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
					t.Fatalf("%s: held=%t whole=%+v loaded=%+v, want no whole read or load", label, held, work.Whole, work.Loaded)
				}
				t.Logf("%s: whole=%+v loaded=%+v read=%+v", label, work.Whole, work.Loaded, work.Read)
			}
			requireSparse("one-block conditional edit of 1 MiB")
			if refused {
				if err := editCostBrowserWrite(service, artifactID, "", func(txn *crdt.Transaction, text *crdt.YXmlText) {
					text.Delete(txn, 0, 1)
				}); err != nil {
					t.Fatal(err)
				}
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[len(tree.Children)-1].Attrs.BlockID = pmdoc.Some(lastID)
					return tree
				})
				waitForLandedAppends(t, service, artifactID)
				if _, err := editCostApply(service, artifactID, ops, replayValidToken(t, service, artifactID)); err != nil {
					t.Fatalf("the edit after removing the refused content: %v", err)
				}
				requireSparse("the cleared block's next conditional edit")
			}
		})
	}
}
