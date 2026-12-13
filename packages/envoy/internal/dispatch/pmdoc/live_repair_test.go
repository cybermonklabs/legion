package pmdoc

// The live path's repair (fallBackLive, through FallBackEmailLinks), which the settlement writes
// into a live room and versions (R1 of INFRA-4848, the browser path's rule): it judges each tree it
// tries by what that tree changes in the room's tree (NewMisread), and adds no link on an address
// run that R1's rule, reading the room's text, links whole (EmailLinksInText), since the browser
// editor links such an address itself once the person ends it.

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
)

// typedDocument is a document of one paragraph holding text as typing leaves it in the browser
// editor: one text node, no link, since typing reaches no markdown reading.
func typedDocument(t *testing.T, text string) *Node {
	t.Helper()
	doc, err := Parse("x\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	doc.Children[0].Children = []*Node{{Type: "text", Text: text}}
	return doc
}

// withEmailLinks is textblock with each of links put on its text, each text node cut where a
// link starts or ends, as a reader cuts it.
func withEmailLinks(textblock *Node, links []EmailLink) *Node {
	var children []*Node
	offset := 0
	for _, node := range textblock.Children {
		length := inlineLength(node)
		if node.Type != "text" {
			children = append(children, node)
			offset += length
			continue
		}
		cuts := []int{0, length}
		for _, link := range links {
			for _, edge := range []int{link.From - offset, link.To - offset} {
				if edge > 0 && edge < length {
					cuts = append(cuts, edge)
				}
			}
		}
		slices.Sort(cuts)
		cuts = slices.Compact(cuts)
		for index := 1; index < len(cuts); index++ {
			from, to := cuts[index-1], cuts[index]
			marks := slices.Clone(node.Marks)
			for _, link := range links {
				if link.From <= offset+from && offset+to <= link.To {
					marks = append(marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(link.Href)}}})
				}
			}
			sortMarks(marks)
			children = append(children, &Node{Type: "text", Attrs: node.Attrs, Text: node.Text[from:to], Marks: marks})
		}
		offset += length
	}
	return &Node{Type: textblock.Type, Attrs: textblock.Attrs, Children: children}
}

// withEmailLinksOnly is textblock with each link that is no email link taken off (isEmailLink),
// neighbouring text nodes under the same marks joined, as the parser joins them.
func withEmailLinksOnly(textblock *Node) *Node {
	var children []*Node
	for _, node := range textblock.Children {
		marks := node.Marks
		if link := linkMarkOf(node); link != nil && !isEmailLink(link) {
			marks = withoutMark(slices.Clone(marks), "link")
		}
		if last := len(children) - 1; node.Type == "text" && last >= 0 && children[last].Type == "text" && marksEqual(sortedMarks(children[last].Marks), sortedMarks(marks)) {
			children[last] = &Node{Type: "text", Attrs: children[last].Attrs, Text: children[last].Text + node.Text, Marks: marks}
			continue
		}
		children = append(children, &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: marks, Children: node.Children})
	}
	return &Node{Type: textblock.Type, Attrs: textblock.Attrs, Children: children}
}

// The plain typed `alice@example.com`, at the end of a paragraph and before a space, is a run R1's
// rule links whole: the live repair adds no link to it, so it is no repair, and its version, the
// room's tree rendered, reads it as one whole link. `b-_www.@example.com./bob-smith@example.com`,
// a pasted shape whose rule tree the renderer cannot write, still takes the base's link on
// `smith@example.com`, which the rule links only as part of `bob-smith@example.com`, alone and
// beside a heading with an `id` or an ordered list item labelled `1.`, which no rendering writes:
// the repair is judged by what it changes in the room's tree (NewMisread).
func TestTheLiveRepairAddsNoLinkOnARunTheRuleLinksWhole(t *testing.T) {
	t.Parallel()
	const address = "alice@example.com"
	for _, text := range []string{"Write to " + address, "Write to " + address + " today"} {
		doc := typedDocument(t, text)
		want := []EmailLink{{From: len("Write to "), To: len("Write to " + address), Href: "mailto:" + address, Whole: true}}
		if links := EmailLinksInText(doc.Children[0]); !slices.Equal(links, want) {
			t.Errorf("EmailLinksInText(%q) = %+v, want %+v", text, links, want)
		}
		tree, changed, err := FallBackEmailLinks(doc)
		if err != nil || changed || tree != doc {
			t.Errorf("the live repair of the typed %q = %s, changed %t (%v); want no repair", text, inlineSummaries(tree), changed, err)
		}
		version := mustRender(t, doc)
		if back, err := ParseRendering(version); err != nil || runHolding(back, address) != (inlineRun{Text: address, Link: "mailto:" + address}) {
			t.Errorf("the version of the typed %q, %q, reads back as %s (%v), not with one whole link on %s", text, version, inlineSummaries(back), err, address)
		}
	}
	const shape = "b-_www.@example.com./bob-smith@example.com\n"
	for _, row := range []struct {
		name, before string
		edit         func(doc *Node)
	}{
		{name: "alone"},
		{name: "after a heading with an id", before: "# Hello world\n\n", edit: func(doc *Node) {
			withCore(func(heading *HeadingAttrs) { heading.ID = Some("hello-world") })(doc.Children[0])
		}},
		{name: "after an ordered list item labelled 1.", before: "1. a\n\n", edit: func(doc *Node) {
			withCore(func(item *ListItemAttrs) { item.Label, item.ListType = Some("1."), Some("ordered") })(doc.Children[0].Children[0])
		}},
	} {
		doc, err := Parse(row.before + shape)
		if err != nil {
			t.Fatalf("Parse(%q): %v", row.before+shape, err)
		}
		if row.edit != nil {
			row.edit(doc)
			if back, err := ReadBack(doc); err != nil || readsBackAsWritten(doc, back) {
				t.Fatalf("%s: the document reads back as written (%v); the row needs a block that reads back otherwise beside the shape", row.name, err)
			}
		}
		paragraph := doc.Children[len(doc.Children)-1]
		if slices.ContainsFunc(EmailLinksInText(paragraph), func(link EmailLink) bool { return link.Whole && link.Href == "mailto:"+laterAddress }) {
			t.Errorf("%s: EmailLinksInText(%s) links %s whole, where the rule links it only as part of bob-%s", row.name, inlineSummary(paragraph), laterAddress, laterAddress)
		}
		tree, changed, err := FallBackEmailLinks(doc)
		if err != nil || !changed {
			t.Errorf("%s: the live repair of %s = %s, changed %t (%v); want the base's link on %s", row.name, inlineSummaries(doc), inlineSummaries(tree), changed, err, laterAddress)
			continue
		}
		if run := runHolding(tree, laterAddress); run != (inlineRun{Text: laterAddress, Link: "mailto:" + laterAddress}) {
			t.Errorf("%s: the live repair is %s, holding %v where the base links %s whole", row.name, inlineSummaries(tree), run, laterAddress)
		}
		if misread, err := NewMisread(doc, tree); err != nil || misread != "" {
			t.Errorf("%s: the live repair %s reads back otherwise where the room's tree did not: %q (%v)", row.name, inlineSummaries(tree), misread, err)
		}
	}
	// Two pasted shapes main stores (review shapes 2560, 11419) each hold both a non-whole address
	// whose rule tree has no spelling and a trailing-underscore run (`-@e.co_`, `y@z.co_`) that
	// neither R1's rule nor main links. The rule tree's failed first rendering escapes the trailing
	// `_` without escaping `@`, so ReadBack(room) links that run whole (EmailLinksInText(room)
	// reports Whole: true). Leaving that phantom link off lets the renderer escape `@`, so the
	// repaired tree reads back as itself and equals both an upload and main's parseWriteAsBase.
	// Shapes 9031 and 11990 held the same until main's renderer of RendererVersion 11 found a
	// spelling of their rule trees, which now read back as written and take no repair.
	for _, row := range []struct {
		name, markdown, linked, plain string
	}{
		{"shape 2560", "> `x` \\-&#x2D;ftp://éx@y.co*@e.co_@d.cowww..!$_@a.b.c.test/x**(?(\\-@e.co_**\n", "_@a.b.c.test", "-@e.co_"},
		{"shape 11419", "- a\n  - &amp;<http://a.b>ZZ@x_y.com%c@d.co_a@b.co+){&period;_www.@example.com. and y@z.co_\n", "c@d.co_a", "y@z.co_"},
	} {
		doc, err := Parse(row.markdown)
		if err != nil {
			t.Fatalf("%s: Parse(%q): %v", row.name, row.markdown, err)
		}
		tree, changed, err := FallBackEmailLinks(doc)
		if err != nil || !changed {
			t.Errorf("%s: FallBackEmailLinks = %s, changed %t (%v); want repair", row.name, inlineSummaries(tree), changed, err)
			continue
		}
		for _, link := range addedLinks(doc, tree) {
			if link.whole || link.wholeInRoom {
				t.Errorf("%s: live repair adds %s on %q (wholeInRoom=%t, whole=%t), want no link on a run the rule links whole",
					row.name, link.href, inlineText(link.textblock.Children)[link.from:link.to], link.wholeInRoom, link.whole)
			}
		}
		if run := runHolding(tree, row.linked); run != (inlineRun{Text: row.linked, Link: "mailto:" + row.linked}) {
			t.Errorf("%s: live repair holds %v for %s, want linked", row.name, run, row.linked)
		}
		if run := runHolding(tree, row.plain); run.Text == "" || run.Link != "" {
			t.Errorf("%s: live repair holds %v for %s, want plain", row.name, run, row.plain)
		}
		if reading := liveReading(tree); reading != "" {
			t.Errorf("%s: live repair reads back otherwise (%s)", row.name, reading)
		}
		if uploaded, _, _, err := parseWritten(row.markdown, nil); err != nil || !withoutBlockIDs(tree).Equal(withoutBlockIDs(uploaded)) {
			t.Errorf("%s: live repair %s differs from upload %s (%v)", row.name, inlineSummaries(tree), inlineSummaries(uploaded), err)
		}
		if base, err := parseWriteAsBase(row.markdown); err != nil || !withoutBlockIDs(tree).Equal(withoutBlockIDs(base)) {
			t.Errorf("%s: live repair %s differs from base %s (%v)", row.name, inlineSummaries(tree), inlineSummaries(base), err)
		}
	}
}

// addedLink is a link a tree of the live repair holds on text the room's tree holds with no link:
// the repaired textblock, the link's text's offsets in its inline text, its href, and whether
// R1's rule links the run whole (EmailLinksInText) in the room's textblock before the repair
// (wholeInRoom) or in the repaired textblock with the link taken off (whole).
type addedLink struct {
	textblock   *Node
	from, to    int
	href        string
	whole       bool
	wholeInRoom bool
}

// addedLinks is each link tree, the live repair of doc, holds on text doc holds with no link, in
// each textblock the repair changed.
func addedLinks(doc, tree *Node) []addedLink {
	var added []addedLink
	var walk func(room, repaired *Node)
	walk = func(room, repaired *Node) {
		if room == repaired || room.Type != repaired.Type {
			return
		}
		if !isTextblock(room.Type) {
			if len(room.Children) == len(repaired.Children) {
				for index := range room.Children {
					walk(room.Children[index], repaired.Children[index])
				}
			}
			return
		}
		if inlineText(room.Children) != inlineText(repaired.Children) {
			return
		}
		roomLinks := heldLinks(room.Children)
		inRoom := EmailLinksInText(room)
		for _, run := range heldLinks(repaired.Children) {
			if slices.ContainsFunc(roomLinks, func(held heldLink) bool { return held.from < run.to && run.from < held.to }) {
				continue
			}
			link := EmailLink{From: run.from, To: run.to, Href: run.href}
			left := &Node{Type: repaired.Type, Attrs: repaired.Attrs, Children: withoutLinksOver(repaired.Children, []EmailLink{link})}
			link.Whole = true
			whole := slices.Contains(EmailLinksInText(left), link)
			wholeInRoom := slices.Contains(inRoom, link)
			added = append(added, addedLink{textblock: repaired, from: run.from, to: run.to, href: run.href, whole: whole, wholeInRoom: wholeInRoom})
		}
	}
	walk(doc, tree)
	return added
}

// heldLink is a run of inline nodes under one link: its offsets in their inline text and its href.
type heldLink struct {
	from, to int
	href     string
}

// heldLinks is each longest run of nodes, a textblock's inline nodes, under one link.
func heldLinks(nodes []*Node) []heldLink {
	var runs []heldLink
	offset := 0
	var open *Mark
	for _, node := range nodes {
		length := inlineLength(node)
		link := linkMarkOf(node)
		switch {
		case link != nil && open != nil && sameLink(link, open):
			runs[len(runs)-1].to = offset + length
		case link != nil:
			runs = append(runs, heldLink{from: offset, to: offset + length, href: attrsOf[LinkAttrs](link.Attrs.Core).Href.Value()})
		}
		open = link
		offset += length
	}
	return runs
}

// liveReading is how live, a tree of the live path, reads back: "" where its rendering reads back
// as it, "in links alone" where what it reads back as differs from it in its links alone, and "in
// text or marks" otherwise, or where it reads back as no document.
func liveReading(live *Node) string {
	back, err := ReadBack(live)
	switch {
	case err != nil:
		return "in text or marks"
	case readsBackAsWritten(live, back):
		return ""
	case differsInLinksAlone(asWritten(live), back):
		return "in links alone"
	}
	return "in text or marks"
}

// liveContext is a document holding a heading, an ordered list item and a bullet list as a paste
// and typing give them in the browser editor, which no rendering writes: the heading with the
// `id` the editor's heading plugin sets, the item labelled `1.` and typed ordered, as the editor's
// list plugin types it, and a bullet item whose `spread` reads back otherwise, as a typed item's
// does. A paragraph after them keeps a shape's own list apart from the bullet list.
func liveContext(t *testing.T) *Node {
	t.Helper()
	const markdown = "# Hello world\n\n1. a\n\n- b\n- c\n\nApart.\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q): %v", markdown, err)
	}
	withCore(func(heading *HeadingAttrs) { heading.ID = Some("hello-world") })(doc.Children[0])
	withCore(func(item *ListItemAttrs) { item.Label, item.ListType = Some("1."), Some("ordered") })(doc.Children[1].Children[0])
	setListSpread(doc.Children[2].Children[0], Some(true))
	back, err := ReadBack(doc)
	if err != nil {
		t.Fatalf("read back the context: %v", err)
	}
	if found := misreads(asWritten(doc), back, skip{}); len(found) < 3 {
		t.Fatalf("the context reads back otherwise in %d blocks, %+v; the test needs its heading, its ordered item and its bullet item to", len(found), found)
	}
	return doc
}

// R1's browser path for every shape of the deep review's generator (reviewshapes.Shapes), each
// pasted as the engine reads it, which Go's Parse is held to (TestLinkifyReadsWhatTheEngineReads),
// and repaired by the live path (FallBackEmailLinks), whose tree the settlement versions. For each
// shape main stores, the tree reads back, but for the browser path's exception: in text or marks
// only the 8 shapes whose upload stores the base reader's reading of the markdown
// (reviewshapes.UploadReadsAsBase), and in links alone only those, 17586
// (reviewshapes.PasteReadsOtherwiseInLinks) and the third case, each shape whose upload takes the
// fallback's last tier; and the tree is the tree an upload of the shape stores, but for those,
// which differ from it in links alone. For each shape main refuses that Parse reads, the tree
// reads back, or the shape is one of the 11 (reviewshapes.RefusedPasteReadsOtherwise: of the 50 of
// the pre-split commit and 2732, the architect's ruling of 2026-12-01,
// dispatch://INFRA-4848/comment/426ca89f-4776-407b-8bfb-b1ab4f8f4560, those main f9968659 still
// refuses). For every
// shape the repair changes links alone, and adds no link on a run R1's rule links whole, reading
// the room's text as the repair leaves it (EmailLinksInText, addedLinks): no address the browser
// editor would link itself once the person ends it. The same holds beside a heading with an
// `id`, an ordered list item labelled `1.` and a bullet item whose `spread` reads back otherwise
// (liveContext): the repair of the shape's blocks is the one it makes alone, and it reads back
// otherwise in no block where the room's tree did not (NewMisread). The log counts each class.
func TestTheLivePathStoresEveryReviewShapeAsTheRulingSays(t *testing.T) {
	const shown = 40
	began := time.Now()
	shapes := checkedReviewShapes(t)
	set := func(indexes []int) map[int]bool {
		out := make(map[int]bool, len(indexes))
		for _, index := range indexes {
			out[index] = true
		}
		return out
	}
	mainRefuses := set(reviewshapes.MainRefuses)
	uploadReadsAsBase := set(reviewshapes.UploadReadsAsBase)
	refusedReadsOtherwise := set(reviewshapes.RefusedPasteReadsOtherwise)
	if len(refusedReadsOtherwise) != 11 {
		t.Fatalf("reviewshapes.RefusedPasteReadsOtherwise names %d shapes, not 11", len(refusedReadsOtherwise))
	}
	for index := range refusedReadsOtherwise {
		if !mainRefuses[index] {
			t.Fatalf("reviewshapes.RefusedPasteReadsOtherwise names shape %d, which main stores", index)
		}
	}
	context := liveContext(t)
	failures := 0
	fail := func(format string, args ...any) {
		t.Helper()
		if failures++; failures <= shown {
			t.Errorf(format, args...)
		}
	}
	var repaired, added, unparsed, thirdCase int
	readsOtherwise := map[string][]int{}
	for index, shape := range shapes {
		doc, err := Parse(shape.Markdown)
		if err != nil {
			if !mainRefuses[index] {
				fail("shape %d: Parse refuses %q, which main stores: %v", index, shape.Markdown, err)
			}
			unparsed++
			continue
		}
		live, changed, err := FallBackEmailLinks(doc)
		if err != nil {
			fail("shape %d: the live repair of Parse(%q): %v", index, shape.Markdown, err)
			continue
		}
		if changed {
			repaired++
		}
		if !differsInLinksAlone(doc, live) {
			fail("shape %d: the live repair of Parse(%q) is %s, which differs from %s in more than its links", index, shape.Markdown, inlineSummaries(live), inlineSummaries(doc))
		}
		for _, link := range addedLinks(doc, live) {
			added++
			if link.whole || link.wholeInRoom {
				fail("shape %d: the live repair of %q adds a link to %s on %q (wholeInRoom=%t, whole=%t), a run R1's rule links whole in %s", index, shape.Markdown, link.href, inlineText(link.textblock.Children)[link.from:link.to], link.wholeInRoom, link.whole, inlineSummary(link.textblock))
			}
		}
		reading := liveReading(live)
		if reading != "" {
			readsOtherwise[reading] = append(readsOtherwise[reading], index)
		}
		if mainRefuses[index] {
			if reading != "" && !refusedReadsOtherwise[index] {
				fail("shape %d, which main refuses: the live repair of %q is %s, which reads back otherwise %s, and the shape is none of the 11", index, shape.Markdown, inlineSummaries(live), reading)
			}
			// 2732, the 51st, is bounded more narrowly (the architect's ruling of 2026-12-01,
			// dispatch://INFRA-4848/comment/426ca89f-4776-407b-8bfb-b1ab4f8f4560): its paste may read
			// back otherwise in its links alone, never in its text or marks.
			if index == 2732 && reading != "" && reading != "in links alone" {
				fail("shape 2732, which main refuses: the live repair of %q is %s, which reads back otherwise %s, where the ruling allows links alone", shape.Markdown, inlineSummaries(live), reading)
			}
		} else {
			uploaded, _, tier, err := parseWritten(shape.Markdown, nil)
			if err != nil {
				fail("shape %d: an upload of %q, which main stores, is refused: %v", index, shape.Markdown, err)
				continue
			}
			named := uploadReadsAsBase[index] || index == reviewshapes.PasteReadsOtherwiseInLinks || tier == baseStoredTier
			if tier == baseStoredTier {
				thirdCase++
			}
			switch {
			case reading == "in text or marks" && !uploadReadsAsBase[index]:
				fail("shape %d: the live repair of %q is %s, which reads back otherwise in text or marks, and the shape is none of reviewshapes.UploadReadsAsBase", index, shape.Markdown, inlineSummaries(live))
			case reading == "in links alone" && !named:
				fail("shape %d: the live repair of %q is %s, which reads back otherwise in links alone, and the shape is no named exception", index, shape.Markdown, inlineSummaries(live))
			}
			if !withoutBlockIDs(live).Equal(withoutBlockIDs(uploaded)) {
				if !named {
					fail("shape %d: the live repair of %q is %s, where an upload of it stores %s", index, shape.Markdown, inlineSummaries(live), inlineSummaries(uploaded))
				} else if !differsInLinksAlone(uploaded, live) {
					fail("shape %d: the live repair of %q is %s, which differs from the upload's %s in more than its links", index, shape.Markdown, inlineSummaries(live), inlineSummaries(uploaded))
				}
			}
		}
		within := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: append(slices.Clone(context.Children), doc.Children...)}
		liveWithin, _, err := FallBackEmailLinks(within)
		if err != nil {
			fail("shape %d: the live repair of %q beside the context: %v", index, shape.Markdown, err)
			continue
		}
		if misread, err := NewMisread(within, liveWithin); err != nil || misread != "" {
			fail("shape %d: the live repair of %q beside the context reads back otherwise where the room's tree did not: %q (%v)", index, shape.Markdown, misread, err)
		}
		shapeWithin := &Node{Type: live.Type, Children: liveWithin.Children[len(context.Children):]}
		if alone := (&Node{Type: live.Type, Children: live.Children}); !shapeWithin.EqualWithBlockIDs(alone) {
			fail("shape %d: the live repair of %q beside the context is %s, and alone %s", index, shape.Markdown, inlineSummaries(shapeWithin), inlineSummaries(alone))
		}
	}
	t.Logf("%d shapes: Parse refuses %d; the live repair changes %d and adds %d links on text with none; %d of those main stores take the last tier when uploaded; the repaired trees read back otherwise in text or marks for %v and in links alone for %v; in %v",
		len(shapes), unparsed, repaired, added, thirdCase, readsOtherwise["in text or marks"], readsOtherwise["in links alone"], time.Since(began))
	if failures > shown {
		t.Errorf("%d failures, the first %d shown", failures, shown)
	}
}
