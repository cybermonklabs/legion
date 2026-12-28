package pmdoc

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func TestReadDifferenceEmptyIffFingerprintsEqual(t *testing.T) {
	t.Parallel()
	type namedNode struct {
		name string
		node *Node
	}
	var written, read []namedNode
	for _, shape := range editCostCorpus(t) {
		doc := asWritten(shape.tree)
		for index, node := range active.Load().writtenChildren(doc) {
			written = append(written, namedNode{fmt.Sprintf("%s/%d", shape.name, index), node})
		}
		markdown, err := Render(shape.tree)
		if err != nil {
			t.Fatalf("render %s: %v", shape.name, err)
		}
		back, err := ParseRendering(markdown)
		if err == nil {
			for index, node := range back.Children {
				read = append(read, namedNode{fmt.Sprintf("read %s/%d", shape.name, index), node})
			}
		}
	}
	// These shapes distinguish raw values that JSON conflates: NaNs, signed zero, nil and
	// empty containers, scalar types, and a carried object's keys. Mark values instead use
	// sameCarriedValue, and strong/emphasis markers are deliberately not written.
	for index, value := range []any{
		nil, math.NaN(), math.Float64frombits(0x7ff8000000000001), math.Copysign(0, -1), float64(0),
		float64(1), int(1), true, "1", []float64(nil), []float64{}, []float64{math.NaN()},
		[]any(nil), []any{}, map[string]any(nil), map[string]any{},
		map[string]any{"x": math.NaN()}, map[string]any{"x": []float64(nil)}, map[string]any{"x": []float64{}},
	} {
		node := paragraphOf(textOf("value"))
		node.Attrs.carried = carriedAttrs{"value": value}
		written = append(written, namedNode{fmt.Sprintf("attribute %d", index), node})
		read = append(read, namedNode{fmt.Sprintf("attribute %d", index), cloneNode(node)})
	}
	for _, mark := range []Mark{
		{Type: "strong"}, {Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("__")}}},
		{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("_")}}},
		{Type: "link"}, {Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Title: Null[string]()}}},
		{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com")}}},
		{Type: "strong", Attrs: MarkAttrs{carried: carriedAttrs{"x": []string{"a"}}}},
		{Type: "strong", Attrs: MarkAttrs{carried: carriedAttrs{"x": []any{"a"}}}},
		{Type: "strong", Attrs: MarkAttrs{carried: carriedAttrs{"x": float32(1)}}},
		{Type: "strong", Attrs: MarkAttrs{carried: carriedAttrs{"x": float64(1)}}},
	} {
		node := paragraphOf(textOf("marked", mark))
		written = append(written, namedNode{"mark " + mark.Type, node})
		read = append(read, namedNode{"mark " + mark.Type, cloneNode(node)})
	}
	for _, shape := range []string{"- one\n- two\n", "| h |\n| :- |\n| b |\n", "A **bold** and *light* word.\n"} {
		doc := parsedTree(t, shape)
		for _, node := range doc.Children {
			for _, kind := range []string{"attribute", "empty", "mark", "break"} {
				changed := cloneNode(node)
				mutate(changed, kind, rand.New(rand.NewPCG(41, 7)), []string{"changed"})
				written = append(written, namedNode{kind + " " + node.Type, asWritten(changed)})
				read = append(read, namedNode{kind + " " + node.Type, cloneNode(changed)})
			}
		}
	}
	wh := make([]storedFingerprint, len(written))
	rh := make([]storedFingerprint, len(read))
	for index, node := range written {
		wh[index] = active.Load().fingerprint(node.node, true)
	}
	for index, node := range read {
		rh[index] = active.Load().fingerprint(node.node, false)
	}
	for i, want := range written {
		for j, got := range read {
			for _, aside := range []bool{false, true} {
				ignore := skip{}
				if aside {
					ignore = spreadAside
				}
				if same := active.Load().readDifference(want.node, got.node, ignore) == ""; same != wh[i].equal(rh[j], aside) {
					t.Fatalf("%s vs %s, aside=%v: readDifference empty=%v, fingerprints equal=%v", want.name, got.name, aside, same, wh[i].equal(rh[j], aside))
				}
			}
		}
	}
	t.Logf("checked %d written × %d read shapes under full and spread-aside equality", len(written), len(read))
}

func TestFingerprintAlignmentEqualsAlignChildren(t *testing.T) {
	t.Parallel()
	palette := []*Node{paragraphOf(textOf("a")), paragraphOf(textOf("b")), paragraphOf(textOf("a")), headingOf(1, "a")}
	for _, spread := range []bool{false, true} {
		list := parsedTree(t, "- a\n- b\n").Children[0]
		list.Attrs.Core = BulletListAttrs{Spread: Some(spread)}
		palette = append(palette, list)
	}
	rng := rand.New(rand.NewPCG(91, 17))
	zero, many, cross := 0, 0, 0
	for trial := range 600 {
		var written, back []*Node
		layout := newLayout(active.Load(), 32)
		layout.measuredBlocks, layout.emptyRootAttrs = true, true
		records := &blockRecords{}
		for index := range rng.IntN(24) + 1 {
			want := cloneNode(palette[rng.IntN(len(palette))])
			EnsureBlockIDs(want)
			written = append(written, want)
			count := rng.IntN(4)
			zero += boolInt(count == 0)
			many += boolInt(count >= 2)
			var nodes []*Node
			for range count {
				nodes = append(nodes, cloneNode(palette[rng.IntN(len(palette))]))
			}
			back = append(back, nodes...)
			record := blockRecord{flags: blockReadsBack}
			stored := active.Load().recordStored(want, nodes, &record)
			records.blocks = append(records.blocks, record)
			layout.ends = append(layout.ends, uint32(index+1))
			layout.flags = append(layout.flags, 0)
			records.appendStored(index, stored)
		}
		layout.records = heldRecords(records)
		wh, rh, _, _, _, readBlocks := layout.storedSequence()
		for _, aside := range []bool{false, true} {
			ignore := skip{}
			if aside {
				ignore = spreadAside
			}
			wantPairs, wantBad := active.Load().alignChildren("doc", written, back, ignore)
			gotPairs, gotBad := fingerprintAlignment(wh, rh, aside)
			var indexes []int
			for index := range wantBad {
				indexes = append(indexes, index)
			}
			slices.Sort(indexes)
			if !slices.Equal(wantPairs, gotPairs) || !slices.Equal(indexes, gotBad) {
				t.Fatalf("trial %d aside=%v: pairs %v vs %v; unpaired %v vs %v", trial, aside, gotPairs, wantPairs, gotBad, indexes)
			}
			if aside {
				for _, pair := range gotPairs {
					cross += boolInt(pair[0] != readBlocks[pair[1]])
				}
			}
		}
		// Unequal top-level counts use spread-aside aligned pairs for stale spreads.
		// Equal counts pair positionally, so use the direct inventory in that regime.
		if len(written) != len(back) {
			want := active.Load().spreadIDs(document(written...), document(back...))
			got := layout.storedSpreadIDs()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("trial %d: stale spread ids %v, want %v", trial, got, want)
			}
		}
	}
	if zero == 0 || many == 0 || cross == 0 {
		t.Fatalf("inventory missed zero=%d, multiple=%d, cross-pairs=%d", zero, many, cross)
	}
	t.Logf("covered zero-node blocks=%d, multiple-node blocks=%d, cross-pairs=%d", zero, many, cross)
}

func TestStoredVerdictFromBlocksMatchesRefuseMisreadStored(t *testing.T) {
	t.Parallel()
	causes := make(map[string]int)
	decided, excused := 0, 0
	check := func(t *testing.T, name string, before, after *Node, runs []BlockRun) {
		t.Helper()
		previous, offsets, from, err := RenderWithLayout(before)
		if err != nil {
			t.Fatalf("%s before render: %v", name, err)
		}
		markdown, _, now, err := RenderWithLayout(after)
		if err != nil {
			t.Fatalf("%s after render: %v", name, err)
		}
		measureLayout(t, previous, from, before)
		measureLayout(t, markdown, now, after)
		base, err := RefuseMisreadStored(before, previous, after, markdown)
		if err != nil {
			t.Fatalf("%s base: %v", name, err)
		}
		compare := func(label string, layout *Layout, sparseBefore, sparseAfter *Node) {
			verdict, cause := layout.StoredVerdictFromBlocks(from, sparseTree(sparseBefore), sparseTree(sparseAfter))
			if cause != "" {
				switch cause {
				case "unmeasured blocks", "doc attributes", "folded labels", "spans past budget", "refused block", "refusal candidate", "unaligned blocks":
					causes[cause]++
				default:
					t.Fatalf("%s %s: unauthorized guard %q", name, label, cause)
				}
				return
			}
			decided++
			excused += len(verdict.Excused)
			if verdict.Refusal != nil || verdict.Block != base.Block || base.Refusal != nil || !slices.Equal(verdict.Excused, base.Excused) {
				t.Fatalf("%s %s: verdict %+v differs from base %+v", name, label, verdict, base)
			}
		}
		compare("whole records", now, before, after)
		if len(runs) == 0 {
			return
		}
		spliced, _, next, ok, _, _ := from.AgentSplice(previous, offsets, runs, func(index int) (*Node, error) { return after.Children[index], nil })
		if !ok {
			return
		}
		if spliced != markdown || !sameLayout(t, next, now, markdown, after) {
			t.Fatalf("%s: splice records differ from fresh render", name)
		}
		compare("spliced records", next, before, after)
		// Keep only touched/moved/marker-flipped nodes filled, as an edit's sparse trees do.
		old := shallowCopy(before)
		current := shallowCopy(after)
		old.Children = slices.Clone(before.Children)
		current.Children = slices.Clone(after.Children)
		for i, block := range before.Children {
			for j, kept := range after.Children {
				if block == kept && (i == 0) == (j == 0) {
					stand := newStandIn(i, nodeSize(block))
					old.Children[i], current.Children[j] = stand, stand
				}
			}
		}
		compare("sparse records", next, old, current)
	}
	for _, shape := range editCostCorpus(t) {
		for _, change := range corpusWrites(t, shape.tree) {
			check(t, shape.name+" "+change.name, shape.tree, change.next, change.runs)
		}
	}
	stale := identified(parsedTree(t, "- Body.\n- two\n\nAfter.\n\nLast.\n"))
	item := stale.Children[0].Children[1]
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Spread = Some(true)
	item.Attrs.Core = core
	for _, change := range corpusWrites(t, stale) {
		check(t, "stale spread "+change.name, stale, change.next, change.runs)
	}
	// Changing a stale spread's read value still excuses an unchanged item through keptSpread.
	loose := cloneNode(stale)
	loose.Children[0].Children[0].Children = append(loose.Children[0].Children[0].Children, paragraphOf(textOf("another paragraph")))
	check(t, "kept spread", stale, loose, []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 2}})
	for _, row := range misreadVerdictRows(t) {
		// This inventory includes schema-invalid nesting used by another check. Rendering
		// refuses that tree before the stored-byte judgment can run.
		if err := row.before.Validate(); err != nil {
			continue
		}
		check(t, row.name, row.before, row.change.next, row.change.runs)
	}
	emptyTask := identified(parsedTree(t, "- [x] task\n\nAfter.\n"))
	emptyTask.Children[0].Children[0].Children[0].Children = nil
	check(t, "emptied task stale", emptyTask, documentAdding(emptyTask, paragraphOf(textOf("new"))), []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}})
	freshTask := identified(parsedTree(t, "- [x] task\n\nAfter.\n"))
	changedTask := cloneNode(freshTask)
	changedTask.Children[0].Children[0].Children[0].Children = nil
	check(t, "emptied task new", freshTask, changedTask, []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}})
	marker := identified(parsedTree(t, "Before.\n\n- a\n- b\n\nAfter.\n"))
	markerChange := newBlockChanger(marker, "changed", "marker flip").replace(parsedTree(t, "- intro\n").Children[0]).done()
	check(t, "marker flip", marker, markerChange.next, markerChange.runs)
	for _, source := range []string{
		"Text[^A] and [^a].\n\n[^A]: First.\n\n[^a]: Second.\n\nAfter.\n",
		"---\ntitle: value\n---\n\nAfter.\n",
	} {
		before := identified(parsedTree(t, source))
		check(t, "labels or verbatim", before, documentAdding(before, paragraphOf(textOf("new"))), nil)
	}
	root := identified(parsedTree(t, "Before.\n\nAfter.\n"))
	root.Attrs.carried = carriedAttrs{"extra": true}
	check(t, "doc attributes", root, documentAdding(root, paragraphOf(textOf("new"))), nil)
	// A multiline inline code span in a heading is written verbatim and changes the whole
	// alignment regime, even when it is far outside the resync window of a stale spread.
	far := cloneNode(stale)
	for index := range 20 {
		far.Children = append(far.Children, paragraphOf(textOf(fmt.Sprintf("gap %d", index))))
	}
	far.Children = append(far.Children, &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(float64(1))}}, Children: []*Node{textOf("line\nline", Mark{Type: "inlineCode"})}})
	EnsureBlockIDs(far)
	check(t, "far multiple-node regime", far, documentAdding(far, paragraphOf(textOf("new"))), nil)
	removed := shallowCopy(far)
	removed.Children = slices.Clone(far.Children[:len(far.Children)-1])
	check(t, "regime becomes aligned", far, removed, nil)
	// Documents made only of blocks whose bytes read as no node: where no block is written, the
	// rendering reads back as the one empty paragraph a parse gives a source with no block, which
	// the whole judgment refuses at the document's end; a paragraph holding a line feed is written
	// and reads back as nothing. Each is judged as it stands and as an edit of its first block
	// leaves it.
	lineFeed := func() *Node { return paragraphOf(textOf("\n")) }
	headed := parsedTree(t, "# A heading\n\nA paragraph.\n")
	for _, shape := range []struct {
		name   string
		blocks func() []*Node
	}{
		{"two empty paragraphs", func() []*Node { return []*Node{paragraphOf(), paragraphOf()} }},
		{"three empty paragraphs", func() []*Node { return []*Node{paragraphOf(), paragraphOf(), paragraphOf()} }},
		{"an empty paragraph and one holding a line feed", func() []*Node { return []*Node{paragraphOf(), lineFeed()} }},
		{"a paragraph holding a line feed and an empty paragraph", func() []*Node { return []*Node{lineFeed(), paragraphOf()} }},
		{"two paragraphs holding a line feed", func() []*Node { return []*Node{lineFeed(), lineFeed()} }},
		{"an empty paragraph, one holding a line feed and an empty paragraph", func() []*Node { return []*Node{paragraphOf(), lineFeed(), paragraphOf()} }},
		{"a paragraph holding a line feed alone", func() []*Node { return []*Node{lineFeed()} }},
		{"a paragraph holding a line feed, a heading and a paragraph", func() []*Node {
			return append([]*Node{lineFeed()}, cloneNode(headed.Children[0]), cloneNode(headed.Children[1]))
		}},
	} {
		doc := identified(document(shape.blocks()...))
		check(t, "no-node blocks "+shape.name, doc, doc, nil)
		measured := renderingOf(t, doc)
		totals, recorded := measured.layout.DocumentTotals()
		if !recorded {
			t.Fatalf("%s: the measured layout holds no totals", shape.name)
		}
		if totals.Reads == 0 {
			_, copy := totalsCopy(t, shape.name, doc, totals, blockChange{})
			if _, cause := copy.StoredVerdictFromBlocks(copy, WholeDocument(doc), WholeDocument(doc)); cause != "unaligned blocks" {
				t.Fatalf("%s: the totals count no read node, and the stored verdict answers %q; want the whole alignment", shape.name, cause)
			}
		}
		worded := identified(document(append([]*Node{paragraphOf(textOf("Words."))}, shape.blocks()[1:]...)...))
		emptied := newBlockChanger(worded, "changed", "first block emptied").replace(shape.blocks()[0]).done()
		check(t, "no-node blocks "+shape.name+", first block made so", worded, emptied.next, emptied.runs)
		filled := newBlockChanger(doc, "changed", "first block worded").replace(paragraphOf(textOf("Words."))).done()
		check(t, "no-node blocks "+shape.name+", first block worded", doc, filled.next, filled.runs)
	}
	if decided == 0 || excused == 0 {
		t.Fatalf("no decided judgments or stale differences: decided=%d excused=%d", decided, excused)
	}
	t.Logf("decided=%d excused=%d guard causes=%v", decided, excused, causes)
}

func TestStoredReadbackZeroNodeInventory(t *testing.T) {
	t.Parallel()
	checked, empty, refused, verbatim := 0, 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		markdown, _, layout, err := RenderWithLayout(shape.tree)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, markdown, layout, shape.tree)
		written := asWritten(shape.tree)
		for index, block := range written.Children {
			own := layout.blockMarkdown(markdown, index)
			if own == "" {
				empty++
				continue
			}
			if VerbatimTextCause(block, index == 0) != "" {
				verbatim++
				continue
			}
			nodes, measure := active.Load().readRenderingBlock(own, index == 0, blockStandIns(own, layout.footnoteKeys()))
			if measure.read != nil {
				refused++
				continue
			}
			checked++
			if len(nodes) == 0 {
				t.Fatalf("%s/%d: schema-valid nonempty %s reads as zero nodes", shape.name, index, block.Type)
			}
		}
	}
	if checked == 0 {
		t.Fatal("inventory checked no nonempty block")
	}
	t.Logf("checked=%d empty=%d refused=%d verbatim=%d", checked, empty, refused, verbatim)
}
