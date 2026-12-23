package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// craftedInline is count candidates drawn from source, each a title that misreads at its first
// choice, a code span or an HTML value whose lines conflict (a fence one opens runs into the next, a
// raw delimiter row inside a code span, a backtick fence run an HTML value's last line opens), each
// after a text, and a text after the last.
func craftedInline(source *seededSource, count int) []*Node {
	titles := []string{"a\n<span>\n+ b", "a\n# b", "a\n10. b", "a\n```\nb", "a\n|-|-|\nb", "a\n- b"}
	codes := []string{"&\n``", "a\n```\nb", "x\n|-|-|\ny", "a``b", "a\n~~~", "```", "x\n|-|\ny\nz", "a | b\n|-|-|\nc"}
	htmls := []string{"<span>", "<b>\n</b>", "<pre title=\"a\n```\">", "<x\n# b>", "<a\n|-|-|\nb=\"c\">", "#\n", "<br>", "~~~"}
	texts := []string{" w ", " a | b ", " ", "x", " \\` ", "!", " *a* "}
	var nodes []*Node
	for range count {
		nodes = append(nodes, seededText(seededPick(source, texts)))
		switch source.intn(3) {
		case 0:
			nodes = append(nodes, seededLink("x", seededPick(source, titles)))
		case 1:
			nodes = append(nodes, seededCodeSpan(seededPick(source, codes)))
		default:
			nodes = append(nodes, seededHTML(seededPick(source, htmls)))
		}
	}
	return append(nodes, seededText(" end"))
}

// manyCandidateTrees are textblocks holding many candidates each (craftedInline), from a fixed
// seed, in a paragraph, a list item, a quote, a level-two heading and a heading's code spans that
// want different forms; and a list of code blocks whose languages misread.
func manyCandidateTrees() []seededTree {
	source := seededSource{state: 11}
	inline := func(count int) []*Node { return craftedInline(&source, count) }
	var trees []seededTree
	for variant := range 8 {
		count := 12 + source.intn(28)
		trees = append(trees,
			seededTree{name: fmt.Sprintf("paragraph/%d", variant), tree: roundTripDoc(seededParagraph(inline(count)...), seededParagraph(seededText("after")))},
			seededTree{name: fmt.Sprintf("list item/%d", variant), tree: roundTripDoc(seededBulletList(seededItem(seededParagraph(inline(count)...))))},
			seededTree{name: fmt.Sprintf("quote/%d", variant), tree: roundTripDoc(seededQuote(seededParagraph(inline(count)...)), seededParagraph(seededText("after")))},
			seededTree{name: fmt.Sprintf("heading/%d", variant), tree: roundTripDoc(seededHeading(2, inline(count/3)...), seededParagraph(seededText("after")))},
		)
		forms := []*Node{seededText("h "), seededCodeSpan("a``b"), seededText(" and "), seededCodeSpan("```"), seededText(" "), seededHTML("<b>")}
		trees = append(trees, seededTree{name: fmt.Sprintf("heading forms/%d", variant), tree: roundTripDoc(seededHeading(1+variant%2, forms...))})
		var items []*Node
		for range count {
			items = append(items, seededItem(seededParagraph(seededText("x")), seededCodeBlock(seededPick(&source, []string{"a b", "~note", "a\nb", "a\\b", "a&b"}), "x")))
		}
		trees = append(trees, seededTree{name: fmt.Sprintf("languages/%d", variant), tree: roundTripDoc(seededBulletList(items...))})
	}
	return trees
}

// requireSpelledWithinBudget checks both parses, the block/document boundary and every lossy
// node's earlier rungs. Byte work is measured separately in an isolated process.
func requireSpelledWithinBudget(t *testing.T, tree *Node) (DocumentSpelling, *documentSpeller) {
	t.Helper()
	EnsureBlockIDs(tree)
	spelling, s, missed := spelledWith(t, tree, 0)
	stored, _ := seededStored(t, tree, spelling)
	requireReadsBack(t, stored, spelling.Tree)
	if len(missed) != 0 {
		t.Fatalf("Spell() read the top-level blocks %v back on their own but otherwise in %q", missed, stored)
	}
	requireNoListedSpellingReadsBack(t, s)
	return spelling, s
}

// Many candidates in one block keep every node whose listed spelling reads back in place.
func TestManyCandidatesInOneBlockAreSpelledWithinTheRestoresBudget(t *testing.T) {
	t.Parallel()
	for _, row := range manyCandidateTrees() {
		t.Run(row.name, func(t *testing.T) {
			requireSpelledWithinBudget(t, row.tree)
		})
	}
}

// Rows the restore reads back: an HTML value beside emphasis and beside a link's text, at the
// mark's edge and between two runs of it (an HTML node carries no mark); an HTML value holding a
// line break before a later candidate's backtick on its line, where the restore of either changes
// the other's info string; and a heading whose two code spans want different forms.
func TestTheRestoreReadsMarksInfoStringsAndHeadingForms(t *testing.T) {
	t.Parallel()
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://u.test"), Title: Null[string]()}}}
	marked := func(node *Node, marks ...Mark) *Node {
		node.Marks = marks
		return node
	}
	rows := map[string]*Node{
		"an HTML value at the edge of emphasis":  roundTripDoc(seededParagraph(seededText("a "), seededHTML("<b>\n</b>"), marked(seededText("x"), emphasis), seededText(" "), seededLink("x", "a\n# b"))),
		"an HTML value between runs of emphasis": roundTripDoc(seededParagraph(marked(seededText("a "), emphasis), seededHTML("<b>\n# x</b>"), marked(seededText(" b"), emphasis), seededText(" "), seededCodeSpan("&\n``"))),
		"an HTML value at the edge of a link":    roundTripDoc(seededParagraph(seededText("see "), seededHTML("<b>\n</b>"), marked(seededText("x"), link), seededText(" "), seededCodeSpan("a\n```\nb"))),
		"an HTML value between runs of a link":   roundTripDoc(seededParagraph(seededText("see "), marked(seededText("a "), link), seededHTML("<x\n# b>"), marked(seededText(" b"), link), seededText(" "), seededLink("y", "a\n- b"))),
		"an HTML value's fence run before a later code span on its line": roundTripDoc(seededParagraph(
			seededText("a "), seededHTML("<pre title=\"\n```\">"), seededText(" b "), seededCodeSpan("c\n~~~"), seededText(" "), seededHTML("<b>\n</b>"))),
		"an HTML value's fence run before a later HTML value on its line": roundTripDoc(seededParagraph(
			seededText("a "), seededHTML("<x\n```y>"), seededText(" "), seededHTML("<b>\n</b>"), seededText(" "), seededCodeSpan("`"))),
		"a heading whose two code spans want different forms": roundTripDoc(seededHeading(2, seededText("h "), seededCodeSpan("a``b"), seededText(" "), seededCodeSpan("```"), seededText(" "), seededHTML("<b>"))),
		"a heading's code spans beside a hard break":          roundTripDoc(seededHeading(1, seededText("h"), seededHardBreak(), seededCodeSpan("a``b"), seededText(" "), seededHTML("<x\n# b>"))),
	}
	names := make([]string, 0, len(rows))
	for name := range rows {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireSpelledWithinBudget(t, rows[name])
		})
	}
}

// A paragraph of a thousand links whose titles misread at their first choice, and one of two
// thousand HTML values whose last lines open a fence, which every other one's code span after it on
// its line keeps from opening, so that the fence each of the others opens swallows the rest of the
// paragraph, each beside two thousand paragraphs of filler, are spelled within the restore's
// budget, through Spell and through a room's edit on the settlement's path; each time is logged
// beside the same work on a tree holding no candidate.
func TestLongBlocksOfCandidatesAreSpelledWithinTheRestoresBudget(t *testing.T) {
	t.Parallel()
	filler := roundTripParagraph(roundTripText(strings.TrimSpace(strings.Repeat("filler text ", 30))))
	rows := []struct {
		name             string
		candidate, plain []*Node
	}{
		{"a thousand links titled a, <span>, + b", []*Node{roundTripLink("x", "a\n<span>\n+ b")}, []*Node{roundTripLink("x", "a span b")}},
		{"two thousand HTML values opening a fence, every other one before a code span", []*Node{
			roundTripHTML("<pre title=\"a\n```\">"), roundTripText(" a "), roundTripHTML("<pre title=\"a\n```\">"), roundTripText(" a "), roundTripCode("c")}, []*Node{
			roundTripText("pre title a"), roundTripText(" a "), roundTripText("pre title a"), roundTripText(" a "), roundTripCode("c")}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			build := func(nodes []*Node) *Node {
				var inline []*Node
				for range 1000 {
					inline = append(append(inline, roundTripText(" a ")), nodes...)
				}
				blocks := []*Node{roundTripParagraph(inline...)}
				for range 2000 {
					blocks = append(blocks, filler)
				}
				doc := roundTripDoc(blocks...)
				EnsureBlockIDs(doc)
				return doc
			}
			doc := build(row.candidate)
			started := time.Now()
			spelling, s := requireSpelledWithinBudgetOnce(t, doc)
			took := time.Since(started)
			plainStarted := time.Now()
			if _, err := Render(build(row.plain)); err != nil {
				t.Fatal(err)
			}
			plain := time.Since(plainStarted)
			t.Logf("Spell of %d bytes: %v, %d rounds of the paragraph; Render of the same with no candidate: %v",
				s.r.b.Len(), took, s.blocks[0].reading.rounds, plain)
			plainSpelling, _, _ := spelledWith(t, build(row.plain), 0)
			candidate, none := spliceEdit(t, spelling), spliceEdit(t, plainSpelling)
			t.Logf("a room edit of the paragraph splices in %v, and in %v holding no candidate", candidate, none)
		})
	}
}

// requireSpelledWithinBudgetOnce is requireSpelledWithinBudget with no brute-force reading, which a
// thousand nodes in a document near the byte bound cannot afford.
func requireSpelledWithinBudgetOnce(t *testing.T, tree *Node) (DocumentSpelling, *documentSpeller) {
	t.Helper()
	spelling, s, missed := spelledWith(t, tree, 0)
	requireReadsBack(t, spelling.Markdown, spelling.Tree)
	if len(missed) != 0 {
		t.Fatalf("Spell() missed blocks %v", missed)
	}
	return spelling, s
}

// spliceEdit is how long a room's edit of the first block of base's tree takes on a settlement's
// path (settlement.splicedSpelling): base's layout spliced with no search where base keeps one and
// every block it writes reads back, else a spelling of the whole edited tree. What it writes reads
// back as that tree.
func spliceEdit(t *testing.T, base DocumentSpelling) time.Duration {
	t.Helper()
	doc := base.Tree
	after := &Node{Type: "doc", Children: slices.Clone(doc.Children)}
	changed := *doc.Children[0]
	changed.Children = append(slices.Clone(changed.Children), roundTripText(" edited"))
	after.Children[0] = &changed
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(doc.Children) - 1}}
	started := time.Now()
	var markdown string
	spliced := false
	if base.Layout != nil {
		var ok, readsBack bool
		markdown, _, _, ok, readsBack = base.Layout.SpliceUnsearched(base.Markdown, base.Offsets, runs, func(at int) (*Node, error) { return after.Children[at], nil })
		spliced = ok && readsBack
	}
	if !spliced {
		spelled, _, _ := spelledWith(t, after, 0)
		markdown = spelled.Markdown
		if !spelled.Rendered {
			var err error
			if markdown, _, err = RenderUnsearched(after); err != nil {
				t.Fatal(err)
			}
		}
	}
	took := time.Since(started)
	requireReadsBack(t, markdown, after)
	return took
}
