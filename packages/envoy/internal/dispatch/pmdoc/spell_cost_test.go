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

// The HTML row stresses bounded search; the title and plain rows must remain lossless. The
// original occurrence positions distinguish a changed HTML value from damage to its neighbors.
func TestLongBlocksOfCandidatesAreSpelledWithinTheRestoresBudget(t *testing.T) {
	t.Parallel()
	filler := roundTripParagraph(roundTripText(strings.TrimSpace(strings.Repeat("filler text ", 30))))
	rows := []struct {
		name             string
		candidate, plain []*Node
		adversarial      bool
	}{
		{"a thousand links titled a, <span>, + b", []*Node{roundTripLink("x", "a\n<span>\n+ b")}, []*Node{roundTripLink("x", "a span b")}, false},
		{"two thousand HTML values opening a fence, every other one before a code span", []*Node{
			roundTripHTML("<pre title=\"a\n```\">"), roundTripText(" a "), roundTripHTML("<pre title=\"a\n```\">"), roundTripText(" a "), roundTripCode("c")}, []*Node{
			roundTripText("pre title a"), roundTripText(" a "), roundTripText("pre title a"), roundTripText(" a "), roundTripCode("c")}, true},
	}
	// The rows run one after another inside the case, so the case holds one parallel slot and waits
	// for no other between its rows, which the case cap would count.
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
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
			check := requireSpelledWithinBudgetOnce
			if row.adversarial {
				check = requireHTMLSpelledWithinBudgetOnce
			}
			started := time.Now()
			spelling, s := check(t, doc)
			took := time.Since(started)
			plainDoc := build(row.plain)
			plainStarted := time.Now()
			if _, err := Render(plainDoc); err != nil {
				t.Fatal(err)
			}
			plain := time.Since(plainStarted)
			t.Logf("Spell of %d bytes: %v, %d rounds of the paragraph; Render of the same with no candidate: %v",
				s.r.b.Len(), took, s.blocks[0].reading.rounds, plain)
			plainSpelling, _ := requireSpelledWithinBudgetOnce(t, plainDoc)
			candidate, candidatePath := spliceEdit(t, doc, spelling, check)
			none, plainPath := spliceEdit(t, plainDoc, plainSpelling, requireSpelledWithinBudgetOnce)
			t.Logf("candidate paragraph edit: %s in %v; candidate-free paragraph edit: %s in %v",
				candidatePath, candidate, plainPath, none)
		})
	}
}

// The long fixtures cannot afford a separate search of every lost occurrence.
func requireSpelledWithinBudgetOnce(t *testing.T, tree *Node) (DocumentSpelling, *documentSpeller) {
	t.Helper()
	spelling, s, missed := spelledWith(t, tree, 0)
	if spelling.Stopped || len(spelling.Losses) != 0 {
		t.Fatalf("Spell() stopped=%v with %d losses; want the written tree without loss", spelling.Stopped, len(spelling.Losses))
	}
	if spelling.Tree == nil || !spelling.Tree.EqualWithBlockIDs(tree) {
		t.Fatal("Spell() did not retain the original written tree")
	}
	requireLongSpellingResult(t, tree, spelling, s, missed)
	return spelling, s
}

func requireHTMLSpelledWithinBudgetOnce(t *testing.T, tree *Node) (DocumentSpelling, *documentSpeller) {
	t.Helper()
	spelling, s, missed := spelledWith(t, tree, 0)
	if s == nil || len(s.blocks) != len(tree.Children) || s.blocks[0] == nil {
		t.Fatal("the HTML paragraph has no occurrence-level spelling")
	}
	b := s.blocks[0]
	if len(b.deleted) != 0 || b.removed {
		t.Fatalf("HTML paragraph removed=%v with %d unpositioned losses", b.removed, len(b.deleted))
	}
	paragraph := *tree.Children[0]
	paragraph.Children = slices.Clone(paragraph.Children)
	occurrence, changed := 0, 0
	for index, written := range tree.Children[0].Children {
		if written.Type != "html" {
			continue
		}
		if occurrence >= len(b.nodes) {
			t.Fatalf("HTML occurrence %d at /0/%d has no ladder", occurrence, index)
		}
		n := b.nodes[occurrence]
		occurrence++
		if n.kind != ladderHTML || len(n.path) != 0 || n.from != index || n.to != index+1 ||
			len(n.written) != 1 || !n.written[0].Equal(written) || n.bound {
			t.Fatalf("HTML occurrence %d at /0/%d: writer=%.48s path=%.64s from=%d to=%d bound=%v",
				occurrence-1, index, n.kind.writer(), pathKey(n.path), n.from, n.to, n.bound)
		}
		value := attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value()
		if value != "<pre title=\"a\n```\">" {
			t.Fatalf("HTML occurrence %d at /0/%d differs from the fixture's written value", occurrence-1, index)
		}
		var shape string
		switch n.rung() {
		case rungAsWritten:
		case rungNearest:
			paragraph.Children[index] = roundTripText(value)
			shape = "not-one-construct"
			if len(n.spelled) != 1 || !n.spelled[0].Equal(paragraph.Children[index]) ||
				!slices.Equal(n.nearest, []string{shape}) {
				t.Fatalf("HTML occurrence %d at /0/%d has an unproved nearest spelling with %d shapes",
					occurrence-1, index, len(n.nearest))
			}
		case rungFallback:
			paragraph.Children[index] = roundTripText("pre titlea")
			shape = "paragraph-text"
		default:
			t.Fatalf("HTML occurrence %d at /0/%d: rung=%d has no independently justified fixture expectation",
				occurrence-1, index, n.rung())
		}
		shapes := n.shapes()
		if shape == "" {
			if len(shapes) != 0 {
				t.Fatalf("unchanged HTML occurrence %d at /0/%d reports %d shapes", occurrence-1, index, len(shapes))
			}
			continue
		}
		if !slices.Equal(shapes, []string{shape}) || changed >= len(spelling.Losses) {
			t.Fatalf("changed HTML occurrence %d at /0/%d: shapes=%d losses=%d matched=%d",
				occurrence-1, index, len(shapes), len(spelling.Losses), changed)
		}
		loss := spelling.Losses[changed]
		cause := CauseNearestSpelling
		if spelling.Stopped {
			cause = CauseWorkBound
		}
		if loss.BlockID != paragraph.ID() || loss.Writer != WriterHTML || loss.Shape != shape ||
			loss.Cause != cause || loss.Cut != spelling.Stopped {
			t.Fatalf("HTML occurrence %d at /0/%d: writer=%.48s shape=%.48s cause=%.48s cut=%v stopped=%v blockMatches=%v",
				occurrence-1, index, loss.Writer, loss.Shape, loss.Cause, loss.Cut, spelling.Stopped, loss.BlockID == paragraph.ID())
		}
		changed++
	}
	if occurrence != len(b.nodes) || changed != len(spelling.Losses) {
		t.Fatalf("HTML occurrences=%d ladders=%d changed=%d losses=%d", occurrence, len(b.nodes), changed, len(spelling.Losses))
	}
	want := *tree
	want.Children = slices.Clone(tree.Children)
	want.Children[0] = &paragraph
	requireLongSpellingResult(t, &want, spelling, s, missed)
	return spelling, s
}

func requireLongSpellingResult(t *testing.T, want *Node, spelling DocumentSpelling, s *documentSpeller, missed []int) {
	t.Helper()
	if len(missed) != 0 {
		t.Fatalf("Spell() missed %d blocks; first /%d", len(missed), missed[0])
	}
	if !spelling.Fits || spelling.Fitted || spelling.Held != nil {
		t.Fatalf("Spell() fits=%v fitted=%v held=%v", spelling.Fits, spelling.Fitted, spelling.Held != nil)
	}
	if spelling.Tree == nil || !asWritten(spelling.Tree).EqualWithBlockIDs(asWritten(want)) {
		t.Fatal("Spell() changed content outside the independently specified occurrences")
	}
	if s != nil {
		first := firstChoiceSize(t, s.doc)
		if spelling.Bound != WorkBound(first) || !spelling.Stopped && spelling.Work > spelling.Bound ||
			spelling.Stopped && (s.budget.under > spelling.Bound || spelling.Work <= spelling.Bound ||
				spelling.Work-s.budget.under > workBoundSlack(first)) {
			t.Fatalf("Spell() stopped=%v work=%d bound=%d lastWithin=%d firstChoice=%d",
				spelling.Stopped, spelling.Work, spelling.Bound, s.budget.under, first)
		}
	}
	markdown := spelling.Markdown
	if !spelling.Rendered {
		var err error
		markdown, _, err = RenderUnsearched(want)
		if err != nil {
			t.Fatal("RenderUnsearched() refused the written fixture")
		}
	}
	requireLongReadsBack(t, markdown, want)
}

func requireLongReadsBack(t *testing.T, markdown string, want *Node) {
	t.Helper()
	written := asWritten(want)
	for _, parse := range []struct {
		name string
		read func(string) (*Node, error)
	}{
		{"ParseRendering", ParseRendering},
		{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
	} {
		got, err := parse.read(markdown)
		if err != nil || got == nil {
			t.Fatalf("%.32s refused=%v returnedNil=%v bytes=%d", parse.name, err != nil, got == nil, len(markdown))
		}
		if len(got.Children) != len(written.Children) {
			t.Fatalf("%.32s blocks=%d want=%d", parse.name, len(got.Children), len(written.Children))
		}
		for index, block := range written.Children {
			if !block.Equal(got.Children[index]) {
				t.Fatalf("%.32s differs at /%d: type=%.48s wantType=%.48s", parse.name, index, got.Children[index].Type, block.Type)
			}
		}
	}
}

// spliceEdit measures an edit through an unsearched splice when available, otherwise through a
// whole spelling or unsearched render. It does not reproduce settlement's eligibility checks.
func spliceEdit(t *testing.T, doc *Node, base DocumentSpelling, check func(*testing.T, *Node) (DocumentSpelling, *documentSpeller)) (time.Duration, string) {
	t.Helper()
	after := &Node{Type: "doc", Children: slices.Clone(doc.Children)}
	changed := *doc.Children[0]
	changed.Children = append(slices.Clone(changed.Children), roundTripText(" edited"))
	after.Children[0] = &changed
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(doc.Children) - 1}}
	started := time.Now()
	var markdown string
	path, spliced := "unsearched splice", false
	if !base.Stopped && len(base.Losses) == 0 && base.Layout != nil {
		var ok, readsBack bool
		markdown, _, _, ok, readsBack = base.Layout.SpliceUnsearched(base.Markdown, base.Offsets, runs, func(at int) (*Node, error) { return after.Children[at], nil })
		spliced = ok && readsBack
	}
	if !spliced {
		path = "whole spelling"
		spelled, _ := check(t, after)
		markdown = spelled.Markdown
		if !spelled.Rendered {
			path = "unsearched render"
			var err error
			if markdown, _, err = RenderUnsearched(after); err != nil {
				t.Fatal("RenderUnsearched() refused the written edit")
			}
		}
	}
	took := time.Since(started)
	if spliced {
		requireLongReadsBack(t, markdown, after)
	}
	return took, path
}
