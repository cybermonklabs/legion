package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

type spliceTally struct {
	mu                         sync.Mutex
	documents, trials, spliced int
	textTrials, textSpliced    int
	byKind                     map[string][2]int
}

func newSpliceTally() *spliceTally { return &spliceTally{byKind: map[string][2]int{}} }

func (tally *spliceTally) count(kind string, text, spliced bool) {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	tally.trials++
	counts := tally.byKind[kind]
	counts[0]++
	if spliced {
		tally.spliced++
		counts[1]++
	}
	tally.byKind[kind] = counts
	if text {
		tally.textTrials++
		if spliced {
			tally.textSpliced++
		}
	}
}

func (tally *spliceTally) countDocument() {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	tally.documents++
}

func (tally *spliceTally) log(t *testing.T, name string) {
	t.Helper()
	kinds := make([]string, 0, len(tally.byKind))
	for kind := range tally.byKind {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	var each strings.Builder
	for _, kind := range kinds {
		counts := tally.byKind[kind]
		fmt.Fprintf(&each, " %s %d/%d;", kind, counts[1], counts[0])
	}
	t.Logf("%s: %d documents, %d trials, splice ok %d (%.1f%%); paragraph/heading/list text edits ok %d/%d (%.1f%%); by edit:%s",
		name, tally.documents, tally.trials, tally.spliced, percent(tally.spliced, tally.trials),
		tally.textSpliced, tally.textTrials, percent(tally.textSpliced, tally.textTrials), each.String())
}

func percent(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

func blocksOf(doc *Node) func(index int) (*Node, error) {
	return func(index int) (*Node, error) { return doc.Children[index], nil }
}

func assertSpliceIsWhole(t *testing.T, name, markdown string, offsets []BlockOffset, layout *Layout, doc, next *Node, runs []BlockRun) bool {
	t.Helper()
	before, offsetsBefore := cloneLayout(layout), slices.Clone(offsets)
	got, gotOffsets, gotLayout, ok := layout.Splice(markdown, offsets, runs, blocksOf(next), nil)
	byRows, byRowsOffsets, byRowsLayout, byRowsOK := layout.Splice(markdown, offsets, runs, blocksOf(next), blocksOf(doc))
	if byRowsOK != ok || byRows != got || !reflect.DeepEqual(byRowsOffsets, gotOffsets) || !reflect.DeepEqual(byRowsLayout, gotLayout) {
		t.Errorf("%s: Splice of %v given the blocks as they were answers %q, %+v, %+v, %v; without them %q, %+v, %+v, %v",
			name, runs, byRows, byRowsOffsets, byRowsLayout, byRowsOK, got, gotOffsets, gotLayout, ok)
	}
	if !reflect.DeepEqual(layout, before) {
		t.Fatalf("%s: Splice modified the layout it was called on", name)
	}
	if !reflect.DeepEqual(offsets, offsetsBefore) {
		t.Fatalf("%s: Splice modified the offsets it was called with", name)
	}
	if !ok {
		return false
	}
	want, wantOffsets, wantLayout, err := RenderWithLayout(next)
	if err != nil {
		t.Errorf("%s: Splice of %v answered, but the whole render fails: %v", name, runs, err)
		return true
	}
	if got != want {
		at := 0
		for at < len(got) && at < len(want) && got[at] == want[at] {
			at++
		}
		t.Errorf("%s: Splice of %v differs from the whole render at byte %d:\n splice: %q\n  whole: %q",
			name, runs, at, excerpt(got, at), excerpt(want, at))
		return true
	}
	if !reflect.DeepEqual(gotLayout, wantLayout) || layoutSize(gotLayout) != layoutSize(wantLayout) {
		t.Errorf("%s: Splice of %v answered layout %+v (%d bytes), the whole render records %+v (%d bytes)",
			name, runs, gotLayout, layoutSize(gotLayout), wantLayout, layoutSize(wantLayout))
	}
	if !reflect.DeepEqual(gotOffsets, wantOffsets) {
		t.Errorf("%s: Splice of %v answered block offsets %+v, the whole render answers %+v", name, runs, gotOffsets, wantOffsets)
	}
	return true
}

func changedRuns(blocks int, touched []int) []BlockRun {
	var runs []BlockRun
	kept := 0
	for _, index := range touched {
		if index > kept {
			runs = AppendBlockRun(runs, BlockKept, index-kept)
		}
		runs = AppendBlockRun(runs, BlockChanged, 1)
		kept = index + 1
	}
	if blocks > kept {
		runs = AppendBlockRun(runs, BlockKept, blocks-kept)
	}
	return runs
}

func excerpt(text string, at int) string {
	return text[max(0, at-60):min(len(text), at+60)]
}

func cloneLayout(layout *Layout) *Layout {
	if layout == nil {
		return nil
	}
	clone := *layout
	clone.ends = slices.Clone(layout.ends)
	clone.flags = slices.Clone(layout.flags)
	if layout.census != nil {
		census := slices.Clone(*layout.census)
		clone.census = &census
	}
	clone.charges = slices.Clone(layout.charges)
	clone.labels = slices.Clone(layout.labels)
	for index := range clone.labels {
		clone.labels[index].labels = slices.Clone(clone.labels[index].labels)
	}
	return &clone
}

func replaceBlocks(doc *Node, with map[int]*Node) *Node {
	children := slices.Clone(doc.Children)
	for index, block := range with {
		children[index] = block
	}
	return &Node{Type: "doc", Attrs: doc.Attrs, Children: children}
}

var mutationKinds = []string{"insert", "delete", "empty", "mark", "attribute", "anchor", "break"}

var insertions = []string{
	"*", "_", "[", "]", "#", "|", "`", "<", ">", "!", "\\", "~", "-", "+", "=", ":", "(", ")", "&", "@",
	"---", "[^x]", "[^fn-1]", "**", "__", "~~", "- ", "1. ", "> ", ":::", "```", "[ ] ", "&amp;",
	"www.example.com", "https://example.com/a", "<div>", " ", "word", "x", "\n", "# ", "| a |",
}

func insertionsFor(doc *Node) []string {
	texts := slices.Clone(insertions)
	for _, definition := range collect(doc, func(n *Node) bool { return n.Type == "footnote_definition" }) {
		if label, ok := attrsOf[FootnoteAttrs](definition.Attrs.Core).Label.Get(); ok {
			texts = append(texts, "[^"+label+"]", "[^"+strings.ToUpper(label)+"]")
		}
	}
	return texts
}

func mutate(block *Node, kind string, rng *rand.Rand, texts []string) {
	switch kind {
	case "insert":
		textblocks := collect(block, func(n *Node) bool {
			return n.Type == "paragraph" || n.Type == "heading" || n.Type == "code_block"
		})
		if len(textblocks) == 0 {
			return
		}
		textblock := textblocks[rng.IntN(len(textblocks))]
		insertion := texts[rng.IntN(len(texts))]
		var runs []*Node
		for _, child := range textblock.Children {
			if child.Type == "text" {
				runs = append(runs, child)
			}
		}
		if len(runs) == 0 {
			textblock.Children = append(textblock.Children, &Node{Type: "text", Text: insertion})
			return
		}
		text := runs[rng.IntN(len(runs))]
		at := runeBoundary(text.Text, rng)
		text.Text = text.Text[:at] + insertion + text.Text[at:]
	case "delete":
		parents := collect(block, func(n *Node) bool {
			for _, child := range n.Children {
				if child.Type == "text" {
					return true
				}
			}
			return false
		})
		if len(parents) == 0 {
			return
		}
		parent := parents[rng.IntN(len(parents))]
		var at []int
		for index, child := range parent.Children {
			if child.Type == "text" {
				at = append(at, index)
			}
		}
		index := at[rng.IntN(len(at))]
		text := parent.Children[index]
		runes := []rune(text.Text)
		from := rng.IntN(len(runes) + 1)
		to := min(len(runes), from+1+rng.IntN(5))
		text.Text = string(runes[:from]) + string(runes[to:])
		if text.Text == "" {
			parent.Children = slices.Delete(parent.Children, index, index+1)
		}
	case "empty":
		paragraphs := collect(block, func(n *Node) bool { return n.Type == "paragraph" })
		if len(paragraphs) == 0 {
			return
		}
		paragraph := paragraphs[0]
		if rng.IntN(2) == 0 {
			paragraph = paragraphs[rng.IntN(len(paragraphs))]
		}
		if len(paragraph.Children) > 0 {
			paragraph.Children = nil
		} else {
			paragraph.Children = []*Node{{Type: "text", Text: texts[rng.IntN(len(texts))] + "text"}}
		}
	case "mark", "anchor":
		text := randomInlineText(block, rng)
		if text == nil {
			return
		}
		var mark Mark
		if kind == "anchor" {
			mark = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(fmt.Sprintf("comment-%d", rng.IntN(1000)))}}}
		} else {
			mark = []Mark{
				{Type: "strong"}, {Type: "emphasis"}, {Type: "strike_through"}, {Type: "inlineCode"},
				{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/x"), Title: Null[string]()}}},
			}[rng.IntN(5)]
		}
		toggleMarkOnPart(text, mark, rng)
	case "attribute":
		changeAttribute(block, rng, texts)
	case "break":
		textblocks := collect(block, func(n *Node) bool { return n.Type == "paragraph" || n.Type == "heading" })
		if len(textblocks) == 0 {
			return
		}
		textblock := textblocks[rng.IntN(len(textblocks))]
		at := rng.IntN(len(textblock.Children) + 1)
		textblock.Children = slices.Insert(textblock.Children, at, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(rng.IntN(2) == 0)}}})
	}
}

func collect(root *Node, keep func(*Node) bool) []*Node {
	var found []*Node
	Walk(root, func(n *Node) bool {
		if keep(n) {
			found = append(found, n)
		}
		return true
	})
	return found
}

func runeBoundary(text string, rng *rand.Rand) int {
	var boundaries []int
	for at := range text {
		boundaries = append(boundaries, at)
	}
	boundaries = append(boundaries, len(text))
	return boundaries[rng.IntN(len(boundaries))]
}

func randomInlineText(block *Node, rng *rand.Rand) *[]*Node {
	textblocks := collect(block, func(n *Node) bool {
		if n.Type != "paragraph" && n.Type != "heading" {
			return false
		}
		for _, child := range n.Children {
			if child.Type == "text" && child.Text != "" {
				return true
			}
		}
		return false
	})
	if len(textblocks) == 0 {
		return nil
	}
	return &textblocks[rng.IntN(len(textblocks))].Children
}

func toggleMarkOnPart(children *[]*Node, mark Mark, rng *rand.Rand) {
	var texts []int
	for index, child := range *children {
		if child.Type == "text" && child.Text != "" {
			texts = append(texts, index)
		}
	}
	index := texts[rng.IntN(len(texts))]
	text := (*children)[index]
	for position, held := range text.Marks {
		if held.Type == mark.Type {
			text.Marks = slices.Delete(slices.Clone(text.Marks), position, position+1)
			return
		}
	}
	runes := []rune(text.Text)
	from := rng.IntN(len(runes))
	to := from + 1 + rng.IntN(len(runes)-from)
	marked := slices.Clone(text.Marks)
	marked = append(marked, mark)
	sortMarks(marked)
	parts := []*Node{}
	if from > 0 {
		parts = append(parts, &Node{Type: "text", Text: string(runes[:from]), Marks: text.Marks})
	}
	parts = append(parts, &Node{Type: "text", Text: string(runes[from:to]), Marks: marked})
	if to < len(runes) {
		parts = append(parts, &Node{Type: "text", Text: string(runes[to:]), Marks: text.Marks})
	}
	*children = slices.Concat((*children)[:index], parts, (*children)[index+1:])
}

func changeAttribute(block *Node, rng *rand.Rand, texts []string) {
	nodes := collect(block, func(n *Node) bool {
		switch n.Type {
		case "heading", "code_block", "ordered_list", "list_item", "table_cell", "table_header", "callout", "ask", "bullet_list":
			return true
		}
		return false
	})
	if len(nodes) == 0 {
		return
	}
	node := nodes[rng.IntN(len(nodes))]
	switch node.Type {
	case "heading":
		core := attrsOf[HeadingAttrs](node.Attrs.Core)
		core.Level = Some(float64(1 + rng.IntN(6)))
		node.Attrs.Core = core
	case "code_block":
		node.Attrs.Core = CodeBlockAttrs{Language: []Attr[string]{Null[string](), Some("go"), Some(""), Some("a`b")}[rng.IntN(4)]}
	case "ordered_list":
		core := attrsOf[OrderedListAttrs](node.Attrs.Core)
		core.Order = Some(float64(rng.IntN(12)))
		node.Attrs.Core = core
	case "bullet_list":
		setListSpread(node, Some(rng.IntN(2) == 0))
	case "list_item":
		if rng.IntN(2) == 0 {
			core := attrsOf[ListItemAttrs](node.Attrs.Core)
			core.Checked = []Attr[bool]{Null[bool](), Some(true), Some(false)}[rng.IntN(3)]
			node.Attrs.Core = core
		} else {
			setListSpread(node, Some(rng.IntN(2) == 0))
		}
	case "table_cell", "table_header":
		core := attrsOf[TableCellAttrs](node.Attrs.Core)
		if rng.IntN(2) == 0 {
			core.Alignment = []Attr[string]{Null[string](), Some("left"), Some("center"), Some("right")}[rng.IntN(4)]
		} else {
			core.Colspan = Some(float64(1 + rng.IntN(3)))
		}
		node.Attrs.Core = core
	case "callout":
		node.Attrs = cloneAttrs(node.Attrs)
		node.Attrs.Block["title"] = texts[rng.IntN(len(texts))] + " title"
	case "ask":
		node.Attrs.BlockID = Some(fmt.Sprintf("ask-changed-%d", rng.IntN(1000)))
	}
}

func isTextEdit(kind string, block *Node) bool {
	return (kind == "insert" || kind == "delete") && (block.Type == "paragraph" || block.Type == "heading" || isList(block))
}

func spliceDifferential(t *testing.T, name string, doc *Node, perBlock, rounds int, seed uint64, tally *spliceTally) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		return
	}
	tally.countDocument()
	rng := rand.New(rand.NewPCG(seed, uint64(len(markdown))))
	texts := insertionsFor(doc)
	for index, block := range doc.Children {
		for trial := range perBlock {
			kind := mutationKinds[(index+trial)%len(mutationKinds)]
			changed := cloneNode(block)
			mutate(changed, kind, rng, texts)
			next := replaceBlocks(doc, map[int]*Node{index: changed})
			ok := assertSpliceIsWhole(t, fmt.Sprintf("%s block %d %s #%d", name, index, kind, trial), markdown, offsets, layout, doc, next, changedRuns(len(doc.Children), []int{index}))
			tally.count(kind, isTextEdit(kind, block), ok)
		}
	}
	for round := range rounds {
		changes := map[int]*Node{}
		for range 1 + rng.IntN(4) {
			index := rng.IntN(len(doc.Children))
			changed := cloneNode(doc.Children[index])
			mutate(changed, mutationKinds[rng.IntN(len(mutationKinds))], rng, texts)
			changes[index] = changed
		}
		touched := slices.Sorted(maps.Keys(changes))
		ok := assertSpliceIsWhole(t, fmt.Sprintf("%s round %d", name, round), markdown, offsets, layout, doc, replaceBlocks(doc, changes), changedRuns(len(doc.Children), touched))
		tally.count("several", false, ok)
	}
}

func TestIncrementalRenderMatchesTheWholeRenderOnTheFixtures(t *testing.T) {
	t.Parallel()
	tally := newSpliceTally()
	perBlock, rounds := 21, 30
	if testing.Short() {
		perBlock, rounds = 7, 10
	}
	t.Run("documents", func(t *testing.T) {
		for index, fx := range loadFixtures(t) {
			name := "fixture " + fx.Name
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				doc, err := FromJSON(fx.PMJSON)
				if err != nil {
					t.Fatal(err)
				}
				spliceDifferential(t, name, doc, perBlock, rounds, uint64(index), tally)
			})
		}
		paths, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("corpus: %d files, %v", len(paths), err)
		}
		for index, path := range paths {
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(string(source))
			if err != nil {
				continue
			}
			name := "corpus " + filepath.Base(path)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				spliceDifferential(t, name, doc, perBlock, rounds, uint64(1000+index), tally)
			})
		}
	})
	tally.log(t, "testdata")
	assertMostTextEditsSplice(t, tally)
}

func assertMostTextEditsSplice(t *testing.T, tally *spliceTally) {
	t.Helper()
	if tally.textTrials == 0 || percent(tally.textSpliced, tally.textTrials) < 80 {
		t.Errorf("paragraph, heading and list text edits spliced %d of %d, want at least 80%%", tally.textSpliced, tally.textTrials)
	}
}

func generatedDocument(t *testing.T, minBytes int) *Node {
	t.Helper()
	var source strings.Builder
	words := strings.Fields("the observer renders one block per keystroke and splices it into the markdown it keeps " +
		"whenever the guards hold which they do for most edits people make while typing in a document")
	sentence := func(section, length int) string {
		var text strings.Builder
		for index := range length {
			if index > 0 {
				text.WriteByte(' ')
			}
			text.WriteString(words[(section*7+index)%len(words)])
		}
		return text.String()
	}
	for section := 0; source.Len() < minBytes; section++ {
		fmt.Fprintf(&source, "# Section %d with *emphasis* and `code`\n\n", section)
		fmt.Fprintf(&source, "%s, **%s**, _%s_, ~~%s~~, a [link](https://example.com/%d \"title\"), www.example.com/%d, a reference[^fn-%d], <span>html</span>, and %s.\n\n",
			sentence(section, 260), sentence(section+1, 6), sentence(section+2, 5), sentence(section+3, 4), section, section, section, sentence(section+4, 200))
		fmt.Fprintf(&source, "- %s\n  - %s\n    1. %s\n    2. %s\n- [ ] %s\n- [x] %s\n", sentence(section, 40), sentence(section+1, 30), sentence(section+2, 25), sentence(section+3, 25), sentence(section+4, 20), sentence(section+5, 20))
		for item := range 6 {
			fmt.Fprintf(&source, "- %s\n", sentence(section+item, 25))
		}
		fmt.Fprintf(&source, "\n* %s\n* %s\n* %s\n\n", sentence(section+6, 40), sentence(section+7, 40), sentence(section+8, 40))
		fmt.Fprintf(&source, "%d. %s\n%d. %s\n   - %s\n   - %s\n%d. %s\n\n", section+1, sentence(section, 40), section+2, sentence(section+1, 40), sentence(section+2, 20), sentence(section+3, 20), section+3, sentence(section+4, 40))
		source.WriteString("| Name | Value | Note |\n| --- | :---: | ---: |\n")
		for row := range 16 {
			fmt.Fprintf(&source, "| %s | %d | %s |\n", sentence(section+row, 3), row, sentence(section+row+1, 8))
		}
		source.WriteString("\n")
		fmt.Fprintf(&source, "> %s\n>\n> - %s\n> - %s\n\n", sentence(section, 100), sentence(section+1, 20), sentence(section+2, 20))
		fmt.Fprintf(&source, "```go\nfunc section%d() string {\n", section)
		for line := range 12 {
			fmt.Fprintf(&source, "\tvalue%d := %q\n", line, sentence(section+line, 8))
		}
		source.WriteString("\treturn value0\n}\n```\n\n")
		fmt.Fprintf(&source, ":::callout{#callout-%d kind=\"note\" title=\"Note %d\"}\n%s\n\n%s\n:::\n\n", section, section, sentence(section, 80), sentence(section+1, 60))
		fmt.Fprintf(&source, ":::ask{#ask-%d urgency=\"high\" multiple=\"false\" state=\"open\"}\n%s?\n\n- REST: %s\n- gRPC: %s\n:::\n\n", section, sentence(section, 30), sentence(section+1, 20), sentence(section+2, 20))
		if section%3 == 1 {
			source.WriteString("---\n\n")
		}
		fmt.Fprintf(&source, "## Details %d\n\n%s.\n\n", section, sentence(section+5, 200))
		fmt.Fprintf(&source, "[^fn-%d]: %s.\n\n", section, sentence(section+6, 30))
	}
	doc, err := Parse(source.String())
	if err != nil {
		t.Fatalf("parse the generated document: %v", err)
	}
	tables := 0
	for _, block := range doc.Children {
		if block.Type != "table" {
			continue
		}
		if tables%4 == 0 {
			wide, tall := block.Children[1].Children[0], block.Children[2].Children[1]
			wideCore, tallCore := attrsOf[TableCellAttrs](wide.Attrs.Core), attrsOf[TableCellAttrs](tall.Attrs.Core)
			wideCore.Colspan, tallCore.Rowspan = Some(2.0), Some(3.0)
			wide.Attrs.Core, tall.Attrs.Core = wideCore, tallCore
		}
		tables++
	}
	return doc
}

func TestIncrementalRenderMatchesTheWholeRenderOnALargeDocument(t *testing.T) {
	t.Parallel()
	doc := generatedDocument(t, 400<<10)
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(markdown) < 390_000 || !layout.incremental {
		t.Fatalf("generated document: %d bytes, incremental %v", len(markdown), layout.incremental)
	}
	kinds := map[string]bool{}
	Walk(doc, func(node *Node) bool {
		kinds[node.Type] = true
		return true
	})
	for _, kind := range []string{"heading", "paragraph", "bullet_list", "ordered_list", "table", "blockquote", "code_block", "callout", "ask", "hr", "footnote_definition", "footnote_reference"} {
		if !kinds[kind] {
			t.Fatalf("generated document holds no %s", kind)
		}
	}
	started := time.Now()
	tally := newSpliceTally()
	stride, rounds := 1, 20
	if testing.Short() {
		stride, rounds = 16, 4
	}
	rng := rand.New(rand.NewPCG(644, 390))
	texts := insertionsFor(doc)
	t.Run("trials", func(t *testing.T) {
		for index := 0; index < len(doc.Children); index += stride {
			block := doc.Children[index]
			kind := mutationKinds[rng.IntN(len(mutationKinds))]
			changed := cloneNode(block)
			mutate(changed, kind, rng, texts)
			name := fmt.Sprintf("large block %d %s", index, kind)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				next := replaceBlocks(doc, map[int]*Node{index: changed})
				ok := assertSpliceIsWhole(t, name, markdown, offsets, layout, doc, next, changedRuns(len(doc.Children), []int{index}))
				tally.count(kind, isTextEdit(kind, block), ok)
			})
		}
		for round := range rounds {
			changes := map[int]*Node{}
			for range 2 + rng.IntN(6) {
				index := rng.IntN(len(doc.Children))
				changed := cloneNode(doc.Children[index])
				mutate(changed, []string{"insert", "delete"}[rng.IntN(2)], rng, texts)
				changes[index] = changed
			}
			name := fmt.Sprintf("large round %d", round)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				touched := slices.Sorted(maps.Keys(changes))
				ok := assertSpliceIsWhole(t, name, markdown, offsets, layout, doc, replaceBlocks(doc, changes), changedRuns(len(doc.Children), touched))
				tally.count("several", false, ok)
			})
		}
	})
	tally.countDocument()
	tally.log(t, fmt.Sprintf("large document (%d bytes, %d top-level blocks, layout %d bytes, %s)", len(markdown), len(layout.ends), layoutSize(layout), time.Since(started).Round(time.Millisecond)))
	assertMostTextEditsSplice(t, tally)
}

func TestIncrementalRenderCorpus(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("DISPATCH_RENDER_CORPUS")
	if dir == "" {
		t.Skip("DISPATCH_RENDER_CORPUS is unset")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("DISPATCH_RENDER_CORPUS %s: %d .md files, %v", dir, len(paths), err)
	}
	tally := newSpliceTally()
	unparsed := 0
	for index, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := Parse(string(source))
		if err != nil {
			unparsed++
			t.Logf("%s: Parse: %v", filepath.Base(path), err)
			continue
		}
		spliceDifferential(t, filepath.Base(path), doc, 1, 10, uint64(index), tally)
	}
	t.Logf("%d files, %d not parsed", len(paths), unparsed)
	tally.log(t, "DISPATCH_RENDER_CORPUS")
	assertMostTextEditsSplice(t, tally)
}

func TestIncrementalRenderReadsBlocksAsTheWholeRead(t *testing.T) {
	t.Parallel()
	spliced := 0
	for _, fx := range loadFixtures(t) {
		doc := crdt.New()
		if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
			t.Fatalf("%s: apply update: %v", fx.Name, err)
		}
		fragment := doc.GetXmlFragment("prosemirror")
		whole, err := ReadForRendering(fragment)
		if err != nil {
			t.Fatalf("%s: %v", fx.Name, err)
		}
		children := fragment.Children()
		read := func(index int) (*Node, error) {
			element, ok := children[index].(*crdt.YXmlElement)
			if !ok {
				return nil, fmt.Errorf("top-level child %d is %T", index, children[index])
			}
			return ReadBlockForRendering(element)
		}
		for index := range children {
			block, err := read(index)
			if err != nil {
				t.Fatalf("%s block %d: %v", fx.Name, index, err)
			}
			if !block.EqualWithBlockIDs(whole.Children[index]) {
				t.Fatalf("%s block %d: ReadBlockForRendering differs from ReadForRendering", fx.Name, index)
			}
		}
		markdown, offsets, layout, err := RenderWithLayout(whole)
		if err != nil {
			continue
		}
		got, gotOffsets, gotLayout, ok := layout.Splice(markdown, offsets, []BlockRun{{Edit: BlockChanged, Blocks: len(children)}}, read, nil)
		if !ok {
			continue
		}
		spliced++
		if got != markdown || !reflect.DeepEqual(gotLayout, layout) || !reflect.DeepEqual(gotOffsets, offsets) {
			t.Errorf("%s: splicing every block unchanged answers %q, layout %+v, offsets %+v; want %q, layout %+v, offsets %+v",
				fx.Name, got, gotLayout, gotOffsets, markdown, layout, offsets)
		}
	}
	if spliced == 0 {
		t.Fatal("no fixture spliced")
	}
	t.Logf("%d fixtures spliced every block", spliced)
}

func paragraph(text string) *Node {
	if text == "" {
		return &Node{Type: "paragraph"}
	}
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
}

func bulletList(spread bool, items ...*Node) *Node {
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(spread)}}, Children: items}
}

func listItem(spread bool, children ...*Node) *Node {
	return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(spread)}}, Children: children}
}

func taskItem(checked any, children ...*Node) *Node {
	state := Null[bool]()
	if value, ok := checked.(bool); ok {
		state = Some(value)
	}
	return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: state, Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
}

func footnoteDefinition(label string, children ...*Node) *Node {
	return &Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}, Children: children}
}

func spliceCase(t *testing.T, name string, doc *Node, changes map[int]*Node, want bool) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	touched := slices.Sorted(maps.Keys(changes))
	if got := assertSpliceIsWhole(t, name, markdown, offsets, layout, doc, replaceBlocks(doc, changes), changedRuns(len(doc.Children), touched)); got != want {
		t.Errorf("%s: Splice answered %v, want %v", name, got, want)
	}
}

func TestIncrementalRenderGuards(t *testing.T) {
	t.Parallel()
	reference := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "See "}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	t.Run("G4 a footnote definition in the block", func(t *testing.T) {
		doc := &Node{Type: "doc", Children: []*Node{paragraph("[^b] stays text"), reference, footnoteDefinition("a", paragraph("Note."))}}
		spliceCase(t, "relabel", doc, map[int]*Node{2: footnoteDefinition("b", paragraph("Note."))}, false)
		spliceCase(t, "definition text", doc, map[int]*Node{2: footnoteDefinition("a", paragraph("Note, longer."))}, true)
		spliceCase(t, "definition into a paragraph's place", doc, map[int]*Node{0: &Node{Type: "blockquote", Children: []*Node{footnoteDefinition("b", paragraph("x"))}}}, false)
		spliceCase(t, "the reference's paragraph", doc, map[int]*Node{1: &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "See [^a] and "}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}}, true)
	})
	t.Run("G3 a rule first", func(t *testing.T) {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "hr"}, paragraph("text"), bulletList(false, listItem(false, paragraph("item")))}}
		spliceCase(t, "after a first rule", doc, map[int]*Node{1: paragraph("text, more")}, false)
		doc = &Node{Type: "doc", Children: []*Node{paragraph("first"), paragraph("text"), bulletList(false, listItem(false, paragraph("item")))}}
		spliceCase(t, "a rule becoming first", doc, map[int]*Node{0: {Type: "hr"}}, false)
		spliceCase(t, "a rule after the first block", doc, map[int]*Node{1: {Type: "hr"}}, true)
	})
	t.Run("G5 an empty paragraph between two lists", func(t *testing.T) {
		doc := &Node{Type: "doc", Children: []*Node{
			bulletList(false, listItem(false, paragraph("one"))), paragraph(""), bulletList(false, listItem(false, paragraph("two"))),
		}}
		markdown, _, _, err := RenderWithLayout(doc)
		if err != nil || !strings.Contains(markdown, "* two") {
			t.Fatalf("the second list should take the other marker: %q, %v", markdown, err)
		}
		spliceCase(t, "the empty paragraph written", doc, map[int]*Node{1: paragraph("between")}, true)
		spliceCase(t, "text in the second list", doc, map[int]*Node{2: bulletList(false, listItem(false, paragraph("two, more")))}, true)
		spliceCase(t, "text in the first list", doc, map[int]*Node{0: bulletList(false, listItem(false, paragraph("one"), bulletList(false, listItem(false, paragraph("nested")))))}, true)
		spliceCase(t, "a list becoming another kind", doc, map[int]*Node{2: {Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("two"))}}}, true)
		spliceCase(t, "a written paragraph emptied", &Node{Type: "doc", Children: []*Node{
			bulletList(false, listItem(false, paragraph("one"))), paragraph("between"), bulletList(false, listItem(false, paragraph("two"))),
		}}, map[int]*Node{1: paragraph("")}, true)
	})
	t.Run("G6 the span budget", func(t *testing.T) {
		row := func(kind string, cells ...*Node) *Node { return &Node{Type: kind, Children: cells} }
		cell := func(kind, text string, colspan, rowspan int) *Node {
			return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(colspan)), Colwidth: Null[[]float64](), Rowspan: Some(float64(rowspan))}}, Children: []*Node{paragraph(text)}}
		}
		table := func(colspan, rowspan, rows int) *Node {
			children := []*Node{row("table_header_row", cell("table_header", "h", 1, 1))}
			children = append(children, row("table_row", cell("table_cell", "spans", colspan, rowspan)))
			for range rows - 1 {
				children = append(children, row("table_row", cell("table_cell", "c", 1, 1)))
			}
			return &Node{Type: "table", Children: children}
		}
		exhausted := &Node{Type: "doc", Children: []*Node{table(1000, 120, 120), paragraph("text")}}
		spliceCase(t, "a render that spent the budget", exhausted, map[int]*Node{1: paragraph("text, more")}, false)
		nearly := &Node{Type: "doc", Children: []*Node{table(1000, 99, 99), paragraph("text"), table(1, 1, 3)}}
		spliceCase(t, "spans past what is left", nearly, map[int]*Node{2: table(1000, 3, 3)}, false)
		spliceCase(t, "spans within what is left", nearly, map[int]*Node{2: table(2, 2, 3)}, true)
		spliceCase(t, "a block that charged spans", nearly, map[int]*Node{0: table(1000, 99, 99)}, true)
		spliceCase(t, "beside a block that charged spans", nearly, map[int]*Node{1: paragraph("text, more")}, true)
	})
	t.Run("G7 a blank empty code block in a typed block in a spread list", func(t *testing.T) {
		emptyCode := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
		callout := func(children ...*Node) *Node {
			return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": ""}}, Children: children}
		}
		blank := bulletList(false, listItem(true, paragraph("item"), callout(emptyCode)))
		doc := &Node{Type: "doc", Children: []*Node{paragraph("text"), blank}}
		markdown, _, layout, err := RenderWithLayout(doc)
		if err != nil || layout.incremental {
			t.Fatalf("a blank empty code block leaves the layout incremental: %q, %v", markdown, err)
		}
		spliceCase(t, "in a document holding one", doc, map[int]*Node{0: paragraph("text, more")}, false)
		doc = &Node{Type: "doc", Children: []*Node{paragraph("text"), bulletList(false, listItem(true, paragraph("item"), callout(paragraph("body"))))}}
		spliceCase(t, "written by the block", doc, map[int]*Node{1: blank}, false)
	})
	t.Run("G2 a single block", func(t *testing.T) {
		spliceCase(t, "one paragraph", &Node{Type: "doc", Children: []*Node{paragraph("text")}}, map[int]*Node{0: paragraph("text, more")}, false)
		spliceCase(t, "one empty paragraph", &Node{Type: "doc", Children: []*Node{paragraph("")}}, map[int]*Node{0: paragraph("text")}, false)
	})
	t.Run("G0, G1 and G8 what Splice is given", func(t *testing.T) {
		doc := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two"), paragraph("three")}}
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		read := func(index int) (*Node, error) { return doc.Children[index], nil }
		changeSecond := changedRuns(3, []int{1})
		for name, runs := range map[string][]BlockRun{
			"no runs":                         nil,
			"a block past the document's":     {{BlockKept, 3}, {BlockChanged, 1}},
			"a block taken twice":             {{BlockKept, 2}, {BlockChanged, 1}, {BlockDeleted, 1}},
			"a block left untaken":            {{BlockKept, 1}, {BlockChanged, 1}},
			"a run of a negative count":       {{BlockKept, 1}, {BlockChanged, -1}, {BlockKept, 3}},
			"a run of no block":               {{BlockKept, 1}, {BlockChanged, 0}, {BlockKept, 2}},
			"a run of no edit":                {{BlockKept, 1}, {Blocks: 1}, {BlockKept, 1}},
			"a run of an edit no run is":      {{BlockKept, 1}, {BlockDeleted + 1, 1}, {BlockKept, 1}},
			"a kept run of a negative count":  {{BlockKept, -1}, {BlockKept, 4}},
			"runs that keep too many blocks":  {{BlockKept, 4}},
			"runs that keep too few blocks":   {{BlockKept, 2}},
			"an insertion and nothing else":   {{BlockInserted, 1}},
			"a deletion of every block":       {{BlockDeleted, 3}},
			"a deletion of all but one block": {{BlockDeleted, 2}, {BlockKept, 1}},
		} {
			if _, _, _, ok := layout.Splice(markdown, offsets, runs, read, nil); ok {
				t.Errorf("Splice of %s (%v) answered", name, runs)
			}
		}
		if _, _, _, ok := layout.Splice(markdown+"x", offsets, changeSecond, read, nil); ok {
			t.Error("Splice of markdown the layout was not recorded with answered")
		}
		bad := map[string]*Node{
			"inline at the top level": {Type: "text", Text: "x"},
			"an unknown node":         {Type: "nonsense"},
			"an invalid list":         {Type: "bullet_list"},
			"a render error":          {Type: "code_block", Children: []*Node{{Type: "text", Text: "x", Marks: []Mark{{Type: "strong"}}}}},
		}
		for name, block := range bad {
			spliceCase(t, name, doc, map[int]*Node{1: block}, false)
		}
		if _, _, _, ok := layout.Splice(markdown, offsets, changeSecond, func(int) (*Node, error) { return nil, fmt.Errorf("no read") }, nil); ok {
			t.Error("Splice answered where read failed")
		}
		if _, _, _, ok := layout.Splice(markdown, offsets, changeSecond, func(int) (*Node, error) { panic("read panicked") }, nil); ok {
			t.Error("Splice answered where read panicked")
		}
		var none *Layout
		if _, _, _, ok := none.Splice(markdown, offsets, changeSecond, read, nil); ok {
			t.Error("a nil layout answered")
		}

		identified, err := Parse("one\n\ntwo\n\nthree\n")
		if err != nil {
			t.Fatal(err)
		}
		markdown, offsets, layout, err = RenderWithLayout(identified)
		if err != nil || len(offsets) != 3 {
			t.Fatalf("the identified paragraphs render %q with offsets %+v, %v; want three offsets", markdown, offsets, err)
		}
		read = func(index int) (*Node, error) { return identified.Children[index], nil }
		for _, runs := range [][]BlockRun{{{BlockKept, 3}}, {{BlockKept, 1}, {BlockKept, 2}}} {
			got, gotOffsets, gotLayout, ok := layout.Splice(markdown, offsets, runs, read, nil)
			if !ok || got != markdown || gotLayout != layout || len(gotOffsets) != len(offsets) || &gotOffsets[0] != &offsets[0] {
				t.Errorf("Splice of %v, which keeps every block, does not answer the rendering it was given", runs)
			}
		}
		changeFirst := changedRuns(3, []int{0})
		changedFrom := func(change func(offsets []BlockOffset)) []BlockOffset {
			wrong := slices.Clone(offsets)
			change(wrong)
			return wrong
		}
		for name, wrong := range map[string][]BlockOffset{
			"offsets past the markdown": changedFrom(func(offsets []BlockOffset) {
				for index := range offsets {
					offsets[index].From += len(markdown)
					offsets[index].To += len(markdown)
				}
			}),
			"an offset in a separator":          changedFrom(func(offsets []BlockOffset) { offsets[1].From = int(layout.ends[0]) + 1 }),
			"an offset past its block's end":    changedFrom(func(offsets []BlockOffset) { offsets[0].To = int(layout.ends[0]) + 1 }),
			"an offset ending before it starts": changedFrom(func(offsets []BlockOffset) { offsets[2].To = offsets[2].From - 1 }),
		} {
			if _, _, _, ok := layout.Splice(markdown, wrong, changeFirst, read, nil); ok {
				t.Errorf("Splice with %s answered", name)
			}
		}
		next := replaceBlocks(identified, map[int]*Node{1: {Type: "paragraph", Attrs: Attrs{BlockID: Some("b-two")}, Children: []*Node{{Type: "text", Text: "two, more"}}}})
		want, wantOffsets, wantLayout, err := RenderWithLayout(next)
		if err != nil {
			t.Fatal(err)
		}
		got, gotOffsets, gotLayout, ok := layout.Splice(markdown, nil, changedRuns(3, []int{1}), blocksOf(next), nil)
		if !ok || got != want || !reflect.DeepEqual(gotLayout, wantLayout) || !reflect.DeepEqual(gotOffsets, wantOffsets[1:2]) {
			t.Errorf("Splice with no offsets answered %q, %+v, offsets %+v (%v); want %q, %+v, offsets %+v", got, gotLayout, gotOffsets, ok, want, wantLayout, wantOffsets[1:2])
		}
	})
}

func TestSpliceDeclinesWhereTheOldTableCannotBeRead(t *testing.T) {
	t.Parallel()
	doc, err := Parse("First paragraph.\n\n| a |\n| --- |\n| b |\n| c |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	next := replaceBlocks(doc, map[int]*Node{1: edited(doc.Children[1])})
	for name, read := range map[string]struct {
		was  func(int) (*Node, error)
		want bool
	}{
		"answers the table":   {blocksOf(doc), true},
		"fails":               {func(int) (*Node, error) { return nil, fmt.Errorf("no read") }, false},
		"answers no block":    {func(int) (*Node, error) { return nil, nil }, false},
		"panics":              {func(int) (*Node, error) { panic("read panicked") }, false},
		"is not there at all": {nil, true},
	} {
		if _, _, _, ok := layout.Splice(markdown, offsets, changedRuns(2, []int{1}), blocksOf(next), read.was); ok != read.want {
			t.Errorf("where the reader of the old table %s, Splice answered %v, want %v", name, ok, read.want)
		}
	}
}

func TestIncrementalRenderLayoutRecordsBlocks(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Title\n\n:::ask{#a1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: a\n- B: b\n:::\n\nText.\n\n> :::ask{#a2 urgency=\"high\" multiple=\"false\" state=\"open\"}\n> Which?\n>\n> - A: a\n> - B: b\n> :::\n\n" +
		"::::decision{#d1}\nWe chose A.\n\n:::reading{#g1}\nThe agent reads it as A.\n:::\n::::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	wantMarkdown, wantOffsets, err := RenderWithBlockOffsets(doc)
	if err != nil || markdown != wantMarkdown || !reflect.DeepEqual(offsets, wantOffsets) {
		t.Fatalf("RenderWithLayout differs from RenderWithBlockOffsets: %v", err)
	}
	var credited []string
	for _, block := range doc.Children {
		WalkCreditedBlocks(block, func(id string) { credited = append(credited, id) })
	}
	if !slices.Equal(credited, []string{"a1", "a2", "d1", "g1"}) {
		t.Errorf("WalkCreditedBlocks visits %v, want the two asks, the decision and its reading", credited)
	}
	if len(layout.ends) != 5 {
		t.Errorf("the layout records the ends of %d top-level blocks, want 5", len(layout.ends))
	}
	for index, end := range layout.ends {
		if start := layout.start(index); markdown[int(end):int(end)+1] != "\n" || index > 0 && markdown[start-2:start] != "\n\n" {
			t.Errorf("block %d ends at %d in %q", index, end, markdown)
		}
	}
}

func layoutSize(l *Layout) int {
	size := int(unsafe.Sizeof(*l)) + cap(l.ends)*int(unsafe.Sizeof(uint32(0))) + cap(l.flags)*int(unsafe.Sizeof(blockFlags(0)))
	size += cap(l.marked)*int(unsafe.Sizeof(int32(0))) + cap(l.charges)*int(unsafe.Sizeof(blockCharge{}))
	labels := func(records []blockLabels) int {
		held := cap(records) * int(unsafe.Sizeof(blockLabels{}))
		for _, record := range records {
			held += cap(record.labels) * int(unsafe.Sizeof(""))
			for _, label := range record.labels {
				held += len(label)
			}
		}
		return held
	}
	size += labels(l.labels) + labels(l.sources)
	mapStrings := func(held map[string]bool) int {
		if len(held) == 0 {
			return 0
		}
		bytes := 64 + len(held)*(int(unsafe.Sizeof(""))+1)*16/7
		for key := range held {
			bytes += len(key)
		}
		return bytes
	}
	size += mapStrings(l.footnotes.set.keys) + mapStrings(l.footnotes.set.lowered)
	keys := l.footnotes.keys
	size += cap(keys.labels) * int(unsafe.Sizeof(""))
	for _, label := range keys.labels {
		size += len(label)
	}
	size += cap(keys.keys) * int(unsafe.Sizeof(footnoteKey{}))
	for _, key := range keys.keys {
		size += len(key.key) + cap(key.later)*int(unsafe.Sizeof(0))
	}
	if len(keys.byHash) > 0 {
		size += 64 + len(keys.byHash)*(int(unsafe.Sizeof(footnoteKeyHash{}))+int(unsafe.Sizeof(0)))*16/7
	}
	if records := l.records; records != nil {
		size += int(unsafe.Sizeof(layoutRecords{})) + measuredRecordsSize(records.measured.Load())
		if len(records.stamped) > 0 {
			size += 64 + len(records.stamped)*(int(unsafe.Sizeof(0))+int(unsafe.Sizeof(blockStored{})))*16/7
			for _, stored := range records.stamped {
				size += blockStoredPayloadSize(stored)
			}
		}
	}
	if partial := l.partial; partial != nil {
		size += int(unsafe.Sizeof(*partial))
		size += documentTotalsPayloadSize(partial.totals)
		if len(partial.blocks) > 0 {
			size += 64 + len(partial.blocks)*(int(unsafe.Sizeof(0))+int(unsafe.Sizeof(measuredBlock{})))*16/7
			for _, block := range partial.blocks {
				size += measuredBlockPayloadSize(block)
			}
		}
		size += cap(partial.rerendered) * int(unsafe.Sizeof(blockStored{}))
		for _, stored := range partial.rerendered {
			size += blockStoredPayloadSize(stored)
		}
	}
	return size + carryCensusSize(l.census)
}

func measuredRecordsSize(n *measuredRecords) int {
	if n == nil {
		return 0
	}
	size := int(unsafe.Sizeof(*n)) + cap(n.leaf)*int(unsafe.Sizeof(measuredBlock{}))
	for _, block := range n.leaf {
		size += measuredBlockPayloadSize(block)
	}
	return size + measuredRecordsSize(n.left) + measuredRecordsSize(n.right)
}

func measuredBlockPayloadSize(block measuredBlock) int {
	return len(block.record.typ) + blockStoredPayloadSize(block.stored) + elementsPayloadSize(block.uncreatable)
}

func blockStoredPayloadSize(stored blockStored) int {
	size := cap(stored.found) * int(unsafe.Sizeof(misread{}))
	for _, found := range stored.found {
		size += len(found.id) + len(found.differs) + len(found.kind) + len(found.reason)
	}
	size += cap(stored.spreads) * int(unsafe.Sizeof(""))
	for _, spread := range stored.spreads {
		size += len(spread)
	}
	return size
}

func elementPayloadSize(element Element) int {
	return len(element.Kind) + len(element.Block) + len(element.Attribute) + len(element.Name)
}

func elementsPayloadSize(elements []Element) int {
	size := cap(elements) * int(unsafe.Sizeof(Element{}))
	for _, element := range elements {
		size += elementPayloadSize(element)
	}
	return size
}

func documentTotalsPayloadSize(totals DocumentTotals) int {
	size := cap(totals.UncreatableElements) * int(unsafe.Sizeof(ElementBlocks{}))
	for _, entry := range totals.UncreatableElements {
		size += elementPayloadSize(entry.Element)
	}
	size += cap(totals.Since) * int(unsafe.Sizeof(SinceBlocks{}))
	size += cap(totals.Stored) * int(unsafe.Sizeof(StoredBlockReading{}))
	for _, stored := range totals.Stored {
		size += cap(stored.Misreads) * int(unsafe.Sizeof(StoredReadingDifference{}))
		for _, difference := range stored.Misreads {
			size += len(difference.ID) + len(difference.Differs) + len(difference.Kind)
		}
		size += cap(stored.Spreads) * int(unsafe.Sizeof(""))
		for _, spread := range stored.Spreads {
			size += len(spread)
		}
		if measure := stored.Measure; measure != nil {
			size += int(unsafe.Sizeof(*measure)) + elementsPayloadSize(measure.Uncreatable)
		}
	}
	return size
}

func carryCensusSize(census *[]blockCarryUnit) int {
	if census == nil {
		return 0
	}
	size := int(unsafe.Sizeof(*census)) + len(*census)*int(unsafe.Sizeof(blockCarryUnit{}))
	for _, held := range *census {
		size += carryUnitSize(held.unit)
	}
	return size
}

func carryUnitSize(unit *carryUnit) int {
	size := int(unsafe.Sizeof(*unit)) + len(unit.nodes)*int(unsafe.Sizeof(carryNode{})) + len(unit.flip)*int(unsafe.Sizeof(uint32(0)))
	labels := func(held []string) int {
		bytes := len(held) * int(unsafe.Sizeof(""))
		for _, one := range held {
			bytes += len(one)
		}
		return bytes
	}
	writing := func(held carryWriting) int {
		bytes := len(held.text) + len(held.escapes)*int(unsafe.Sizeof(carryEscape{}))
		for _, escape := range held.escapes {
			bytes += len(escape.label)
		}
		return bytes
	}
	for _, node := range unit.nodes {
		size += len(node.id) + len(node.typ)
		if node.held == nil {
			continue
		}
		size += int(unsafe.Sizeof(*node.held)) + len(node.held.block)*int(unsafe.Sizeof(carryAttr{}))
		for _, part := range node.held.parts {
			size += int(unsafe.Sizeof(part)) + len(part.text) + len(part.options)*int(unsafe.Sizeof(carryAskOption{}))
			for _, option := range part.options {
				size += len(option.text)
			}
		}
		if ids := node.held.ids; ids != nil {
			size += int(unsafe.Sizeof(*ids)) + labels(ids.dropIDs) + labels(ids.readingIDs) + labels(ids.admittedReadings) + labels(ids.defs)
		}
	}
	if source := unit.source; source != nil {
		size += int(unsafe.Sizeof(*source)) + cap(source.nodes)*int(unsafe.Sizeof(carrySourceNode{}))
		for _, node := range source.nodes {
			size += len(node.typ) + int(node.attrs.HeapBytes()) + cap(node.block)*int(unsafe.Sizeof(carryAttr{}))
			for _, attribute := range node.block {
				size += len(attribute.name) + int(boxedWeight(attribute.value))
			}
			size += cap(node.parts)*int(unsafe.Sizeof(carryAskPart{})) + cap(node.readings)*int(unsafe.Sizeof(""))
			for _, part := range node.parts {
				size += len(part.typ) + len(part.text) + cap(part.options)*int(unsafe.Sizeof(carryAskOption{}))
				for _, option := range part.options {
					size += len(option.typ) + len(option.text)
				}
			}
			for _, id := range node.readings {
				size += len(id)
			}
		}
	}
	if more := unit.more; more != nil {
		size += int(unsafe.Sizeof(*more)) + labels(more.defs) + labels(more.refs) + writing(carryWriting{escapes: more.escapes})
		if more.leading != nil {
			size += int(unsafe.Sizeof(*more.leading)) + writing(*more.leading)
		}
		size += carryRecordSize(more.record)
	}
	if vary := unit.vary; vary != nil {
		size += int(unsafe.Sizeof(*vary))
		if whole := vary.whole; whole != nil {
			size += int(unsafe.Sizeof(*whole))
			for _, held := range whole.writings {
				size += writing(held)
			}
			if whole.zero != nil {
				size += int(unsafe.Sizeof(*whole.zero)) + writing(whole.zero.writing)
			}
		}
	}
	return size
}

func carryRecordSize(record *carryRecord) int {
	if record == nil || record == &carryEmptyRecord {
		return 0
	}
	size := int(unsafe.Sizeof(*record)) + len(record.typ) + len(record.checkbox) + len(record.definition) + len(record.children)*int(unsafe.Sizeof(record))
	for _, attrs := range record.attrs {
		size += len(attrs)
	}
	if record.codeColons != nil {
		size += int(unsafe.Sizeof(*record.codeColons))
	}
	for _, leaf := range record.leaves {
		size += int(unsafe.Sizeof(leaf)) + len(leaf.head.line) + len(leaf.head.footnote)
		for _, held := range leaf.writings {
			size += len(held.text) + len(held.escapes)*int(unsafe.Sizeof(carryEscape{}))
		}
	}
	for _, child := range record.children {
		size += carryRecordSize(child)
	}
	return size
}
