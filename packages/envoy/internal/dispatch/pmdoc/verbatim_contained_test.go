package pmdoc

// The narrowed reading of R1's seventh case (verbatim_contained.go, the plan's section 19). The
// writer rule of P7 marks every block holding text the renderer writes as it stands; the
// narrowing asks one thing more of such a block before the layout flags it, which an agent edit's
// splice declines: whether the block's own rendering, read at its place in the document with the
// labels the blocks' parses define and together with the block that follows it, is refused, does
// not read back as the block as written, or changes how the following block reads. The
// document's last block has no follower and is read by itself.
//
// These are head-only tests: the narrowed rule is a function only the head has, so the file
// compiles at the base and each test fails there naming the probe method it cannot find (section
// 3's rule). They reach the rule through the edit-cost probe, found by reflection
// (editCostProbe, headPrimitive, edit_cost_probe_test.go), and name no head-only symbol.
//
// The contract these tests hold the head to, beside the ones edit_cost_probe_test.go lists:
//
//   - NarrowedVerbatimBlocks(tree *Node) ([]int, bool, error): the top-level blocks of tree the
//     narrowed flag marks, ascending, which are the blocks its layout flags; whether the labels
//     the blocks' parses define hold two spellings the parser reads as one, which is R1's first
//     case and marks no block; and the refusal of the render that reads them, which leaves a
//     state of the measurement uncertain.
//
// Every probe value of the plan's section 19 has a row: each that reads back at its place is
// marked by the writer rule and by no narrowed flag, and each that does not is marked. Each
// start of a block of HTML that outlives a blank line has a row of its own
// (narrowedHTMLBlockStartRows), the rows of two labels that fold to one key answer folded, in
// both orders of the fixture, and the corpus answers no marked block wherever no block of it
// holds a writer at all. TestTheNarrowedVerbatimRuleIsSound holds the rule to the whole parse and
// the whole render, over the corpus and a generated matrix of writers, places and next blocks.

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// narrowedRow is one document the narrowed flag reads: the blocks it must mark, ascending, and
// whether the blocks' parses define two labels the parser reads as one. writers names the blocks
// the writer rule marks, which the row asserts first: a row of a probe that reads back says
// nothing unless the writer rule marks its block, since then the narrowing is what cleared it.
type narrowedRow struct {
	what    string
	tree    *Node
	marked  []int
	folded  bool
	writers []int
}

func TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	narrowed := headPrimitive[func(tree *Node) ([]int, bool, error)](t, probe, "NarrowedVerbatimBlocks")
	cause := headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause")

	for _, row := range narrowedRows() {
		// The premise: the writer rule marks the blocks the row names and no others, so a row
		// whose narrowed answer is empty is one the narrowing cleared.
		var flagged []int
		for index, block := range asWritten(row.tree).Children {
			if cause(block, index == 0) != "" {
				flagged = append(flagged, index)
			}
		}
		if !slices.Equal(flagged, row.writers) {
			t.Errorf("%s: the writer rule marks the blocks %v, want %v", row.what, flagged, row.writers)
			continue
		}
		blocks, folded, err := narrowed(row.tree)
		if err != nil {
			t.Errorf("%s: the narrowed flag answered the refusal %v, want the blocks %v", row.what, err, row.marked)
			continue
		}
		if !slices.Equal(blocks, row.marked) {
			t.Errorf("%s: the narrowed flag marks the blocks %v, want %v, of the rendering\n%s",
				row.what, blocks, row.marked, narrowedRendering(row.tree))
		}
		if folded != row.folded {
			t.Errorf("%s: the narrowed flag answers folded %t, want %t, of the rendering\n%s",
				row.what, folded, row.folded, narrowedRendering(row.tree))
		}
	}

	// Every corpus document whose blocks hold no text the renderer writes as it stands: the
	// narrowed flag marks none of them, and the render reads them all.
	for _, named := range corpusTrees(t) {
		written := asWritten(named.tree)
		holds := false
		for index, block := range written.Children {
			holds = holds || cause(block, index == 0) != ""
		}
		if holds {
			continue
		}
		blocks, _, err := narrowed(named.tree)
		if err != nil {
			t.Errorf("%s: the narrowed flag answered the refusal %v, want no marked block", named.name, err)
			continue
		}
		if len(blocks) > 0 {
			t.Errorf("%s: the narrowed flag marks the blocks %v of a document holding no writer, want none", named.name, blocks)
		}
	}
}

// narrowedRows are the probe values of the plan's section 19, each in the place its row names,
// and the rows of two labels the parser reads as one.
func narrowedRows() []narrowedRow {
	var rows []narrowedRow
	// The probe values that read back, each in a middle block, which the narrowing clears.
	for _, probe := range narrowedReadBackProbes() {
		rows = append(rows, narrowedRow{what: probe.what, tree: narrowedMiddle(probe.block), writers: []int{1}})
	}
	// The probe values that do not read back, each marked where it stands.
	for _, probe := range narrowedLeakingProbes() {
		rows = append(rows, narrowedRow{what: probe.what, tree: narrowedMiddle(probe.block), marked: []int{1}, writers: []int{1}})
	}
	rows = append(rows, narrowedHTMLBlockStartRows()...)
	return append(rows, narrowedFrontMatterRows()...)
}

// narrowedProbe is one probe value of the plan's section 19 in the block that holds it, which a
// middle block, or any other place the schema admits, stands it in.
type narrowedProbe struct {
	what  string
	block *Node
}

// narrowedReadBackProbes is the probe values that read back at their place, each in a block of
// its own, built anew on each call: the narrowing clears each, and an edit beside it splices.
func narrowedReadBackProbes() []narrowedProbe {
	return []narrowedProbe{
		{"an open tag alone in the middle of a line of text", narrowedParagraph(narrowedHTML("<span>"))},
		{"a close tag alone in the middle of a line of text", narrowedParagraph(narrowedHTML("</span>"))},
		{"a self-closing tag alone in the middle of a line of text", narrowedParagraph(narrowedHTML("<br/>"))},
		{"a closed comment alone in the middle of a line of text", narrowedParagraph(narrowedHTML("<!-- c -->"))},
		{"every tag and the closed comment mixed with text in one paragraph", paragraphOf(
			textOf("Before "), narrowedHTML("<span>"), textOf(" one "), narrowedHTML("</span>"),
			textOf(" two "), narrowedHTML("<br/>"), textOf(" three "), narrowedHTML("<!-- c -->"), textOf(" after."))},
		{"a complete tag pair at the start of a line that text follows", paragraphOf(
			narrowedHTML("<span>"), textOf("x"), narrowedHTML("</span>"), textOf(" after."))},
		{"an open tag opening a line after a hard break", paragraphOf(
			textOf("Before"), narrowedBreak(), narrowedHTML("<span>"), textOf(" after."))},
		// The renderer writes an inline html value on the line a hard break opens four columns
		// in (render_html_line.go, writeInlineHTML and indentHTMLLine), where no block of HTML
		// opens and the line continues the paragraph, so even a block-level tag there reads back.
		{"a block-level tag opening a line after a hard break, which the renderer indents", paragraphOf(
			textOf("Before"), narrowedBreak(), narrowedHTML("<div>"), textOf(" after."))},
		{"an open tag whose attribute value holds a line break", narrowedParagraph(narrowedHTML("<span title=\"a\nb\">"))},
		{"a code span holding a line break", narrowedParagraph(textOf("a\nb", Mark{Type: "inlineCode"}))},
		{"a link title holding a line break", narrowedParagraph(narrowedLink("a\nb"))},
		{"a one-line link title starting with a fence character", narrowedParagraph(narrowedLink("~note"))},
		{"a code block language starting with a tilde", codeBlockOf("~x", "x := 1")},
	}
}

// narrowedLeakingProbes is the probe values that do not read back at their place, each in a block
// of its own, built anew on each call: the narrowing marks each, and an edit beside it declines.
func narrowedLeakingProbes() []narrowedProbe {
	return []narrowedProbe{
		{"an inline html value opening a fence", narrowedParagraph(narrowedHTML("~~~"))},
		{"an inline html value opening a comment it does not close", narrowedParagraph(narrowedHTML("<!--"))},
		{"an inline html value holding a blank line", narrowedParagraph(narrowedHTML("<span\n\ntitle>"))},
		{"a block-level tag as the first inline of a paragraph", paragraphOf(narrowedHTML("<pre>"), textOf(" after."))},
		// No hard break stands before it, so nothing indents its line: a tag of a block-level
		// name opening the paragraph's first line opens a block of HTML (kind 6), which the reader
		// refuses.
		{"a block-level div tag opening a paragraph's first line", paragraphOf(narrowedHTML("<div>"), textOf(" after."))},
		{"a paragraph whose only content is one complete tag", paragraphOf(narrowedHTML("<span>"))},
		{"a code block language holding a line break that leaves its fence open", codeBlockOf("`\n~~~", "x := 1")},
		{"a code block language its own fence takes in", codeBlockOf("~`", "x := 1")},
		{"a link title holding a line break before a fence opener", narrowedParagraph(narrowedLink("a\n~~~\nb"))},
		{"a code span holding a line break before a fence opener", narrowedParagraph(textOf("a\n~~~\nb", Mark{Type: "inlineCode"}))},
		{"a code span whose second line is a bullet", narrowedParagraph(textOf("a\n- one", Mark{Type: "inlineCode"}))},
		{"a code span holding a blank line", narrowedParagraph(textOf("a\n\nb", Mark{Type: "inlineCode"}))},
		{"a later front-matter node opening a fence", frontmatterOf("---\n~~~\n---")},
		{"a later front-matter node opening a comment it does not close", frontmatterOf("---\n<!--\n---")},
		// An html value that is a plain word parses as the paragraph's text, which reads back as a
		// text node where the block holds an html node: the compare reads text, so it declines.
		{"an inline html value that is a plain word", narrowedParagraph(narrowedHTML("word"))},
	}
}

// narrowedHTMLBlockStartRows are the rows of a start of a block of HTML that outlives a blank
// line - kinds 1, 2, 3, 4 and 5, which HTMLBlockStartOutlivingABlankLine names - each start a row
// of its own. Such a block runs to an end marker of its own and takes every line up to it, blank
// lines among them, so a block holding one at the start of a line swallows the block after it,
// which is why a marked block is read together with its follower.
//
// Each start is read three ways: at the start of a paragraph before another block, at the start
// of a paragraph inside a list item before another block, where the pair declines, and closed in
// its own block in the middle of a line of text, where no line of the block opens a block of HTML
// at all and the block splices. The reader refuses every block of HTML goldmark opens
// (ErrBlockHTML, refusals.go), so a start at the start of a line declines for the refusal of its
// own bytes, whether or not the block's own end marker closes it.
func narrowedHTMLBlockStartRows() []narrowedRow {
	var rows []narrowedRow
	for _, start := range []struct {
		what string
		open string
		// closed is the inlines that write the start with its own end marker: a raw text tag and
		// the tag that closes it, and one value for the starts a single value closes.
		closed []*Node
	}{
		{"an open pre tag", "<pre>", []*Node{narrowedHTML("<pre>"), textOf("x"), narrowedHTML("</pre>")}},
		{"an open script tag", "<script>", []*Node{narrowedHTML("<script>"), textOf("x"), narrowedHTML("</script>")}},
		{"an open style tag", "<style>", []*Node{narrowedHTML("<style>"), textOf("x"), narrowedHTML("</style>")}},
		{"an open textarea tag", "<textarea>", []*Node{narrowedHTML("<textarea>"), textOf("x"), narrowedHTML("</textarea>")}},
		{"an unclosed comment opener", "<!--", []*Node{narrowedHTML("<!-- c -->")}},
		{"an unclosed processing-instruction opener", "<?php", []*Node{narrowedHTML("<?php ?>")}},
		{"an unclosed declaration opener", "<!DOCTYPE html", []*Node{narrowedHTML("<!DOCTYPE html>")}},
		{"an unclosed CDATA opener", "<![CDATA[x", []*Node{narrowedHTML("<![CDATA[x]]>")}},
	} {
		opener := func() *Node { return paragraphOf(narrowedHTML(start.open), textOf(" after.")) }
		closed := append(append([]*Node{textOf("Before ")}, start.closed...), textOf(" after."))
		rows = append(rows, narrowedRow{
			what:   start.what + " at the start of a paragraph before another block",
			tree:   narrowedMiddle(opener()),
			marked: []int{1}, writers: []int{1},
		}, narrowedRow{
			what: start.what + " at the start of a paragraph inside a list item before another block",
			tree: narrowedMiddle(&Node{Type: "bullet_list", Children: []*Node{
				{Type: "list_item", Children: []*Node{opener()}},
			}}),
			marked: []int{1}, writers: []int{1},
		}, narrowedRow{
			what:    start.what + " closed in its own block in the middle of a line of text",
			tree:    narrowedMiddle(paragraphOf(closed...)),
			writers: []int{1},
		})
	}
	return append(rows, narrowedRow{
		what:   "an open pre tag at the start of the document's last block, which is read by itself",
		tree:   document(paragraphOf(textOf("An intro paragraph.")), paragraphOf(narrowedHTML("<pre>"), textOf(" after."))),
		marked: []int{1}, writers: []int{1},
	}, narrowedRow{
		// The pair is what marks the caller: its own bytes by themselves leave `[x]` the text it
		// is, and the block after it writes the definition the whole document's parse resolves
		// the call by, so the caller does not read back as the text it was written as.
		what: "a marked paragraph whose call the block after it defines",
		tree: document(paragraphOf(textOf("An intro paragraph.")),
			paragraphOf(textOf("A call of [x] here beside "), narrowedHTML("<span>"), textOf(" after.")),
			frontmatterOf("---\n[x]: https://example.com\n---")),
		marked: []int{1, 2}, writers: []int{1, 2},
	})
}

// narrowedFrontMatterRows are the rows a middle block cannot hold: the first front-matter node,
// whose three shapes the parser does not read whole; the later front-matter nodes whose text
// reaches the block after them; the leading rule, under which the whole parse defines no label;
// and the rows of two labels the parser reads as one.
func narrowedFrontMatterRows() []narrowedRow {
	intro := paragraphOf(textOf("An intro paragraph."))
	last := paragraphOf(textOf("A last paragraph."))
	span := func(text string) *Node {
		return paragraphOf(textOf(text), narrowedHTML("<span>"), textOf(" after."))
	}
	return []narrowedRow{
		{
			what:   "a first front-matter node with no closing fence and a later rule",
			tree:   document(frontmatterOf("---\nx"), intro, &Node{Type: "hr"}, last),
			marked: []int{0}, writers: []int{0},
		}, {
			what:   "a first front-matter node with no opener",
			tree:   document(frontmatterOf("- one"), last),
			marked: []int{0}, writers: []int{0},
		}, {
			what:   "a first front-matter node with text after its closing fence",
			tree:   document(frontmatterOf("---\nkey: value\n---\nmore"), last),
			marked: []int{0}, writers: []int{0},
		}, {
			what: "a later front-matter node holding a bullet before a bullet list",
			tree: document(intro, frontmatterOf("---\n- one\n---"), &Node{Type: "bullet_list", Children: []*Node{
				{Type: "list_item", Children: []*Node{paragraphOf(textOf("two"))}},
			}}),
			marked: []int{1}, writers: []int{1},
		}, {
			what: "a later front-matter node holding a link reference definition",
			tree: document(intro, frontmatterOf("---\n[x]: https://example.com\n---"),
				paragraphOf(textOf("A call of [x] here."))),
			marked: []int{1}, writers: []int{1},
		}, {
			what: "a later front-matter node holding a footnote definition",
			tree: document(intro, frontmatterOf("---\n[^n]: note\n---"),
				paragraphOf(textOf("A call of [^n] here."))),
			marked: []int{1}, writers: []int{1},
		}, {
			// The label pass reads every block, so the definition another block makes stands
			// in when the marked block is read at its place: its call resolves, as the whole
			// parse resolves it, and the block does not read back as the text it holds. The
			// definition is a reference node and the text after it, which the renderer writes
			// as `[^n]: note`, where it escapes a paragraph's own text that opens one.
			what: "a marked paragraph whose text another block's definition reads as a call",
			tree: document(
				&Node{Type: "blockquote", Children: []*Node{
					paragraphOf(narrowedReference("n"), textOf(": note")),
				}},
				span("See [^n] beside ")),
			marked: []int{1}, writers: []int{1},
		}, {
			// A leading rule the renderer writes `---` opens front matter the document never
			// closes, so the whole parse defines no label and the call reads as text.
			what: "a leading rule before a definition and the paragraph that calls it",
			tree: document(&Node{Type: "hr"},
				paragraphOf(narrowedReference("n"), textOf(": two words")),
				paragraphOf(textOf("See "), narrowedReference("n"), textOf(" beside "),
					narrowedHTML("<span>"), textOf(" after."))),
			marked: []int{2}, writers: []int{2},
		}, {
			what:   "two labels the parser reads as one, with no writer among them",
			tree:   document(narrowedFoldedDefinitions(false), paragraphOf(textOf("A plain paragraph."))),
			folded: true,
		}, {
			what:   "two labels the parser reads as one, the caller's resolution refused",
			tree:   document(narrowedFoldedDefinitions(false), narrowedFoldedCaller()),
			marked: []int{1}, folded: true, writers: []int{1},
		}, {
			what:    "two labels the parser reads as one, the caller's resolution kept",
			tree:    document(narrowedFoldedDefinitions(true), narrowedFoldedCaller()),
			folded:  true,
			writers: []int{1},
		}, {
			what:   "two labels the parser reads as one beside an inline html value opening a fence",
			tree:   document(narrowedFoldedDefinitions(true), narrowedParagraph(narrowedHTML("~~~"))),
			marked: []int{1}, folded: true, writers: []int{1},
		},
	}
}

// narrowedFoldedDefinitions is one block whose lines are two footnote definitions whose labels
// differ and have one key: a code span of &sect;, whose decoded label holds the section sign,
// and one of &ſect;, with a long s, which is no character reference and decodes to itself; the
// parser uppercases the long s to S, so the two keys are equal. Each line is a paragraph of a
// quote, whose text the renderer writes with its code span as it stands, so the rendering
// spells the labels as the source does and the tree holds no footnote definition node, which
// the renderer would write from the decoded label. firstKeyed puts the long s first, the
// spelling whose decoded label the call matches.
func narrowedFoldedDefinitions(firstKeyed bool) *Node {
	definition := func(label, note string) *Node {
		return paragraphOf(textOf("[^"), textOf(label, Mark{Type: "inlineCode"}), textOf("]: "+note))
	}
	lines := []*Node{definition("&sect;", "outside"), definition("&ſect;", "second")}
	if firstKeyed {
		lines = []*Node{definition("&ſect;", "second"), definition("&sect;", "outside")}
	}
	return &Node{Type: "blockquote", Children: lines}
}

// narrowedFoldedCaller is the paragraph that calls the folded label in the spelling of a code
// span of &ſECT;, beside a mid-line html tag pair, which the writer rule marks: the call
// matches no definition byte for byte, so the parse resolves it by the first definition with
// its key, whose decoded label is the call's only where the long s stands first; where it is
// not, the parse refuses the call, and the block does not read back at its place.
func narrowedFoldedCaller() *Node {
	return paragraphOf(textOf("See "), narrowedReference("`&ſECT;`"), textOf(" beside "),
		narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" here."))
}

// narrowedReference is a footnote reference of label, which the renderer writes `[^label]`.
func narrowedReference(label string) *Node {
	return &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
}

// narrowedBreak is a hard break, as every parse of one reads it.
func narrowedBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

// narrowedMiddle is a document of block between two plain paragraphs: the middle block, which
// every probe value stands in, is neither the document's first nor its last.
func narrowedMiddle(block *Node) *Node {
	return document(paragraphOf(textOf("An intro paragraph.")), block, paragraphOf(textOf("A last paragraph.")))
}

// narrowedParagraph is a paragraph holding inline in the middle of a line of text.
func narrowedParagraph(inline *Node) *Node {
	return paragraphOf(textOf("Before "), inline, textOf(" after."))
}

// narrowedHTML is an inline html node of value.
func narrowedHTML(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

// narrowedLink is linked text whose title is title.
func narrowedLink(title string) *Node {
	return textOf("the link", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com"), Title: Some(title)}}})
}

// narrowedRendering is what the rows render as, which a failure prints.
func narrowedRendering(tree *Node) string {
	markdown, err := Render(tree)
	if err != nil {
		return fmt.Sprintf("the render refused it: %v", err)
	}
	return markdown
}

// narrowedSoundness is the probe's primitives TestTheNarrowedVerbatimRuleIsSound holds to the
// whole parse and the whole render, and what it counted.
type narrowedSoundness struct {
	narrowed    func(tree *Node) ([]int, bool, error)
	cause       func(block *Node, first bool) string
	parseBlocks func(markdown string, layout *Layout, touched []int) ([]*Node, error)
	measure     func(markdown string, layout *Layout) (int, int, int, DocumentSize)
	agentSplice func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)
	// documents, marked and edits count the documents held, those the narrowed flag marks a
	// block of, and the edits of their blocks made; spliced and declined the agent edits of each
	// answer; detected the whole parses refused that ParseBlocks answered with their refusal.
	documents, marked, edits, spliced, declined, detected int
}

// sound holds the narrowed rule's answer for tree to the whole document's: where the flag marks
// no block, folds no label and the whole ParseRendering of the rendering succeeds, every block's
// parse at its place (ParseTouchedBlocks) is that whole parse, each block the writer rule marks
// reads back at its place as written, and the layout's measure is MeasureDocument's; where the
// whole parse refuses, ParseBlocks answers its refusal; and for an edit of each block, an agent
// edit's splice and the room's equal the whole render where they splice, and the agent's declines
// with the cause `verbatim text` where a block is marked, and with the cause of R1's first case
// where the labels fold. It answers the marked blocks, and false where tree does not render.
func (s *narrowedSoundness) sound(t *testing.T, name string, tree *Node) ([]int, bool) {
	t.Helper()
	r, err := renderingOfTree(tree)
	if err != nil {
		return nil, false
	}
	s.documents++
	marks, folded, err := s.narrowed(tree)
	if err != nil {
		t.Errorf("%s: the narrowed flag answered the refusal %v of a document that renders", name, err)
		return nil, false
	}
	if len(marks) > 0 {
		s.marked++
	}
	all := make([]int, len(r.layout.ends))
	for index := range all {
		all[index] = index
	}
	whole, wholeErr := ParseRendering(r.markdown)
	nodes, parseErr := s.parseBlocks(r.markdown, r.layout, all)
	switch {
	case wholeErr != nil:
		if !sameRefusal(parseErr, wholeErr) {
			t.Errorf("%s: the whole parse refuses with %v, and ParseBlocks answers %v", name, wholeErr, parseErr)
		}
		s.detected++
	case parseErr != nil:
		t.Errorf("%s: the whole parse reads the rendering, and ParseBlocks refuses it: %v", name, parseErr)
	case len(marks) == 0 && !folded:
		if difference := readDifference(whole, document(nodes...), skip{}); difference != "" {
			t.Errorf("%s: the blocks read at their places differ from the whole parse (%s) in\n%s", name, difference, r.markdown)
		}
		for index, block := range asWritten(tree).Children {
			if s.cause(block, index == 0) == "" {
				continue
			}
			read, err := s.parseBlocks(r.markdown, r.layout, []int{index})
			if err != nil {
				t.Errorf("%s: the marked block %d does not read at its place: %v", name, index, err)
			} else if difference := readDifference(document(block), document(read...), skip{}); difference != "" {
				t.Errorf("%s: the narrowed rule admits block %d, which does not read back at its place (%s) in\n%s", name, index, difference, r.markdown)
			}
		}
		if _, _, _, size := s.measure(r.markdown, r.layout); size != MeasureDocument(r.markdown) {
			t.Errorf("%s: the layout measures %+v; MeasureDocument %+v", name, size, MeasureDocument(r.markdown))
		}
	}
	writers := len(marks) > 0 || folded
	for index, block := range asWritten(tree).Children {
		writers = writers || s.cause(block, index == 0) != ""
	}
	if !writers {
		// A document holding no writer is the splice's own case, which TestSpliceEqualsTheWholeRender
		// holds edit by edit.
		return marks, true
	}
	for index, block := range tree.Children {
		changed := edited(block)
		if changed == nil {
			continue
		}
		change := newBlockChanger(tree, "changed", fmt.Sprintf("block %d edited", index)).keep(index).replace(changed).done()
		ok, why := s.splice(t, fmt.Sprintf("%s, block %d edited", name, index), r, change)
		switch {
		case len(marks) > 0 && (ok || why != wantVerbatimCause):
			t.Errorf("%s: block %d edited beside the marked blocks %v answered spliced %v (%q); want a decline with the cause %q", name, index, marks, ok, why, wantVerbatimCause)
		case len(marks) == 0 && folded && (ok || why != wantLabelCause):
			t.Errorf("%s: block %d edited where two labels fold to one key answered spliced %v (%q); want a decline with the cause %q", name, index, ok, why, wantLabelCause)
		}
	}
	return marks, true
}

// splice is the agent edit's splice of change to r and the room's, each held to the whole render
// of the new document where it splices, and the agent's answer.
func (s *narrowedSoundness) splice(t *testing.T, name string, r editCostRendering, change blockChange) (bool, string) {
	t.Helper()
	s.edits++
	read := func(index int) (*Node, error) { return change.next.Children[index], nil }
	want, wantOffsets, wantLayout, wantErr := RenderWithLayout(change.next)
	equal := func(who, markdown string, offsets []BlockOffset, layout *Layout) {
		switch {
		case wantErr != nil:
			t.Errorf("%s: %s spliced a document whose whole render refuses it: %v", name, who, wantErr)
		case markdown != want:
			t.Errorf("%s: %s answers %q; the whole render %q", name, who, markdown, want)
		case !reflect.DeepEqual(layout, wantLayout):
			t.Errorf("%s: %s records %+v; the whole render %+v", name, who, layout, wantLayout)
		case !reflect.DeepEqual(offsets, wantOffsets):
			t.Errorf("%s: %s answers the offsets %+v; the whole render %+v", name, who, offsets, wantOffsets)
		}
	}
	markdown, offsets, layout, ok, why, _ := s.agentSplice(r.markdown, r.offsets, r.layout, change.runs, read)
	if ok {
		s.spliced++
		equal("the agent edit's splice", markdown, offsets, layout)
	} else {
		s.declined++
	}
	if markdown, offsets, layout, ok := r.layout.Splice(r.markdown, r.offsets, change.runs, read); ok {
		equal("the room's splice", markdown, offsets, layout)
	}
	return ok, why
}

// renderingOfTree is tree's whole render, or the render's refusal.
func renderingOfTree(tree *Node) (editCostRendering, error) {
	markdown, offsets, layout, err := RenderWithLayout(tree)
	return editCostRendering{markdown: markdown, offsets: offsets, layout: layout}, err
}

// narrowedWriter is one writer of R1's seventh case as the generated set of
// TestTheNarrowedVerbatimRuleIsSound writes it: its probe values that read back at their place
// and those that do not, and the node holding a value. A writer of inline text puts that node in
// a paragraph's line of text; the code block language's node is the code block itself.
type narrowedWriter struct {
	name              string
	inline            bool
	readBack, leaking []string
	holding           func(value string) *Node
}

// narrowedWriters is the writers the generated set covers: inline html, a code span, a link's and
// an image's title, and a code block's language, each with the probe values of the plan's
// section 19.
func narrowedWriters() []narrowedWriter {
	return []narrowedWriter{
		{"inline html", true, []string{"<span>", "</span>", "<br/>", "<!-- c -->"}, []string{"~~~", "<!--", "<span\n\ntitle>"}, narrowedHTML},
		{"code span", true, []string{"a\nb"}, []string{"a\n~~~\nb", "a\n- one", "a\n\nb"}, func(value string) *Node {
			return textOf(value, Mark{Type: "inlineCode"})
		}},
		{"link title", true, []string{"a\nb", "~note"}, []string{"a\n~~~\nb"}, narrowedLink},
		{"image title", true, []string{"~note"}, []string{"a\n~~~\nb"}, func(value string) *Node {
			return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("alt"), Title: Some(value)}}}
		}},
		{"code block language", false, []string{"~x"}, []string{"`\n~~~", "~`"}, func(value string) *Node {
			return codeBlockOf(value, "x := 1")
		}},
	}
}

// narrowedPlace is one place the schema admits a writer in, as the generated set builds it: the
// top-level block holding the writer's block, and whether the place is the document's first
// block, or its last, which no next block follows. admits says whether the schema holds a block
// of the writer there; a pair it does not admit is built all the same, and Validate refuses it.
// declines names the values that read back elsewhere and whose block, in this place, does not read
// back at its place as written, so the narrowed rule declines it as soundness asks.
type narrowedPlace struct {
	name        string
	first, last bool
	hold        func(block *Node) *Node
	admits      func(writer narrowedWriter) bool
	declines    func(value string) bool
}

// narrowedPlaces is the places of the plan's section 19: the document's first block, a middle
// block, its last block, a list item, a blockquote, a table cell, a heading, a footnote
// definition and a typed block. A heading holds inline content alone and a table cell one
// paragraph, so neither admits a code block. A marked heading does not read back at its place
// as written whatever the value, and a table cell does not where the value holds a line break,
// which a table's row has no line for: each declines there.
func narrowedPlaces() []narrowedPlace {
	itself := func(block *Node) *Node { return block }
	every := func(narrowedWriter) bool { return true }
	inlineOnly := func(writer narrowedWriter) bool { return writer.inline }
	never := func(string) bool { return false }
	return []narrowedPlace{
		{"the first block", true, false, itself, every, never},
		{"a middle block", false, false, itself, every, never},
		{"the last block", false, true, itself, every, never},
		{"a list item", false, false, func(block *Node) *Node {
			// A list item opens with a paragraph, which a code block follows.
			if block.Type != "paragraph" {
				return bulletList(false, listItem(false, paragraph("An item."), block))
			}
			return bulletList(false, listItem(false, block))
		}, every, never},
		{"a blockquote", false, false, func(block *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{block}} }, every, never},
		{"a table cell", false, false, func(block *Node) *Node {
			table := spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}, {1, 1}})
			table.Children[1].Children[0].Children = []*Node{block}
			return table
		}, inlineOnly, func(value string) bool { return strings.Contains(value, "\n") }},
		{"a heading", false, false, func(block *Node) *Node {
			if block.Type != "paragraph" {
				return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{block}}
			}
			return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: block.Children}
		}, inlineOnly, func(string) bool { return true }},
		{"a footnote definition", false, false, func(block *Node) *Node { return footnoteDefinition("fd", block) }, every, never},
		{"a typed block", false, false, func(block *Node) *Node {
			return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("narrowed-callout"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{block}}
		}, every, never},
	}
}

// narrowedNextBlocks is the blocks of the plan's section 19 that follow the writer's block: a
// paragraph that calls `[^n]` and holds `[x]`, a bullet list, an ordered list, a rule, a fenced
// code block, a typed block, a footnote definition, and no block (nil).
func narrowedNextBlocks() []struct {
	name  string
	block func() *Node
} {
	return []struct {
		name  string
		block func() *Node
	}{
		{"a paragraph calling [^n] and holding [x]", func() *Node { return paragraphOf(textOf("See [^n] and [x] here.")) }},
		{"a bullet list", func() *Node { return bulletList(false, listItem(false, paragraph("next item"))) }},
		{"an ordered list", func() *Node {
			return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("next item"))}}
		}},
		{"a rule", func() *Node { return &Node{Type: "hr"} }},
		{"a fenced code block", func() *Node { return codeBlockOf(nil, "next code") }},
		{"a typed block", func() *Node {
			return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("narrowed-next"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{paragraph("next callout")}}
		}},
		{"a footnote definition", func() *Node { return footnoteDefinition("n", paragraph("next note")) }},
		{"no block", nil},
	}
}

// narrowedMatrixRow is one generated document: the writer's value in a place before a next block,
// the block an edit changes, and the decision and cause that edit's agent splice must answer,
// named before it runs; inapplicable says the schema does not admit the writer in that place.
type narrowedMatrixRow struct {
	what, group  string
	tree         *Node
	edited       int
	spliced      bool
	cause        string
	inapplicable bool
	follower     bool
}

// narrowedMatrix is the generated set of TestTheNarrowedVerbatimRuleIsSound: each writer, with
// each probe value, in each place, before each next block (the last block before none). The
// edit changes the paragraph before the writer's block, or, where the writer's block is the
// first, the next block where it holds text and the writer's block itself where it holds none (a
// rule); a value that reads back splices, one that does not declines with the cause `verbatim
// text`, and a document of the writer's block alone declines as fewer than two blocks.
func narrowedMatrix() []narrowedMatrixRow {
	var rows []narrowedMatrixRow
	for _, writer := range narrowedWriters() {
		values := append(append([]string(nil), writer.readBack...), writer.leaking...)
		for at, value := range values {
			reads := at < len(writer.readBack)
			for _, place := range narrowedPlaces() {
				for _, next := range narrowedNextBlocks() {
					if place.last && next.block != nil {
						continue
					}
					probe := writer.holding(value)
					if writer.inline {
						probe = narrowedParagraph(probe)
					}
					var blocks []*Node
					if !place.first {
						blocks = append(blocks, paragraphOf(textOf("An intro paragraph.")))
					}
					blocks = append(blocks, place.hold(probe))
					if next.block != nil {
						blocks = append(blocks, next.block())
					}
					row := narrowedMatrixRow{
						what:         fmt.Sprintf("%s %q in %s before %s", writer.name, value, place.name, next.name),
						group:        fmt.Sprintf("%s %q in %s", writer.name, value, place.name),
						tree:         document(blocks...),
						spliced:      reads,
						inapplicable: !place.admits(writer),
						follower:     next.block != nil,
					}
					declines := !reads || place.declines(value)
					switch {
					case len(blocks) < 2:
						// A document of one block is no render a splice continues (finish),
						// and a marked block declines before that guard is read.
						row.spliced, row.cause = false, "the rendering is not one a splice continues"
						if declines {
							row.cause = wantVerbatimCause
						}
					case declines:
						row.spliced, row.cause = false, wantVerbatimCause
					}
					if place.first && len(blocks) >= 2 && edited(blocks[1]) != nil {
						row.edited = 1
					}
					rows = append(rows, row)
				}
			}
		}
	}
	return rows
}

// narrowedGuardParagraph is a paragraph the writer rule marks, holding a mid-line `<span>`, and
// then breaks more lines, each a hard break and a word, than the growth guard lets one block's
// measuring parse count (nodeGuard times MaxDocumentElements nodes, lines and cells), so that
// parse stops before the paragraph's end.
func narrowedGuardParagraph(lines int) *Node {
	inline := []*Node{textOf("Before "), narrowedHTML("<span>"), textOf(" after.")}
	for range lines {
		inline = append(inline, narrowedBreak(), textOf("w"))
	}
	return paragraphOf(inline...)
}

// TestTheNarrowedVerbatimRuleIsSound holds the narrowed rule of R1's seventh case to the whole
// parse and the whole render (the plan's section 19): it never splices where the whole render or
// the whole read of the document differs from the splice. Over every shape of the corpus, and
// over a generated set - each writer, with each probe value, in each place the schema admits it,
// before each next block - each document is held to narrowedSoundness.sound, and each generated
// row's edit to the decision and cause it names before it runs; a pair the schema does not admit
// is listed inapplicable and Validate refuses it. Beside them: the starts of a block of HTML that
// outlive a blank line, each a row of its own, and each in the document's last block; the rows of
// the labels a block's parse defines; the block before an edited, inserted or deleted block,
// whose flag reads its new follower, through the agent's splice and the room's; a marked
// paragraph past the growth guard, which reads back on the read-back budget; and a document whose
// whole parse refuses with no block marked, which ParseBlocks detects. It posts the documents,
// the probes that spliced and declined, and the pairs that decline only with their follower.
func TestTheNarrowedVerbatimRuleIsSound(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	s := &narrowedSoundness{
		narrowed:    headPrimitive[func(tree *Node) ([]int, bool, error)](t, probe, "NarrowedVerbatimBlocks"),
		cause:       headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause"),
		parseBlocks: headPrimitive[func(markdown string, layout *Layout, touched []int) ([]*Node, error)](t, probe, "ParseTouchedBlocks"),
		measure:     headPrimitive[func(markdown string, layout *Layout) (int, int, int, DocumentSize)](t, probe, "LayoutMeasure"),
		agentSplice: headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice"),
	}

	corpus := 0
	for _, named := range corpusTrees(t) {
		if _, rendered := s.sound(t, "corpus "+named.name, named.tree); rendered {
			corpus++
		}
	}

	built, inapplicable, readsBack, leaks := 0, 0, 0, 0
	alone := map[string]bool{}
	pairOnly := 0
	for _, row := range narrowedMatrix() {
		if row.inapplicable {
			if err := row.tree.Validate(); err == nil {
				t.Errorf("%s: listed inapplicable, and Validate accepts the document", row.what)
			}
			inapplicable++
			continue
		}
		marks, rendered := s.sound(t, row.what, row.tree)
		if !rendered {
			t.Errorf("%s: the document does not render\n%s", row.what, narrowedRendering(row.tree))
			continue
		}
		built++
		if !row.follower {
			alone[row.group] = len(marks) > 0
		}
		r := renderingOf(t, row.tree)
		ok, why := s.splice(t, row.what, r, editedAt(t, row.tree, row.edited))
		spliced, cause := row.spliced, row.cause
		if ok != spliced || !ok && cause != "" && why != cause {
			t.Errorf("%s: the agent edit answered spliced %v (%q); want spliced %v (%q), of the rendering\n%s", row.what, ok, why, spliced, cause, r.markdown)
		}
		if row.spliced {
			readsBack++
		} else {
			leaks++
		}
	}
	for _, row := range narrowedMatrix() {
		if row.inapplicable || !row.follower {
			continue
		}
		if marks, _, err := s.narrowed(row.tree); err == nil && len(marks) > 0 && !alone[row.group] {
			pairOnly++
		}
	}

	// Each start of a block of HTML that outlives a blank line: at a paragraph's start, alone
	// and in a list item, closed in the middle of a line, and in the document's last block.
	for _, row := range narrowedHTMLBlockStartRows() {
		s.sound(t, row.what, row.tree)
	}
	for _, start := range htmlBlockStarts() {
		last := document(paragraphOf(textOf("An intro paragraph.")), paragraphOf(narrowedHTML(start.open), textOf(" after.")))
		if marks, _ := s.sound(t, start.open+" in the document's last block", last); !slices.Equal(marks, []int{1}) {
			t.Errorf("%s at the start of the document's last block, read alone: the narrowed flag marks %v; want [1], since the reader refuses a block of HTML", start.open, marks)
		}
	}
	for _, row := range narrowedFrontMatterRows() {
		s.sound(t, row.what, row.tree)
	}

	// The splice decisions of the labels a block's parse defines and of the block before an
	// edited, inserted or deleted block, through the agent's splice and the room's.
	var decisions []spliceDecisionRow
	add := func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow {
		decisions = append(decisions, spliceDecisionRow{name: name, doc: doc, change: change, spliced: spliced})
		return &decisions[len(decisions)-1]
	}
	narrowedLabelRows(t, add)
	narrowedPredecessorRows(t, add)
	htmlBlockStartRows(t, add)
	for _, row := range decisions {
		ok, why := s.splice(t, row.name, renderingOf(t, row.doc), row.change)
		if ok != row.spliced || row.cause != "" && why != row.cause {
			t.Errorf("%s: the agent edit answered spliced %v (%q); want spliced %v (%q)", row.name, ok, why, row.spliced, row.cause)
		}
		s.sound(t, row.name+", after", row.change.next)
	}

	// A marked paragraph past the growth guard reads back on the read-back budget, which holds
	// no element limit, so it is not flagged and the edit beside it splices.
	guard := document(narrowedGuardParagraph(70_000), paragraphOf(textOf("A plain paragraph.")))
	if r, err := renderingOfTree(guard); err != nil {
		t.Errorf("the paragraph past the growth guard does not render: %v", err)
	} else {
		if _, _, _, size := s.measure(r.markdown, r.layout); size.Counted {
			t.Errorf("the paragraph past the growth guard measures %+v; want its measuring parse stopped at the guard, uncounted", size)
		}
		if marks, _, err := s.narrowed(guard); err != nil || len(marks) > 0 {
			t.Errorf("the paragraph past the growth guard: the narrowed flag marks %v (%v); want none, since it reads back on the read-back budget", marks, err)
		}
		if ok, why := s.splice(t, "the edit beside the paragraph past the growth guard", r, editedAt(t, guard, 1)); !ok {
			t.Errorf("the edit beside the paragraph past the growth guard declined (%q); want it spliced", why)
		}
	}

	// An unmarked paragraph that renders `[**x**]: /u`, a link reference definition the whole
	// parse refuses, beside a paragraph whose mid-line `<i>x</i>` reads back: no block is marked,
	// and ParseBlocks of the other paragraph detects the whole parse's refusal.
	reference := document(paragraphOf(textOf("["), textOf("x", Mark{Type: "strong"}), textOf("]: /u")),
		paragraphOf(textOf("Before "), narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" after.")))
	if r, err := renderingOfTree(reference); err != nil || !strings.HasPrefix(r.markdown, "[**x**]: /u") {
		t.Errorf("the link reference definition's paragraph renders %q (%v); want it to open with [**x**]: /u", r.markdown, err)
	} else {
		_, wantErr := ParseRendering(r.markdown)
		if wantErr == nil {
			t.Errorf("the whole parse reads %q; want it refused as a link reference definition", r.markdown)
		}
		if _, err := s.parseBlocks(r.markdown, r.layout, []int{1}); !sameRefusal(err, wantErr) {
			t.Errorf("ParseBlocks of the other paragraph answers %v; the whole parse %v", err, wantErr)
		}
		s.sound(t, "a link reference definition beside a marked paragraph", reference)
	}

	t.Logf("corpus documents: %d", corpus)
	t.Logf("generated documents: %d built, %d pairs inapplicable; probes that read back %d, that leak %d", built, inapplicable, readsBack, leaks)
	t.Logf("documents held: %d, of which %d hold a marked block; edits %d: %d spliced, %d declined; whole-parse refusals detected: %d",
		s.documents, s.marked, s.edits, s.spliced, s.declined, s.detected)
	t.Logf("generated pairs the pair read declines where the block read alone does not: %d", pairOnly)
}
