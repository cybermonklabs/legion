package pmdoc

// The narrowed reading of R1's seventh case (verbatim_contained.go, dispatch://INFRA-7453, the
// plan's section 19). The writer rule of P7 flags every block holding text the renderer writes
// as it stands; the narrowing asks one thing more of such a block, and the measurement's
// narrowed share is of the blocks it still marks: whether the block's own rendering, read at its
// place in the document with the labels the blocks' parses define and together with the block
// that follows it, is refused, does not read back as the block as written, or changes how the
// following block reads. The document's last block has no follower and is read by itself.
//
// This is a head-only test: the narrowed rule is a function only the head has, so the file
// compiles at the base and the test fails there naming the probe method it cannot find (section
// 3's rule). It reaches the rule through the edit-cost probe, found by reflection
// (editCostProbe, headPrimitive, edit_cost_probe_test.go), and names no head-only symbol.
//
// The contract this test holds the head to, beside the ones edit_cost_probe_test.go lists:
//
//   - NarrowedVerbatimBlocks(tree *Node) ([]int, bool, error): the top-level blocks of tree the
//     narrowed flag marks, ascending; whether the labels the blocks' parses define hold two
//     spellings the parser reads as one, which is R1's first case and marks no block; and the
//     refusal of the render that reads them, which leaves a state of the measurement uncertain.
//
// Every probe value of the plan's section 19 has a row: each that reads back at its place is
// marked by the writer rule and by no narrowed flag, and each that does not is marked. Each
// start of a block of HTML that outlives a blank line has a row of its own
// (narrowedHTMLBlockStartRows), the rows of two labels that fold to one key answer folded, in
// both orders of the fixture, and the corpus answers no marked block wherever no block of it
// holds a writer at all.

import (
	"fmt"
	"slices"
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
	for _, probe := range []struct {
		what  string
		block *Node
	}{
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
		{"an open tag whose attribute value holds a line break", narrowedParagraph(narrowedHTML("<span title=\"a\nb\">"))},
		{"a code span holding a line break", narrowedParagraph(textOf("a\nb", Mark{Type: "inlineCode"}))},
		{"a link title holding a line break", narrowedParagraph(narrowedLink("a\nb"))},
		{"a one-line link title starting with a fence character", narrowedParagraph(narrowedLink("~note"))},
		{"a code block language starting with a tilde", codeBlockOf("~x", "x := 1")},
	} {
		rows = append(rows, narrowedRow{what: probe.what, tree: narrowedMiddle(probe.block), writers: []int{1}})
	}
	// The probe values that do not read back, each marked where it stands.
	for _, probe := range []struct {
		what  string
		block *Node
	}{
		{"an inline html value opening a fence", narrowedParagraph(narrowedHTML("~~~"))},
		{"an inline html value opening a comment it does not close", narrowedParagraph(narrowedHTML("<!--"))},
		{"an inline html value holding a blank line", narrowedParagraph(narrowedHTML("<span\n\ntitle>"))},
		{"a block-level tag as the first inline of a paragraph", paragraphOf(narrowedHTML("<pre>"), textOf(" after."))},
		{"a paragraph whose only content is one complete tag", paragraphOf(narrowedHTML("<span>"))},
		{"a block-level tag opening a line after a hard break", paragraphOf(
			textOf("Before"), narrowedBreak(), narrowedHTML("<div>"), textOf(" after."))},
		{"a code block language holding a line break that leaves its fence open", codeBlockOf("`\n~~~", "x := 1")},
		{"a code block language its own fence takes in", codeBlockOf("~`", "x := 1")},
		{"a link title holding a line break before a fence opener", narrowedParagraph(narrowedLink("a\n~~~\nb"))},
		{"a code span holding a line break before a fence opener", narrowedParagraph(textOf("a\n~~~\nb", Mark{Type: "inlineCode"}))},
		{"a code span whose second line is a bullet", narrowedParagraph(textOf("a\n- one", Mark{Type: "inlineCode"}))},
		{"a code span holding a blank line", narrowedParagraph(textOf("a\n\nb", Mark{Type: "inlineCode"}))},
		{"a later front-matter node opening a fence", frontmatterOf("---\n~~~\n---")},
		{"a later front-matter node opening a comment it does not close", frontmatterOf("---\n<!--\n---")},
	} {
		rows = append(rows, narrowedRow{what: probe.what, tree: narrowedMiddle(probe.block), marked: []int{1}, writers: []int{1}})
	}
	rows = append(rows, narrowedHTMLBlockStartRows()...)
	return append(rows, narrowedFrontMatterRows()...)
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
