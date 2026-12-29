package docs

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	editCostActor   = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	editCostBrowser = model.Actor{Kind: "user", ID: "alice"}
)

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

const editCostFrontMatter = "---\ntitle: a spec\n---\n\n"

type editCostGuardedRow struct {
	name     string
	markdown string
	tree     *pmdoc.Node
	ops      []model.EditOp
}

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

	for _, guarded := range []struct {
		name    string
		blocks  []*pmdoc.Node
		repair  int
	}{
		{"a link definition in a front-matter node, with a call after it", []*pmdoc.Node{
			opening("Opening paragraph."), front("---\n[x]: https://example.com\n---"), opening("A paragraph calls [x]."), alpha(), bravo(),
		}, 1},
		{"a code block whose later language line is fenced", []*pmdoc.Node{code("`\n~~~", "code"), alpha(), bravo()}, 0},
	} {
		guarded.blocks[guarded.repair].Attrs.BlockID = pmdoc.Some("verbatim-block")
		rows = append(rows, editCostGuardedRow{
			name:    guarded.name,
			tree:    &pmdoc.Node{Type: "doc", Children: guarded.blocks},
			ops:     []model.EditOp{{Op: "delete", Block: "verbatim-block"}},

		})
	}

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

		})
	}

	literalPadding := "|" + strings.Repeat(" h |", 1001) + "\n|" + strings.Repeat(" - |", 1001) + "\n" + strings.Repeat("| b |\n", 101)
	rows = append(rows, editCostGuardedRow{
		name:  "literal HTML tables past the read-back padding budget",
		tree:  &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{alpha(), midLine(html("\n\n" + literalPadding)), bravo()}},
		ops:   []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds the words the edit rewrites.", With: "- First item.\n- Second item."}},

	})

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

	return rows
}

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

func editCostOverBudgetTable() *pmdoc.Node {
	table := editCostWholeBudgetTable()
	table.Children = append(table.Children, &pmdoc.Node{Type: "table_row", Children: []*pmdoc.Node{{
		Type:     "table_cell",
		Attrs:    pmdoc.Attrs{Core: pmdoc.TableCellAttrs{Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(801.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0)}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}},
	}}})
	return table
}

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

type editCostContentRow struct {
	name     string
	craft    func(txn *crdt.Transaction, text *crdt.YXmlText)
	craftDoc func(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText)
	refused  bool
}

func editCostContentRows() []editCostContentRow {
	return []editCostContentRow{
		{

			name:  "a string",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) { text.Insert(txn, 0, "Crafted ", nil) },
		},
		{

			name:  "deleted content",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.Insert(txn, 0, "gone ", nil)
				text.Delete(txn, 0, 5)
			},
		},
		{

			name:  "a format marker",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {

				text.Format(txn, 0, 5, crdt.Attributes{"strong": crdt.Attributes{"marker": "**"}})
			},
		},
		{

			name:  "a string embed",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, "an embedded string", nil)
			},

		},
		{

			name:  "a map embed",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, map[string]any{"kind": "image"}, nil)
			},

		},
		{

			name:  "binary content",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, []byte{0x01, 0x02, 0x03}, nil)
			},

		},
		{

			name:  "a list of values",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, []any{"one", 2.0}, nil)
			},

		},
		{

			name:  "a shared type",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, crdt.NewMapPrelim(), nil)
			},
			refused: true,
		},
		{

			name:  "a subdocument",
			craft: func(txn *crdt.Transaction, text *crdt.YXmlText) {
				text.InsertEmbed(txn, 0, crdt.New(), nil)
			},
			refused: true,
		},
		{

			name:     "a move",
			craftDoc: editCostCraftContentMove,

		},
	}
}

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

	// Yjs V1 ContentMove inherits its text parent from the origin item.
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

func seedEditCostCopySource(t *testing.T, service *Service, artifactID, blockID string, change func(*model.AskEditPrevious)) {
	t.Helper()
	node := blockByID(liveTree(t, service, artifactID), blockID)
	if node == nil {
		t.Fatalf("the copy has no ask block %q", blockID)
	}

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

const (
	editCostMoreAlpha = "Alpha paragraph holds the words the edit rewrites."
	editCostMoreBravo = "Bravo paragraph stands untouched beside it."
	editCostMoreBody  = editCostMoreAlpha + "\n\n" + editCostMoreBravo + "\n"
)

func replayMoreShapes() []replayShape {
	first := 0
	editBravo := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands", Occurrence: &first}}
	stringEmbed := func(txn *crdt.Transaction, text *crdt.YXmlText) {
		text.InsertEmbed(txn, 0, "an embedded string", nil)
	}
	formatNotAnObject := func(txn *crdt.Transaction, text *crdt.YXmlText) {
		text.Format(txn, 0, 5, crdt.Attributes{"strong": "not an object"})
	}
	deleteAlpha := func(seed *pmdoc.Node) []replayEdit {
		ids := replayTopLevelIDs(seed)
		return []replayEdit{{name: "delete-the-crafted-paragraph", ops: []model.EditOp{{Op: "delete", Block: ids[0]}}}}
	}
	craftedRows := func(content editCostContentRow) []replayShape {
		name := strings.ReplaceAll(content.name, " ", "-")
		return []replayShape{
			{

				name:     "crafted/" + name + "-edit-the-neighbour",
				markdown: editCostMoreBody,
				craft:    content.craft,
				craftDoc: content.craftDoc,
				edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
			},
			{

				name:     "crafted/" + name + "-delete-the-crafted-paragraph",
				markdown: editCostMoreBody,
				craft:    content.craft,
				craftDoc: content.craftDoc,
				edits:    deleteAlpha,
			},
		}
	}

	var shapes []replayShape
	for _, content := range editCostContentRows() {
		if content.refused {
			continue
		}
		shapes = append(shapes, craftedRows(content)...)
	}
	shapes = append(shapes,
		replayShape{

			name:     "guarded/a-blank-empty-code-block",
			markdown: "```\n\n```\n\n" + editCostMoreBody,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{

			name:  "crafted/string-embed-conditional-beside-a-block-with-no-id",
			craft: stringEmbed,
			tree:  func() *pmdoc.Node { return editCostMoreTwoParagraphs(false) },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{

			name:  "crafted/earlier-untouched-embed-before-a-later-id-repair",
			craft: stringEmbed,
			tree: func() *pmdoc.Node {
				tree := editCostMoreTwoParagraphs(true)
				tree.Children = append(tree.Children, &pmdoc.Node{
					Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Charlie paragraph lacks its id."}},
				})
				return tree
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{

			name:  "crafted/format-not-an-object-conditional",
			craft: formatNotAnObject,
			tree:  func() *pmdoc.Node { return editCostMoreTwoParagraphs(true) },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{

			name:     "named/unknown-element-held",
			markdown: editCostMoreBody,
			inject:   true,
			edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
		},
		replayShape{

			name:     "named/unknown-element-absent",
			markdown: editCostMoreBody,
			edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
		},
		replayShape{

			name: "named/typed-block-with-a-repeated-id",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000021") },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{

			name: "named/typed-block-with-no-id",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000023") },
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Attrs.BlockID = pmdoc.Attr[string]{}
					return tree
				})
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{

			name: "named/paragraph-sharing-its-id-with-a-typed-block",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000021") },
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{name: "delete-the-paragraph", ops: []model.EditOp{{Op: "delete", Block: ids[0]}}}}
			},
		},
		replayShape{

			name:     "named/item-replacement-beside-an-unparseable-tree",
			markdown: "- foo one bar\n- two\n\n> [^n]: -\n> -\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "replace-inside-the-item", ops: []model.EditOp{{Op: "replace", Find: "one", With: "- a\n- b", Occurrence: &first}}}}
			},
		},
		replayShape{

			name:     "named/item-replacement-beside-blocks-that-parse",
			markdown: "- foo one bar\n- two\n\nAn untouched paragraph that parses back.\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "replace-inside-the-item", ops: []model.EditOp{{Op: "replace", Find: "one", With: "- a\n- b", Occurrence: &first}}}}
			},
		},
		replayShape{

			name: "named/answered-copy-of-another-documents-ask",
			markdown: editCostMoreAlpha + "\n\n" +
				":::ask{#copied urgency=\"low\" multiple=\"false\" state=\"answered\" copied_from=\"own-ask\" copied_from_document=\"11111111-1111-4111-8111-111111111111\"}\n" +
				"Which cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{

			name:     "named/two-anchor-only-edits-on-another-renderers-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreAnchoredUnderRenderer(pmdoc.RendererVersion + 1),
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:   "the-second-anchor-only-edit",
					before: editCostMoreRewriteMarked(first),
					ops:    editCostMoreRewriteMarked(first),
				}}
			},
		},
		replayShape{

			name:     "named/two-anchor-only-edits-on-a-respelled-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreAnchoredRespelled(),
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:   "the-second-anchor-only-edit",
					before: editCostMoreRewriteMarked(first),
					ops:    editCostMoreRewriteMarked(first),
				}}
			},
		},
		replayShape{

			name: "named/a-leading-empty-paragraph",
			tree: editCostMoreLeadingEmptyParagraph,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			name:     "named/an-edit-whose-bytes-differ-on-another-renderers-version",
			markdown: editCostMoreBody,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				stampVersionRenderer(t, service, artifactID, 1, pmdoc.RendererVersion-1)
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first), mustApply: true}}
			},
		},
		replayShape{
			name:     "named/an-unchanging-edit-on-this-renderers-respelled-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreRespelledByThisRenderer,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "the-anchor-only-edit", ops: []model.EditOp{{Op: "replace", Find: editCostMoreAlpha, With: editCostMoreAlpha}}, mustApply: true}}
			},
		},
	)
	return shapes
}

func editCostMoreEditAlpha(first int) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "holds the words", With: "now holds the words", Occurrence: &first}}
}

func editCostMoreRewriteMarked(first int) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "holds the words", With: "holds the words", Occurrence: &first}}
}

func editCostMoreTwoParagraphs(named bool) *pmdoc.Node {
	bravo := &pmdoc.Node{
		Type:     "paragraph",
		Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreBravo}},
	}
	if named {
		bravo.SetID("seed-90000032")
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000031")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		bravo,
	}}
}

func editCostMoreLeadingEmptyParagraph() *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000041")}},
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000042")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000043")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreBravo}},
		},
	}}
}

func editCostMoreTypedBlock(id string) *pmdoc.Node {
	callout := &pmdoc.Node{
		Type:  "callout",
		Attrs: pmdoc.Attrs{Block: pmdoc.BlockValues{"kind": "note", "title": ""}},
		Children: []*pmdoc.Node{{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000022")},
			Children: []*pmdoc.Node{{Type: "text", Text: "The callout stands untouched."}},
		}},
	}
	if id != "" {
		callout.SetID(id)
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000021")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		callout,
	}}
}

func editCostMoreAnchoredUnderRenderer(renderer int) func(t *testing.T, service *Service, artifactID string) {
	return func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		editCostMoreAnchor(t, service, artifactID)
		if _, err := service.store.Pool.Exec(context.Background(), `
			update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 1
		`, artifactID, renderer); err != nil {
			t.Fatalf("store version 1 under another renderer: %v", err)
		}
	}
}

func editCostMoreAnchoredRespelled() func(t *testing.T, service *Service, artifactID string) {
	return func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		editCostMoreAnchor(t, service, artifactID)
		if _, err := service.store.Pool.Exec(context.Background(), `
			update artifact_versions set markdown = replace(markdown, 'Alpha paragraph', 'Alpha paragraph\')
			where artifact_id = $1 and number = 1
		`, artifactID); err != nil {
			t.Fatalf("store version 1 in another spelling: %v", err)
		}
	}
}

func editCostMoreAnchor(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	mark := MarkSpec{Kind: MarkComment, ID: "22222222-2222-4222-8222-222222222222", By: editCostBrowser}
	if _, err := joinedMarkQuote(service, artifactID, mark, "holds the words", nil); err != nil {
		t.Fatalf("anchor a comment on %s: %v", artifactID, err)
	}
}

func editCostMoreRespelledByThisRenderer(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editCostMoreAnchor(t, service, artifactID)
	number := latestVersionNumber(t, service, artifactID)
	stored := versionMarkdown(t, service.store, artifactID, number)
	respelled := strings.Replace(stored, "rewrites.", `rewrites\.`, 1)
	if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != stored || respelled == stored {
		t.Fatalf("the respelled version %d %q renders %q (%v), want another spelling of %q", number, respelled, again, err, stored)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions
		set markdown = $3, renderer_version = $4,
			doc_update_version = (select coalesce(max(version), 0) from doc_updates where artifact_id = $1)
		where artifact_id = $1 and number = $2
	`, artifactID, number, respelled, pmdoc.RendererVersion); err != nil {
		t.Fatalf("store version %d in another spelling of this renderer's, at the document's head: %v", number, err)
	}
}

func stampVersionRenderer(t *testing.T, service *Service, artifactID string, number, renderer int) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2
	`, artifactID, number, renderer); err != nil {
		t.Fatalf("stamp version %d with renderer version %d: %v", number, renderer, err)
	}
}

func editCostBrowserWrite(service *Service, artifactID, prefix string, change func(*crdt.Transaction, *crdt.YXmlText)) error {
	write := func(txn *crdt.Transaction) error {
		text := openingTextInTransaction(txn, prefix)
		if text == nil {
			return fmt.Errorf("no paragraph of the document opens with %q", prefix)
		}
		change(txn, text)
		return nil
	}
	return joinedWrite(service, func(ctx context.Context) error {
		switch apply := any(service.applyLive).(type) {
		case func(context.Context, string, model.Actor, func(*crdt.Transaction, pmdoc.ValidDocument) error) error:
			return apply(ctx, artifactID, editCostBrowser, func(txn *crdt.Transaction, _ pmdoc.ValidDocument) error {
				return write(txn)
			})
		case func(context.Context, string, model.Actor, func(*crdt.Doc, pmdoc.ValidDocument, func(func(*crdt.Transaction))) error) error:
			return apply(ctx, artifactID, editCostBrowser, func(_ *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
				var err error
				transact(func(txn *crdt.Transaction) { err = write(txn) })
				return err
			})
		default:
			return fmt.Errorf("applyLive is a %T, which editCostBrowserWrite does not know", apply)
		}
	})
}

func openingTextInTransaction(txn *crdt.Transaction, prefix string) *crdt.YXmlText {
	for _, child := range txn.GetXmlFragment(fragmentName).Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok || element.NodeName != "paragraph" {
			continue
		}
		children := element.Children()
		if len(children) == 0 {
			continue
		}
		if text, ok := children[0].(*crdt.YXmlText); ok && strings.HasPrefix(pmdoc.TextInTransaction(text), prefix) {
			return text
		}
	}
	return nil
}

func readPointLoadRoom(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident once it was loaded")
	}
	return room
}

func readPointRoomState(t *testing.T, service *Service, artifactID string) []byte {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so it holds no read point")
	}
	return crdt.EncodeStateAsUpdateV1(room, nil)
}

func readPointStoredState(t *testing.T, service *Service, artifactID string) []byte {
	t.Helper()
	loaded, err := service.persistence.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	return loaded.Update
}

func readPointReplayDocument(t *testing.T, state []byte, updates [][]byte) *crdt.Doc {
	t.Helper()
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, state, nil); err != nil {
		t.Fatalf("replay the read point's state: %v", err)
	}
	for index, update := range updates {
		if err := crdt.ApplyUpdateV1(replay, update, nil); err != nil {
			t.Fatalf("replay the write's update %d: %v", index, err)
		}
	}
	return replay
}

func readPointReplayOf(t *testing.T, state []byte, updates [][]byte) *pmdoc.Node {
	t.Helper()
	tree, err := treeOf(readPointReplayDocument(t, state, updates))
	if err != nil {
		t.Fatalf("read the replayed document: %v", err)
	}
	return tree
}

func readPointWriteUpdates(t *testing.T, ctx context.Context, artifactID string) [][]byte {
	t.Helper()
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document")
	}
	updates := make([][]byte, 0, len(write.updates))
	for _, update := range write.updates {
		updates = append(updates, append([]byte(nil), update...))
	}
	return updates
}

func readPointTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	if service.srv.GetDoc(artifactID) != nil {
		return liveTree(t, service, artifactID)
	}
	return persistedProofTree(t, service.store, artifactID)
}

func readPointTextOf(node *pmdoc.Node) string {
	var text strings.Builder
	var visit func(*pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		if node.Type == "text" {
			text.WriteString(node.Text)
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(node)
	return text.String()
}
