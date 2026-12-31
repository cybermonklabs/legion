//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// agentEditRow is a document that a page can leave, one agent edit of it, and what the edit answers.
// want is the text the edit leaves; a row without one gives it by replacing the edited words in the
// document's own text. cause is why the edit renders the document whole, and check is why it reads the
// stored text back whole; each is empty where the edit does not. The file names nothing that only a
// tree with the counts of an edit's work has, so its test also runs on a tree without them.
type agentEditRow struct {
	name    string
	blocks  []*pmdoc.Node
	craft   func(doc *crdt.Doc)
	ops     []model.EditOp
	want    string
	refused string
	cause   string
	check   string
}

const (
	editedParagraph    = "Alpha paragraph holds the words the edit rewrites."
	untouchedParagraph = "Bravo paragraph stands untouched beside it."
	targetBlock        = "target-block"
)

func editAlpha() []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
}

func inline(children ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: children}
}

func words(text string, marks ...pmdoc.Mark) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: text, Marks: marks}
}

func rawHTML(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

func frontMatter(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "frontmatter", Children: []*pmdoc.Node{words(text)}}
}

func codeBlock(language, text string) *pmdoc.Node {
	block := &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some(language)}}}
	if text != "" {
		block.Children = []*pmdoc.Node{words(text)}
	}
	return block
}

func linkTitled(title string) *pmdoc.Node {
	return inline(words("the link", pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{
		Href: pmdoc.Some("https://example.com"), Title: pmdoc.Some(title),
	}}}))
}

func blocksOfMarkdown(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree.Children
}

// staleSpread spreads the second item of a tight list, which the list's text cannot say.
func staleSpread(list *pmdoc.Node) *pmdoc.Node {
	attrs := list.Children[1].Attrs.Core.(pmdoc.ListItemAttrs)
	attrs.Spread = pmdoc.Some(true)
	list.Children[1].Attrs.Core = attrs
	return list
}

func midLine(child *pmdoc.Node) *pmdoc.Node {
	return inline(words("Opening "), child, words(" paragraph."))
}

func identified(id string, block *pmdoc.Node) *pmdoc.Node {
	block.Attrs.BlockID = pmdoc.Some(id)
	return block
}

// foldedDefinitions writes two spellings of one footnote label, which the parser reads as one.
func foldedDefinitions(labels ...string) *pmdoc.Node {
	quote := &pmdoc.Node{Type: "blockquote"}
	for _, label := range labels {
		quote.Children = append(quote.Children, inline(words("[^"), words(label, pmdoc.Mark{Type: "inlineCode"}), words("]: a note")))
	}
	return quote
}

func firstTextOf(doc *crdt.Doc, block int) *crdt.YXmlText {
	return doc.GetXmlFragment(fragmentName).Children()[block].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

// strikeAgain leaves the first text of block with its strike mark twice, as two pages that struck it
// at once do.
func strikeAgain(block int) func(*crdt.Doc) {
	return func(doc *crdt.Doc) {
		text := firstTextOf(doc, block)
		run := text.ToDelta()[0]
		again := crdt.Attributes{}
		for name, value := range run.Attributes {
			again[name+"--AAAAAAAA"] = value
		}
		doc.Transact(func(txn *crdt.Transaction) { text.Format(txn, 0, len(run.Insert.(string)), again) })
	}
}

func embed(value any) func(*crdt.Doc) {
	return func(doc *crdt.Doc) {
		text := firstTextOf(doc, 0)
		doc.Transact(func(txn *crdt.Transaction) { text.InsertEmbed(txn, 0, value, nil) })
	}
}

func agentEditRows(t *testing.T) []agentEditRow {
	t.Helper()
	struck := pmdoc.Mark{Type: "strike_through"}
	alpha := func() *pmdoc.Node { return inline(words(editedParagraph)) }
	bravo := func() *pmdoc.Node { return inline(words(untouchedParagraph)) }
	opening := func(text string) *pmdoc.Node { return inline(words(text)) }
	code := func(text string) *pmdoc.Node { return words(text, pmdoc.Mark{Type: "inlineCode"}) }
	heading := []model.EditOp{{Op: "replace", Find: untouchedParagraph, With: "# Bravo stands as a heading"}}
	deleteTarget := []model.EditOp{{Op: "delete", Block: targetBlock}}

	var rows []agentEditRow
	beside := func(name, cause string, blocks ...*pmdoc.Node) {
		row := agentEditRow{name: name, blocks: append(blocks, alpha(), bravo()), ops: editAlpha(), cause: cause}
		if cause == "verbatim text" || cause == "a rule first or becoming first" {
			row.check = "unmeasured blocks"
		}
		rows = append(rows, row)
	}

	for _, block := range []struct {
		name   string
		blocks []*pmdoc.Node
	}{
		{"front matter first with no closing fence", []*pmdoc.Node{frontMatter("---\ntitle: a spec"), {Type: "hr"}}},
		{"front matter first with no opener", []*pmdoc.Node{frontMatter("- one")}},
		{"front matter first with text after its closing fence", []*pmdoc.Node{frontMatter("---\ntitle: a spec\n---\ntrailing text")}},
		{"front matter later", []*pmdoc.Node{opening("Opening paragraph."), frontMatter("---\n~~~\n---")}},
		{"a code language that starts with a fence character its fence takes in", []*pmdoc.Node{codeBlock("~`", "code")}},
		{"inline HTML that opens a fence", []*pmdoc.Node{midLine(rawHTML("~~~"))}},
		{"inline HTML that opens a comment it does not close", []*pmdoc.Node{midLine(rawHTML("<!--"))}},
		{"inline HTML that holds a blank line", []*pmdoc.Node{midLine(rawHTML("<span\n\ntitle>"))}},
		{"one complete tag alone", []*pmdoc.Node{opening("Opening paragraph."), inline(rawHTML("<span>"))}},
		{"a code span with a line break before a fence opener", []*pmdoc.Node{inline(code("a\n~~~\nb"))}},
		{"a code span with a line break before a list marker", []*pmdoc.Node{midLine(code("a\n- one"))}},
	} {
		beside(block.name, "verbatim text", block.blocks...)
	}
	for _, start := range []string{"<pre>", "<script>", "<style>", "<textarea>", "<!--", "<?php", "<!DOCTYPE html", "<![CDATA[x"} {
		beside("an HTML block start "+start, "verbatim text", inline(rawHTML(start), words(" opening paragraph.")))
	}
	for _, block := range []struct {
		name  string
		block *pmdoc.Node
	}{
		{"an open tag", midLine(rawHTML("<span>"))},
		{"a close tag", midLine(rawHTML("</span>"))},
		{"a self-closing tag", midLine(rawHTML("<br/>"))},
		{"a closed comment", midLine(rawHTML("<!-- c -->"))},
		{"each tag and a closed comment mixed with text", inline(
			words("Before "), rawHTML("<span>"), words(" one "), rawHTML("</span>"), words(" two "), rawHTML("<br/>"),
			words(" three "), rawHTML("<!-- c -->"), words(" after."),
		)},
		{"a block-level tag that opens a line after a hard break", inline(
			words("Before"), &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}},
			rawHTML("<div>"), words(" after."),
		)},
		{"a code span across lines", midLine(code("a\nb"))},
		{"a link title with a line break", linkTitled("a\nb")},
		{"a link title with a line break before a fence opener", linkTitled("a\n~~~\nb")},
		{"a link title that starts with a fence character", linkTitled("~note")},
		{"an image title that starts with a fence character", midLine(&pmdoc.Node{Type: "image", Attrs: pmdoc.Attrs{Core: pmdoc.ImageAttrs{
			Src: pmdoc.Some("https://example.com/i.png"), Alt: pmdoc.Some("alt"), Title: pmdoc.Some("~note"),
		}}})},
		{"a code language that starts with a tilde", codeBlock("~x", "code")},
		{"a code language whose later line is fenced", codeBlock("`\n~~~", "code")},
		{"a code language whose line break stands before a fence of each kind", codeBlock("a\n```\n~~~", "code")},
		{"a blank empty code block", codeBlock("", "")},
		{"an empty paragraph between two others", inline()},
	} {
		beside("reads back: "+block.name, "", opening("Opening paragraph."), block.block)
	}
	beside("reads back: front matter first that closes its fences", "", frontMatter("---\ntitle: a spec\n---"))
	beside("a rule first", "a rule first or becoming first", &pmdoc.Node{Type: "hr"})
	beside("two spellings of one footnote label", "", foldedDefinitions("&sect;", "&\u017fect;"))
	beside("the same labels in the other order", "", foldedDefinitions("&\u017fect;", "&sect;"))
	beside("a table that spends the whole span budget", "", spannedTable(801, 125))
	beside("a table past the span budget", "table spans past their budget", spannedTable(801, 126))
	beside("a block the parser refuses", "verbatim text", inline(rawHTML("<div>"), words("x"), rawHTML("</div>"), words(" bar")))
	labelled := append([]*pmdoc.Node{alpha(), bravo()}, identified(targetBlock, blocksOfMarkdown(t, "[^note]: The note.\n")[0]))
	return append(rows,
		agentEditRow{
			name: "one block", blocks: []*pmdoc.Node{alpha()}, ops: editAlpha(), cause: "fewer than two blocks",
		},
		agentEditRow{
			name: "a rule becomes first", blocks: []*pmdoc.Node{alpha(), bravo()},
			ops:  []model.EditOp{{Op: "insert", Before: editedParagraph, Markdown: "---"}},
			want: "---\n\n" + editedParagraph + "\n\n" + untouchedParagraph + "\n", cause: "a rule first or becoming first", check: "unmeasured blocks",
		},
		agentEditRow{
			name: "a footnote label comes", blocks: append(blocksOfMarkdown(t, "Alpha holds the words the edit rewrites.\n\n[^note]: The note.\n"), bravo()),
			ops:   []model.EditOp{{Op: "insert", After: "end", Markdown: "A second note is called [^second].\n\n[^second]: The second note."}},
			want:  "Alpha holds the words the edit rewrites.\n\n[^note]: The note.\n\n" + untouchedParagraph + "\n\nA second note is called [^second].\n\n[^second]: The second note.\n",
			cause: "a footnote label added or removed",
		},
		agentEditRow{
			name: "a footnote label goes", blocks: labelled, ops: []model.EditOp{{Op: "delete", Block: targetBlock}},
			want: editedParagraph + "\n\n" + untouchedParagraph + "\n", cause: "a footnote label added or removed",
		},
		agentEditRow{
			name:   "an empty paragraph and a line break alone, and a paragraph comes",
			blocks: []*pmdoc.Node{inline(), inline(&pmdoc.Node{Type: "hardbreak"})},
			ops:    []model.EditOp{{Op: "insert", After: "end", Markdown: "A paragraph comes."}},
			want:   "\n\n\n\nA paragraph comes.\n", check: "nothing but empty paragraphs",
		},
		agentEditRow{
			name: "a heading after a text struck once", blocks: []*pmdoc.Node{alpha(), inline(words("Struck text.", struck)), bravo()}, ops: heading,
			want: editedParagraph + "\n\n~~Struck text.~~\n\n# Bravo stands as a heading\n",
		},
		agentEditRow{
			name: "a heading after a text struck twice", blocks: []*pmdoc.Node{alpha(), inline(words("Struck text.", struck)), bravo()}, craft: strikeAgain(1), ops: heading,
			refused: "a heading reads back as a code block",
		},
		agentEditRow{
			name: "an edit apart from a text struck twice", blocks: []*pmdoc.Node{inline(words("Struck text.", struck)), bravo(), alpha()}, craft: strikeAgain(0), ops: editAlpha(),
			cause: "a mark type carried twice", check: "unmeasured blocks",
		},
		agentEditRow{
			name: "a touched list with a misread it already had", blocks: []*pmdoc.Node{alpha(), staleSpread(blocksOfMarkdown(t, "- Body.\n- two\n")[0])},
			ops: []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}},
		},
		agentEditRow{
			name:   "a touched list with a misread it already had, beside an open comment",
			blocks: []*pmdoc.Node{alpha(), staleSpread(blocksOfMarkdown(t, "- Body.\n- two\n")[0]), midLine(rawHTML("<!--"))},
			ops:    []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, cause: "verbatim text", check: "unmeasured blocks",
		},
		agentEditRow{
			name: "a touched list with a misread the edit makes", blocks: append([]*pmdoc.Node{alpha()}, blocksOfMarkdown(t, "- [ ] Done\n")...),
			ops: []model.EditOp{{Op: "replace", Find: "Done", With: ""}}, refused: "a task item reads back as a plain list item", check: "refusal candidate",
		},
		agentEditRow{
			name: "a block made one the parser refuses", blocks: []*pmdoc.Node{alpha(), inline(words("foo "), rawHTML("<div>"), words("x"), rawHTML("</div>"), words(" bar"))},
			ops: []model.EditOp{{Op: "delete", Find: "foo "}}, refused: "cannot be read back", cause: "verbatim text", check: "unmeasured blocks",
		},
		agentEditRow{
			name: "a string embed beside", blocks: []*pmdoc.Node{identified(targetBlock, alpha()), bravo()}, craft: embed("an embedded string"),
			ops: []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}, refused: "unsupported Yjs text embed string", cause: "content the transaction reader refuses",
		},
		agentEditRow{
			name: "a string embed deleted", blocks: []*pmdoc.Node{identified(targetBlock, alpha()), bravo()}, craft: embed("an embedded string"),
			ops: deleteTarget, want: untouchedParagraph + "\n", cause: "content the transaction reader refuses",
		},
		agentEditRow{
			name: "binary content beside", blocks: []*pmdoc.Node{identified(targetBlock, alpha()), bravo()}, craft: embed([]byte{1, 2, 3}),
			ops: []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}, refused: "unsupported Yjs text embed string", cause: "content the transaction reader refuses",
		},
		agentEditRow{
			name: "binary content deleted", blocks: []*pmdoc.Node{identified(targetBlock, alpha()), bravo()}, craft: embed([]byte{1, 2, 3}),
			ops: deleteTarget, want: untouchedParagraph + "\n", cause: "content the transaction reader refuses",
		},
	)
}

type agentEditAnswer struct {
	err     error
	changed bool
	wrote   bool
}

// seed stores the row's document as a page leaves it, opens its room and settles it.
func (row agentEditRow) seed(t *testing.T, service *Service, number int) string {
	t.Helper()
	tree := &pmdoc.Node{Type: "doc", Children: row.blocks}
	pmdoc.EnsureBlockIDs(tree)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("%s: encode the document: %v", row.name, err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("%s: decode the document: %v", row.name, err)
	}
	if row.craft != nil {
		row.craft(doc)
	}
	ctx := context.Background()
	artifactID := createIssueDocument(t, service.store, number, "# First")
	if _, err := NewPgVersioned(service.store).AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("%s: store the document: %v", row.name, err)
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("%s: open the document's room: %v", row.name, err)
	}
	settleNow(service, artifactID)
	return artifactID
}

func (row agentEditRow) edit(service *Service, artifactID string) agentEditAnswer {
	var answer agentEditAnswer
	answer.err = joinedWrite(service, func(ctx context.Context) error {
		agent := model.Actor{Kind: "session", ID: "agent"}
		outcome, err := service.ApplyOps(ctx, artifactID, row.ops, agent, nil)
		if answer.changed = err == nil && outcome.Changed; !answer.changed {
			return err
		}
		version, err := service.SnapshotVersion(ctx, artifactID, agent)
		answer.wrote = version.Wrote
		return err
	})
	return answer
}

func (row agentEditRow) textAfter(before string) string {
	if row.refused != "" {
		return before
	}
	if row.want != "" {
		return row.want
	}
	return strings.Replace(before, row.ops[0].Find, row.ops[0].With, 1)
}

func TestEachAgentEditStoresTheTextOfAWholeRender(t *testing.T) {
	t.Parallel()
	service := newTestServiceOnTo(t, storetest.Open(t), nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	number := 0
	for _, room := range []string{"warm", "cold"} {
		for _, row := range agentEditRows(t) {
			number++
			artifactID := row.seed(t, service, number)
			before := documentText(t, service, artifactID)
			if room == "cold" {
				closeDocumentRoom(t, service, artifactID)
			}
			answer := row.edit(service, artifactID)
			want := row.textAfter(before)
			if want == before != (row.refused != "") {
				t.Errorf("%s room, %s: the row's edit names no change of the text %q", room, row.name, before)
				continue
			}
			if got := documentText(t, service, artifactID); got != want {
				t.Errorf("%s room, %s: the edit leaves %q, want %q (%v)", room, row.name, got, want, answer.err)
			}
			if got := latestVersionMarkdown(t, service, artifactID); got != want {
				t.Errorf("%s room, %s: the latest version holds %q, want %q", room, row.name, got, want)
			}
			if row.refused == "" && (answer.err != nil || !answer.wrote) {
				t.Errorf("%s room, %s: the edit answered %v and wrote a version: %t, want a new version", room, row.name, answer.err, answer.wrote)
			}
			if row.refused != "" && (answer.err == nil || !strings.Contains(answer.err.Error(), row.refused)) {
				t.Errorf("%s room, %s: the edit answered %v, want a refusal that says %q", room, row.name, answer.err, row.refused)
			}
		}
	}
}
