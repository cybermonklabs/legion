package pmdoc

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// htmlFirstLineChunk is how many rows of the grid each subtest writes or reads, so that the rows
// are written side by side and each failure names its subtest's rows.
const htmlFirstLineChunk = 100

// The grid holds each member its rule names: every single-line value of hardBreakGridValues, at the
// top level before a paragraph; one value of each kind of block of HTML and of goldmark's own, each
// value of the composite and the unclosed class, and each span of testdata/html-mark-spans.json,
// the empty data-proof and data-dispatch spans and the lone `</span>` among them, in every
// container; every value before every follower; and each following block in every container. Its
// containers are a paragraph at the top level, in a quote, in a footnote definition, in each typed
// block of the schema, and the first and a later paragraph of bullet, ordered and task items,
// nested too, before a sublist, a sibling item and another paragraph, and a heading of level 1 and
// of level 2 that holds a hard break at the top level, in a quote and in a bullet item. Its
// followers are nothing, text, text under each mark Markdown writes, a hard break, a soft break, a
// line feed in text, another html node, an image and a footnote reference. The tree a row's writing
// must read back as differs from the row's tree only by R1's two exceptions: a soft break or a line
// feed in text read as hardBreakGridValue.readBack reads it, and a node of an accepted class
// (htmlFirstLineAccepted) as a text node of its characters. The tree after Enter is the corpus
// file's tree split before `</kbd>`.
func TestTheHTMLFirstLineGridHoldsEveryValueContainerFollowerAndBlock(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	values := make(map[string]int, len(g.values))
	for index, value := range g.values {
		if _, repeated := values[value.html]; repeated {
			t.Errorf("the grid holds the value %q twice", value.html)
		}
		values[value.html] = index
	}
	holds := func(t *testing.T, html string, class htmlFirstLineClass, every bool) {
		t.Helper()
		index, found := values[html]
		switch {
		case !found:
			t.Errorf("the grid lacks the value %q", html)
		case g.values[index].class != class:
			t.Errorf("the grid holds %q in the class %q, want %q", html, g.values[index].class, class)
		case every && !g.values[index].every:
			t.Errorf("the grid holds %q at the top level alone, want it in every container", html)
		}
	}
	var bases []int
	for index, container := range g.containers {
		if container.block < 0 {
			bases = append(bases, index)
		}
	}

	t.Run("values", func(t *testing.T) {
		for _, value := range hardBreakGridValues() {
			if !strings.Contains(value.html, "\n") {
				holds(t, value.html, keptHTML, false)
			}
		}
		kinds := make(map[int]bool)
		goldmarkOnly := false
		for _, html := range htmlFirstLineKinds {
			holds(t, html, keptHTML, true)
			kind := int(htmlFlowKind(html, 0))
			kinds[kind] = true
			// Text after the value on its line keeps the browser editor's parser from opening a
			// block of kind 7, so only goldmark's own condition can open one there.
			followed := html + " x"
			goldmarkOnly = goldmarkOnly || htmlFlowKind(followed, 0) == 0 && refusesBlockHTML([]byte(followed))
		}
		for kind := 1; kind <= 7; kind++ {
			if !kinds[kind] {
				t.Errorf("no value of htmlFirstLineKinds opens a block of HTML of kind %d", kind)
			}
		}
		if !goldmarkOnly {
			t.Error("no value of htmlFirstLineKinds opens a block of HTML that goldmark alone opens")
		}
		for kind := 2; kind <= 5; kind++ {
			if !slices.ContainsFunc(g.values, func(value firstLineValue) bool { return int(htmlFlowKind(value.html, 0)) == kind }) {
				t.Errorf("the grid holds no value of kind %d", kind)
			}
		}
		for _, list := range []struct {
			class  htmlFirstLineClass
			values []string
		}{{compositeHTML, htmlFirstLineComposites}, {unclosedHTML, htmlFirstLineUnclosed}} {
			for _, html := range list.values {
				holds(t, html, list.class, true)
				if !firstLineOpensHTML(html) {
					t.Errorf("%q, a value of the %s class, opens no block of HTML alone on its line", html, list.class)
				}
			}
		}
		spans := readHTMLMarkSpans(t)
		recognizers := make(map[string]bool)
		for _, span := range spans {
			if span.MarkSpan != (len(span.TakenBy) > 0) {
				t.Errorf("%s: %q is a mark span: %t, but its recognizers are %q", htmlMarkSpansPath, span.HTML, span.MarkSpan, span.TakenBy)
			}
			if _, taken := parseAnchorMark(span.HTML); taken != slices.Contains(span.TakenBy, "parseAnchorMark") {
				t.Errorf("%s: parseAnchorMark takes %q as a mark's opening: %t, but the list names it as %q", htmlMarkSpansPath, span.HTML, taken, span.TakenBy)
			}
			for _, recognizer := range span.TakenBy {
				recognizers[recognizer] = true
			}
			class := keptHTML
			if span.MarkSpan {
				class = markSpanHTML
			}
			holds(t, span.HTML, class, true)
		}
		for _, recognizer := range []string{"parseAnchorMark", "parseProofSpanToken", "parseDispatchSpanToken"} {
			if !recognizers[recognizer] {
				t.Errorf("%s holds no span %s takes", htmlMarkSpansPath, recognizer)
			}
		}
		for _, boundary := range []struct{ name, holds string }{
			{"the lone </span>", "</span>"}, {"a span of an empty data-proof", `data-proof=""`}, {"a span of an empty data-dispatch", `data-dispatch=""`},
		} {
			if !slices.ContainsFunc(spans, func(span htmlMarkSpanEntry) bool {
				return !span.MarkSpan && strings.Contains(span.HTML, boundary.holds)
			}) {
				t.Errorf("%s holds no %s outside the mark-span class", htmlMarkSpansPath, boundary.name)
			}
		}
		for _, value := range g.values {
			accepted := slices.Contains(htmlFirstLineComposites, value.html) || slices.Contains(htmlFirstLineUnclosed, value.html) ||
				slices.ContainsFunc(spans, func(span htmlMarkSpanEntry) bool { return span.MarkSpan && span.HTML == value.html })
			if value.class != keptHTML && !accepted {
				t.Errorf("%q is in the class %q, and no list of the accepted classes holds it", value.html, value.class)
			}
		}
	})

	t.Run("containers", func(t *testing.T) {
		paragraph := func(p htmlFirstLinePlace) bool { return p.textblock.Type == "paragraph" }
		first := func(within string, task bool) func(p htmlFirstLinePlace) bool {
			return func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == within && p.index == 0 && p.task() == task
			}
		}
		type requirement struct {
			name  string
			holds func(p htmlFirstLinePlace) bool
		}
		required := []requirement{
			{"a paragraph at the top level before a paragraph", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "" && p.sibling(1) == "paragraph"
			}},
			{"a paragraph at the top level before a list", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "" && htmlFirstLineList(p.sibling(1))
			}},
			{"a paragraph in a quote before a paragraph", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "blockquote" && p.sibling(1) == "paragraph"
			}},
			{"a paragraph in a quote before a list", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "blockquote" && htmlFirstLineList(p.sibling(1))
			}},
			{"a paragraph alone in a quote", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "blockquote" && len(p.parent().Children) == 1
			}},
			{"a footnote definition's first paragraph", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "footnote_definition" && p.index == 0
			}},
			{"a footnote definition's later paragraph", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.within() == "footnote_definition" && p.index > 0
			}},
			{"a task item's later paragraph", func(p htmlFirstLinePlace) bool { return paragraph(p) && p.task() && p.index > 0 }},
			{"an item's second paragraph", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && strings.HasSuffix(p.within(), "list_item") && !p.task() && p.index == 1 && p.sibling(-1) == "paragraph"
			}},
			{"a paragraph after a sublist in its item", func(p htmlFirstLinePlace) bool {
				return paragraph(p) && strings.HasSuffix(p.within(), "list_item") && htmlFirstLineList(p.sibling(-1))
			}},
			{"the first paragraph of a bullet item in a quote", first("blockquote/bullet_list/list_item", false)},
			{"the first paragraph of an ordered item in an ordered sublist", first("ordered_list/list_item/ordered_list/list_item", false)},
		}
		for _, item := range []struct {
			name, within string
			task         bool
		}{
			{"a bullet item", "bullet_list/list_item", false},
			{"an ordered item", "ordered_list/list_item", false},
			{"a task item", "bullet_list/list_item", true},
		} {
			opens := first(item.within, item.task)
			required = append(required,
				requirement{"the first paragraph of " + item.name + " before its sublist and a sibling", func(p htmlFirstLinePlace) bool {
					return opens(p) && htmlFirstLineList(p.sibling(1)) && p.itemAfter()
				}},
				requirement{"the first paragraph of " + item.name + " before a sibling", func(p htmlFirstLinePlace) bool {
					return opens(p) && p.sibling(1) == "" && p.itemAfter()
				}},
				requirement{"the first paragraph of " + item.name + " before a paragraph of its own", func(p htmlFirstLinePlace) bool {
					return opens(p) && p.sibling(1) == "paragraph"
				}},
			)
		}
		required = append(required, requirement{"the first paragraph of a later bullet item before its sublist", func(p htmlFirstLinePlace) bool {
			return first("bullet_list/list_item", false)(p) && htmlFirstLineList(p.sibling(1)) && p.itemBefore()
		}})
		for _, typ := range installedSchema(t).Types {
			required = append(required, requirement{"a paragraph in a " + typ.Name, func(p htmlFirstLinePlace) bool {
				return paragraph(p) && p.parent().Type == typ.Name
			}})
		}
		for _, level := range []int{1, 2} {
			for _, within := range []struct{ name, types string }{{"at the top level", ""}, {"in a quote", "blockquote"}, {"in a bullet item", "bullet_list/list_item"}} {
				required = append(required, requirement{fmt.Sprintf("a heading of level %d holding a hard break %s", level, within.name), func(p htmlFirstLinePlace) bool {
					return p.textblock.Type == "heading" && p.level() == level && p.within() == within.types && holdsHardBreak(p.textblock.Children)
				}})
			}
		}
		for _, want := range required {
			if !slices.ContainsFunc(bases, func(index int) bool { return want.holds(htmlFirstLinePlaceOf(g.containers[index])) }) {
				t.Errorf("the grid holds no container whose textblock is %s", want.name)
			}
		}
		for _, container := range g.containers {
			place := htmlFirstLinePlaceOf(container)
			if box := paragraph(place) && place.index == 0 && place.task(); container.taskBox != box {
				t.Errorf("%s: the container says a task item's box stands before its textblock: %t, want %t", container.name, container.taskBox, box)
			}
			if place.textblock.Type == "heading" && (place.level() > 2 || !holdsHardBreak(place.textblock.Children)) {
				t.Errorf("%s: its heading is of level %d and holds a hard break: %t, which no writer writes setext", container.name, place.level(), holdsHardBreak(place.textblock.Children))
			}
		}
	})

	t.Run("followers", func(t *testing.T) {
		firstOf := func(follower firstLineFollower) *Node {
			if len(follower.after) == 0 {
				return nil
			}
			return follower.after[0]
		}
		isText := func(node *Node) bool { return node != nil && node.Type == "text" }
		// isBreak reports whether node is a hard break whose isInline is inline: a soft break where
		// it is true.
		isBreak := func(node *Node, inline bool) bool {
			if node == nil || node.Type != "hardbreak" {
				return false
			}
			held, _ := attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Get()
			return held == inline
		}
		type requirement struct {
			name  string
			holds func(node *Node, follower firstLineFollower) bool
		}
		required := []requirement{
			{"nothing", func(node *Node, _ firstLineFollower) bool { return node == nil }},
			{"text", func(node *Node, _ firstLineFollower) bool {
				return isText(node) && len(node.Marks) == 0 && !strings.Contains(node.Text, "\n")
			}},
			{"a hard break", func(node *Node, _ firstLineFollower) bool { return isBreak(node, false) }},
			{"a soft break", func(node *Node, _ firstLineFollower) bool { return isBreak(node, true) }},
			{"a line feed in text", func(node *Node, _ firstLineFollower) bool { return isText(node) && strings.Contains(node.Text, "\n") }},
			{"another html node", func(node *Node, _ firstLineFollower) bool { return node != nil && node.Type == "html" }},
			{"an image", func(node *Node, _ firstLineFollower) bool { return node != nil && node.Type == "image" }},
			{"a footnote reference", func(node *Node, follower firstLineFollower) bool {
				return node != nil && node.Type == "footnote_reference" && len(follower.tail) == 1 && follower.tail[0].Type == "footnote_definition"
			}},
		}
		for _, markType := range slices.Sorted(maps.Keys(renderedMarkTypes)) {
			required = append(required, requirement{"text under " + markType, func(node *Node, _ firstLineFollower) bool {
				return isText(node) && len(node.Marks) == 1 && node.Marks[0].Type == markType
			}})
		}
		for _, want := range required {
			if !slices.ContainsFunc(g.followers, func(follower firstLineFollower) bool { return want.holds(firstOf(follower), follower) }) {
				t.Errorf("the grid holds no follower of %s", want.name)
			}
		}
		for _, follower := range g.followers {
			breaks := slices.ContainsFunc(follower.after, func(node *Node) bool {
				return isBreak(node, true) || isText(node) && strings.Contains(node.Text, "\n")
			})
			if follower.breaks != breaks {
				t.Errorf("%s: the follower says it holds a soft break or a line feed in text: %t, want %t", follower.name, follower.breaks, breaks)
			}
		}
	})

	t.Run("following blocks", func(t *testing.T) {
		var types []string
		for _, block := range htmlFirstLineBlocks {
			tree, err := Parse(block.markdown)
			if err != nil || len(tree.Children) != 1 {
				t.Fatalf("%s: %q does not read as one block (%v)", block.name, block.markdown, err)
			}
			types = append(types, tree.Children[0].Type)
		}
		for _, want := range [][]string{{"paragraph"}, {"bullet_list", "ordered_list"}, {"heading"}, {"code_block"}, {"table"}, {"hr"}, {"blockquote"}} {
			if !slices.ContainsFunc(types, func(kind string) bool { return slices.Contains(want, kind) }) {
				t.Errorf("the grid holds no following block of %q", want)
			}
		}
		added := make(map[[2]int]bool)
		for _, container := range g.containers {
			if container.block >= 0 {
				added[[2]int{container.base, container.block}] = true
			}
		}
		for _, base := range bases {
			for block := range htmlFirstLineBlocks {
				if !added[[2]int{base, block}] {
					t.Errorf("%s: the grid holds no container where %s follows the textblock", g.containers[base].name, htmlFirstLineBlocks[block].name)
				}
			}
		}
	})

	t.Run("products", func(t *testing.T) {
		if place := htmlFirstLinePlaceOf(g.containers[0]); place.within() != "" || place.sibling(1) != "paragraph" {
			t.Fatalf("the grid's first container is %s, want a paragraph at the top level before a paragraph", g.containers[0].name)
		}
		everyFollower := make(map[[2]int]bool)
		alone := make(map[[2]int]bool)
		for _, row := range g.rows {
			key := [2]int{row.value, row.container}
			switch {
			case row.value < 0:
				t.Errorf("%s: a probe is among the grid's rows", g.containers[row.container].name)
			case row.followers == nil:
				everyFollower[key] = true
			case slices.Equal(row.followers, []int{0}) && g.followers[0].name == "alone":
				alone[key] = true
			}
		}
		for index, value := range g.values {
			if !everyFollower[[2]int{index, 0}] {
				t.Errorf("%q does not stand before every follower at the top level", value.html)
			}
			if !value.every {
				continue
			}
			for _, base := range bases {
				if !everyFollower[[2]int{index, base}] {
					t.Errorf("%q does not stand before every follower %s", value.html, g.containers[base].name)
				}
			}
		}
		for container := range g.containers {
			if g.containers[container].block < 0 {
				continue
			}
			for _, html := range htmlFirstLineBlockValues {
				if !alone[[2]int{values[html], container}] {
					t.Errorf("%q does not stand alone %s", html, g.containers[container].name)
				}
			}
		}
	})

	t.Run("expected trees", func(t *testing.T) {
		for _, row := range g.rows {
			if row.value < 0 {
				continue
			}
			for _, follower := range g.followersOf(row) {
				name := g.rowName(row, follower)
				for _, editor := range []bool{false, true} {
					want, fromInput := g.want(row, follower, editor), g.wantFromInput(row, follower, editor)
					if !want.Equal(fromInput) {
						t.Errorf("%s: the tree a writing must read back as (the browser editor's: %t) is not the row's tree with R1's exceptions alone:%s", name, editor, htmlFirstLineDifference(want, fromInput))
					}
				}
				if g.values[row.value].class == keptHTML && !g.followers[follower].breaks {
					if want, tree := g.want(row, follower, false), g.rowTree(row, follower); !want.Equal(tree) || !g.want(row, follower, true).Equal(tree) {
						t.Errorf("%s: the tree a writing must read back as is not the row's tree, where no exception applies:%s", name, htmlFirstLineDifference(want, tree))
					}
				}
			}
		}
	})

	t.Run("the tree after Enter", func(t *testing.T) {
		path := filepath.Join("testdata", "corpus", htmlFirstLineEnterCorpus)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		before, err := Parse(string(raw))
		if err != nil {
			t.Fatalf("Parse(%q): %v", raw, err)
		}
		if joined := htmlFirstLineJoinedBack(t, g.enter); !before.Equal(joined) {
			t.Errorf("the tree after Enter, its second item joined back onto its first, is not %s's tree:%s", path, htmlFirstLineDifference(joined, before))
		}
		htmlFirstLineEnterProbe(t, g.enter)
	})
}

// htmlFirstLinePlace is where a container's textblock stands: the nodes from the document down to
// the textblock's parent (chain), and its index there.
type htmlFirstLinePlace struct {
	textblock *Node
	chain     []*Node
	index     int
}

func htmlFirstLinePlaceOf(container firstLineContainer) htmlFirstLinePlace {
	chain := []*Node{container.tree}
	for _, index := range container.path[:len(container.path)-1] {
		chain = append(chain, chain[len(chain)-1].Children[index])
	}
	return htmlFirstLinePlace{textblock: nodeAtPath(container.tree, container.path), chain: chain, index: container.path[len(container.path)-1]}
}

// within is the type of each node from the document's child down to the textblock's parent, joined
// by slashes: "" at the top level.
func (p htmlFirstLinePlace) within() string {
	types := make([]string, 0, len(p.chain)-1)
	for _, node := range p.chain[1:] {
		types = append(types, node.Type)
	}
	return strings.Join(types, "/")
}

func (p htmlFirstLinePlace) parent() *Node { return p.chain[len(p.chain)-1] }

// sibling is the type of the node offset places after the textblock in its parent, "" where none
// stands there.
func (p htmlFirstLinePlace) sibling(offset int) string {
	at := p.index + offset
	if at < 0 || at >= len(p.parent().Children) {
		return ""
	}
	return p.parent().Children[at].Type
}

// task reports whether the textblock's parent is a task item.
func (p htmlFirstLinePlace) task() bool {
	_, task := attrsOf[ListItemAttrs](p.parent().Attrs.Core).Checked.Get()
	return p.parent().Type == "list_item" && task
}

// itemAfter and itemBefore report whether an item follows, or precedes, the item the textblock
// stands in.
func (p htmlFirstLinePlace) itemAfter() bool {
	at := p.itemIndex()
	return at >= 0 && at < len(p.chain[len(p.chain)-2].Children)-1
}

func (p htmlFirstLinePlace) itemBefore() bool { return p.itemIndex() > 0 }

func (p htmlFirstLinePlace) itemIndex() int {
	if p.parent().Type != "list_item" || len(p.chain) < 2 {
		return -1
	}
	return slices.Index(p.chain[len(p.chain)-2].Children, p.parent())
}

func (p htmlFirstLinePlace) level() int {
	return IntOr(attrsOf[HeadingAttrs](p.textblock.Attrs.Core).Level, 0)
}

func htmlFirstLineList(nodeType string) bool {
	return nodeType == "bullet_list" || nodeType == "ordered_list"
}

// htmlFirstLineJoinedBack is the tree after Enter with its second item's paragraph joined back onto
// the first item's and the second item's other blocks moved under the first: the tree Enter split.
func htmlFirstLineJoinedBack(t *testing.T, enter *Node) *Node {
	t.Helper()
	tree := cloneNode(enter)
	if len(tree.Children) != 1 || len(tree.Children[0].Children) != 3 {
		t.Fatalf("the tree after Enter is %s, want one list of three items", htmlFirstLineOutline(tree))
	}
	list := tree.Children[0]
	first, second := list.Children[0], list.Children[1]
	if len(first.Children) != 1 || len(second.Children) == 0 || first.Children[0].Type != "paragraph" || second.Children[0].Type != "paragraph" {
		t.Fatalf("the tree after Enter is %s, want its first two items to open with a paragraph, the first holding nothing else", htmlFirstLineOutline(tree))
	}
	paragraph := first.Children[0]
	paragraph.Children = joinTexts(slices.Concat(paragraph.Children, second.Children[0].Children))
	first.Children = append(first.Children, second.Children[1:]...)
	list.Children = slices.Delete(list.Children, 1, 2)
	return tree
}

// Each writer keeps a paragraph, or a heading of level 1 or 2 that holds a hard break, whose first
// line opens with inline HTML that would open a block of HTML in either reader: Go's Render, the
// live Proof editor's getMarkdown and the headless engine's writer each write every row of the
// grid (htmlFirstLineGrid) so that both readers read it back as the row's tree, its block, its
// level, its other inlines, its marks, the blocks after it and its list items kept, but for R1's
// two exceptions (firstLineGrid.want): a soft break or a line feed in text after the node, read as
// hardBreakGridValue.readBack reads it, and the node of an accepted class written as text of its
// characters. A writer's row is in R1 where that writer's line opens such a block, judged on what
// the writer writes after the node on its line (htmlFirstLineR1, from its writing of the row's
// probe); outside R1 no tree is wanted, and the goldens pin the writing, which
// gen/compare-writers.ts compares with main's. The rows are each value of each kind in every
// container before every follower, every block-start value at the top level, each following block
// in every container, and the tree the live editor holds after Enter right before `</kbd>` in
// testdata/corpus/inline-html-split-in-a-list-item.md.
//
// For each row in R1, Go's reader reads Go's writing back as the tree, ParseForWrite takes it, the
// display read draws it in DisplayVersion and in DisplayLatest as Parse reads it, but for the
// server-owned attributes each mode strips (displayModeSteps), and Go writes its reading of it and
// the tree itself, which the engine's reading must be, as it wrote the row, or, after a soft break
// or a line feed in text, writes that writing again as it is. Go's reader reads every writing of
// the browser golden (testdata/html-first-line-grid-browser.json) of a row in R1, the second ones
// included, back as the tree the browser editor's writers' writing must read back as, and
// ParseForWrite takes it; packages/proof-editor/tests/html-first-line.test.ts writes that golden in
// its update mode, has the engine read every writing of both goldens and holds the browser
// writers' second and third writings.
//
// The rows are the golden htmlFirstLineGridPath: -update writes it, and the test fails where it
// differs from what it computes, and where the browser golden is missing or was written from other
// inputs (html_first_line_grid_test.go says in which order to write the two).
func TestEachWriterKeepsABlockThatOpensWithHTML(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden := g.golden(t)
	rests := g.writeProbesWithGo(t, golden)
	t.Run("Go's writer", func(t *testing.T) {
		for start := 0; start < len(g.rows); start += htmlFirstLineChunk {
			end := min(start+htmlFirstLineChunk, len(g.rows))
			t.Run(fmt.Sprintf("rows %d to %d", start+1, end), func(t *testing.T) {
				t.Parallel()
				for index := start; index < end; index++ {
					g.writeRowWithGo(t, index, &golden.Rows[index], rests)
				}
			})
		}
	})
	g.writeEnterWithGo(t, &golden.Enter)
	if browser, err := readHTMLFirstLineBrowserGolden(golden); err != nil {
		t.Errorf("%v: run the update mode of packages/proof-editor/tests/html-first-line.test.ts, which writes it from %s, then this test with -update again", err, htmlFirstLineGridPath)
	} else {
		golden.EditorVerdicts = true
		g.readBrowserWritings(t, golden, browser)
	}
	encoded := encodeHTMLFirstLineGolden(t, golden)
	if *updateGoldens {
		if err := os.WriteFile(htmlFirstLineGridPath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", htmlFirstLineGridPath, err)
		}
		return
	}
	committed, err := os.ReadFile(htmlFirstLineGridPath)
	if err != nil {
		t.Fatalf("read %s: %v (run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`)", htmlFirstLineGridPath, err, t.Name())
	}
	if !bytes.Equal(committed, encoded) {
		t.Errorf("%s differs from the rows this build computes: run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`", htmlFirstLineGridPath, t.Name())
	}
}

// writeProbesWithGo writes each probe with Go into golden, and answers what Go writes after the
// probe's text in each, by container and follower.
func (g *firstLineGrid) writeProbesWithGo(t *testing.T, golden *htmlFirstLineGolden) map[[2]int]string {
	t.Helper()
	rests := make(map[[2]int]string)
	for index, probe := range g.probes {
		entry := &golden.Probes[index]
		for _, follower := range g.followersOf(probe) {
			name := g.rowName(probe, follower)
			written, err := Render(g.probeTree(probe.container, follower))
			if err != nil {
				t.Errorf("%s: Go's Render: %v", name, err)
			}
			entry.Markdown = append(entry.Markdown, written)
			rest, err := htmlFirstLineRest(written)
			if err != nil {
				t.Errorf("%s, as Go writes it: %v", name, err)
			}
			rests[[2]int{probe.container, follower}] = rest
		}
	}
	return rests
}

// writeRowWithGo writes row index of the grid with Go into entry, with Go's verdict on each line
// and, where it differs, Go's writing of its reading, and holds each writing in R1 to its tree
// (checkHTMLFirstLineGoWriting).
func (g *firstLineGrid) writeRowWithGo(t *testing.T, index int, entry *htmlFirstLineGoldenRow, rests map[[2]int]string) {
	t.Helper()
	row := g.rows[index]
	value, container := g.values[row.value], g.containers[row.container]
	var inR1 []bool
	var again []string
	written := false
	for _, follower := range g.followersOf(row) {
		name := g.rowName(row, follower)
		markdown, err := Render(g.rowTree(row, follower))
		if err != nil {
			t.Errorf("%s: Go's Render: %v", name, err)
		}
		entry.Markdown = append(entry.Markdown, markdown)
		r1 := htmlFirstLineR1(container.taskBox, value.html, rests[[2]int{row.container, follower}])
		inR1 = append(inR1, r1)
		second := ""
		if err == nil && r1 {
			second = checkHTMLFirstLineGoWriting(t, name, markdown, g.want(row, follower, false), g.followers[follower].breaks)
		}
		again = append(again, second)
		written = written || second != ""
	}
	entry.R1 = hardBreakGridHeld(inR1)
	if written {
		entry.Again = again
	}
}

// writeEnterWithGo writes the tree after Enter, and its probe, with Go into entry, and holds the
// writing to the tree, whose line must be in R1.
func (g *firstLineGrid) writeEnterWithGo(t *testing.T, entry *htmlFirstLineGoldenEnter) {
	t.Helper()
	const name = "the tree after Enter"
	probe, err := Render(htmlFirstLineEnterProbe(t, g.enter))
	if err != nil {
		t.Errorf("%s: Go's Render of its probe: %v", name, err)
	}
	entry.Probe = probe
	rest, err := htmlFirstLineRest(probe)
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
	if entry.R1 = htmlFirstLineR1(false, "</kbd>", rest); !entry.R1 {
		t.Errorf("%s: Go writes its probe as %q, whose line from </kbd> on opens no block of HTML, so the row holds no shape of R1", name, probe)
	}
	written, err := Render(g.enter)
	if err != nil {
		t.Errorf("%s: Go's Render: %v", name, err)
		return
	}
	entry.Markdown = written
	checkHTMLFirstLineGoWriting(t, name, written, g.enter, false)
}

// checkHTMLFirstLineGoWriting holds Go's writing of a row in R1 to its tree: Go's reader reads it
// back as want, ParseForWrite takes it, the display read draws it in DisplayVersion and in
// DisplayLatest as Parse reads it, but for the server-owned attributes each mode strips
// (displayModeSteps), and Go writes its reading and want itself, which the engine's reading of the
// writing must be, as the writing; or, where a soft break or a line feed in text follows the node
// (breaks), as one writing that reads back as want and that Go writes again as it is. It answers
// Go's writing of its reading where that is not the writing, and "" where it is.
func checkHTMLFirstLineGoWriting(t *testing.T, name, written string, want *Node, breaks bool) string {
	t.Helper()
	read, err := Parse(written)
	if err != nil {
		t.Errorf("%s: Go writes %q, which Go's reader refuses: %v", name, written, err)
		return ""
	}
	if !read.Equal(want) {
		t.Errorf("%s: Go writes %q, which Go reads back as%s", name, written, htmlFirstLineDifference(read, want))
	}
	if _, err := ParseForWrite(written, nil); err != nil {
		t.Errorf("%s: ParseForWrite refuses Go's writing %q: %v", name, written, err)
	}
	for _, display := range []struct {
		name string
		mode DisplayMode
	}{{"DisplayVersion", DisplayVersion}, {"DisplayLatest", DisplayLatest}} {
		if shown, parsed := ReadForDisplay(written, display.mode), displayModeSteps(cloneNode(read), display.mode); !shown.Equal(parsed) {
			t.Errorf("%s: ReadForDisplay in %s draws Go's writing %q otherwise than Parse reads it:%s", name, display.name, written, htmlFirstLineDifference(shown, parsed))
		}
	}
	second, err := Render(read)
	if err != nil {
		t.Errorf("%s: Go's Render of its reading of %q: %v", name, written, err)
		return ""
	}
	if ofWant, err := Render(want); err != nil || ofWant != second {
		t.Errorf("%s: Go writes the tree its writing must read back as %q (%v), and its reading of its writing %q as %q", name, ofWant, err, written, second)
	}
	if !breaks {
		if second != written {
			t.Errorf("%s: Go writes its reading of %q as %q, want the same writing", name, written, second)
			return second
		}
		return ""
	}
	again, err := Parse(second)
	if err != nil {
		t.Errorf("%s: Go's second writing %q, which Go's reader refuses: %v", name, second, err)
		return second
	}
	if !again.Equal(want) {
		t.Errorf("%s: Go's second writing %q, which Go reads back as%s", name, second, htmlFirstLineDifference(again, want))
	}
	if third, err := Render(again); err != nil || third != second {
		t.Errorf("%s: Go's third writing is %q (%v), its second %q", name, third, err, second)
	}
	if second == written {
		return ""
	}
	return second
}

// readBrowserWritings holds every writing of browser of each row in R1 to the tree the browser
// editor's writers' writing must read back as (checkHTMLFirstLineBrowserWriting), and sets each
// row's verdicts on the browser writers' line: editorR1, from what the live editor writes after
// the probe's text, which the headless engine's writing must give too, and goOpens, whether Go's
// reader refuses that line alone for a block of HTML.
func (g *firstLineGrid) readBrowserWritings(t *testing.T, golden *htmlFirstLineGolden, browser *htmlFirstLineBrowserGolden) {
	t.Helper()
	rests := make(map[[2]int][2]string)
	for index, probe := range g.probes {
		writings := browser.Probes[index]
		for at, follower := range g.followersOf(probe) {
			name := g.rowName(probe, follower)
			live, err := htmlFirstLineRest(writings.Live[at])
			if err != nil {
				t.Errorf("%s, as the live editor writes it: %v", name, err)
			}
			headless, err := htmlFirstLineRest(writings.Headless[at])
			if err != nil {
				t.Errorf("%s, as the headless engine writes it: %v", name, err)
			}
			rests[[2]int{probe.container, follower}] = [2]string{live, headless}
		}
	}
	t.Run("the browser editor's writers", func(t *testing.T) {
		for start := 0; start < len(g.rows); start += htmlFirstLineChunk {
			end := min(start+htmlFirstLineChunk, len(g.rows))
			t.Run(fmt.Sprintf("rows %d to %d", start+1, end), func(t *testing.T) {
				t.Parallel()
				for index := start; index < end; index++ {
					g.readBrowserRow(t, index, &golden.Rows[index], browser.Rows[index], rests)
				}
			})
		}
	})
	const name = "the tree after Enter"
	enter := browser.Enter
	for _, probe := range []struct{ writer, writing string }{{"the live editor", enter.ProbeLive}, {"the headless engine", enter.ProbeHeadless}} {
		rest, err := htmlFirstLineRest(probe.writing)
		if err != nil {
			t.Errorf("%s, as %s writes its probe: %v", name, probe.writer, err)
		} else if !htmlFirstLineR1(false, "</kbd>", rest) {
			t.Errorf("%s: %s writes its probe as %q, whose line from </kbd> on opens no block of HTML", name, probe.writer, probe.writing)
		}
	}
	for _, writing := range []struct{ writer, markdown string }{
		{"the live editor", enter.Live}, {"the live editor, written again,", enter.LiveAgain},
		{"the headless engine", enter.Headless}, {"the headless engine, written again,", enter.HeadlessAgain},
	} {
		if writing.markdown != "" {
			checkHTMLFirstLineBrowserWriting(t, name, writing.writer, writing.markdown, g.enter)
		}
	}
}

// readBrowserRow sets row index's verdicts on the browser writers' line into entry, and holds each
// writing in R1 to its tree: the first writing of each writer, and its writing of the engine's
// reading of that where it differs, which only a row with a soft break or a line feed in text after
// the node may hold.
func (g *firstLineGrid) readBrowserRow(t *testing.T, index int, entry *htmlFirstLineGoldenRow, writings htmlFirstLineBrowserWritings, rests map[[2]int][2]string) {
	t.Helper()
	row := g.rows[index]
	value, container := g.values[row.value], g.containers[row.container]
	var inR1, opens []bool
	for at, follower := range g.followersOf(row) {
		name := g.rowName(row, follower)
		rest := rests[[2]int{row.container, follower}]
		r1 := htmlFirstLineR1(container.taskBox, value.html, rest[0])
		if headless := htmlFirstLineR1(container.taskBox, value.html, rest[1]); headless != r1 {
			t.Errorf("%s: the live editor's line puts the row in R1: %t, the headless engine's: %t", name, r1, headless)
		}
		inR1 = append(inR1, r1)
		opens = append(opens, refusesBlockHTML([]byte(value.html+rest[0])))
		if !r1 {
			continue
		}
		want := g.want(row, follower, true)
		for _, writer := range []struct {
			name, first string
			again       []string
		}{
			{"the live editor", writings.Live[at], writings.LiveAgain},
			{"the headless engine", writings.Headless[at], writings.HeadlessAgain},
		} {
			checkHTMLFirstLineBrowserWriting(t, name, writer.name, writer.first, want)
			if writer.again == nil || writer.again[at] == "" {
				continue
			}
			if !g.followers[follower].breaks {
				t.Errorf("%s: %s writes the engine's reading of %q as %q, want the same writing", name, writer.name, writer.first, writer.again[at])
			}
			checkHTMLFirstLineBrowserWriting(t, name, writer.name+", written again,", writer.again[at], want)
		}
	}
	entry.EditorR1, entry.GoOpens = hardBreakGridHeld(inR1), hardBreakGridHeld(opens)
}

// checkHTMLFirstLineBrowserWriting holds a browser writer's writing to want: Go's reader reads it
// back as want, and ParseForWrite takes it.
func checkHTMLFirstLineBrowserWriting(t *testing.T, name, writer, written string, want *Node) {
	t.Helper()
	if read, err := Parse(written); err != nil {
		t.Errorf("%s: %s writes %q, which Go's reader refuses: %v", name, writer, written, err)
	} else if !read.Equal(want) {
		t.Errorf("%s: %s writes %q, which Go reads back as%s", name, writer, written, htmlFirstLineDifference(read, want))
	}
	if _, err := ParseForWrite(written, nil); err != nil {
		t.Errorf("%s: ParseForWrite refuses %s's writing %q: %v", name, writer, written, err)
	}
}

// R1's rule reads a textblock's first line from its node on as the writer writes it: a block of
// HTML opens there in the browser editor's parser (htmlFlowKind) or in Go's reader, goldmark's own
// included (refusesBlockHTML), and no task item's box stands before the node. What a writer writes
// after the node is what it writes after a probe's text there (htmlFirstLineRest).
func TestTheFirstLineRuleJudgesTheLineAsEachWriterWritesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value, rest   string
		taskBox, want bool
		why           string
	}{
		{"<kbd>", "", false, true, "a lone tag opens a block of kind 7"},
		{"<kbd>", " tail", false, false, "text after a lone tag on its line keeps it from opening one"},
		{"<kbd>", " next", false, false, "Go's soft break, a space, keeps a lone tag from opening one"},
		{"<kbd>", "\\", false, false, "a hard break's backslash keeps a lone tag from opening one"},
		{"<span data-proof=\"comment\">", "", false, true, "a span alone on its line is a lone tag"},
		{"<div>", " tail", false, true, "a block-level tag opens a block of kind 6 whatever follows it"},
		{"<div", " tail", false, true, "a block-level name a space ends opens a block of kind 6"},
		{"<div", "\\", false, false, "a block-level name a backslash ends opens none"},
		{"<div", "**bold** tail", false, false, "a block-level name a star ends opens none"},
		{"<!X", "<i>", false, true, "a declaration opens a block of kind 4 whatever follows it"},
		{"<meta>", "", false, true, "goldmark alone opens a block on meta"},
		{"<script/>", "", false, true, "goldmark alone opens a block on a raw name /> ends"},
		{"<kbd>Ctrl</kbd>", "", false, false, "a tag with more than spaces after it is no lone tag"},
		{"<div>", "", true, false, "a task item's box stands before the node"},
	} {
		if got := htmlFirstLineR1(row.taskBox, row.value, row.rest); got != row.want {
			t.Errorf("htmlFirstLineR1(%t, %q, %q) = %t, want %t: %s", row.taskBox, row.value, row.rest, got, row.want, row.why)
		}
	}
	for _, row := range []struct{ writing, rest string }{
		{"- Q tail\n- Charlie\n", " tail"},
		{"> Q\\\n> next\n> ===\n", "\\"},
		{"Q\n\nAfter\n", ""},
		{"* Q\n  next\n", ""},
	} {
		if rest, err := htmlFirstLineRest(row.writing); err != nil || rest != row.rest {
			t.Errorf("htmlFirstLineRest(%q) = %q (%v), want %q", row.writing, rest, err, row.rest)
		}
	}
	if rest, err := htmlFirstLineRest("Q Q\n"); err == nil {
		t.Errorf("htmlFirstLineRest(%q) = %q, want an error for a writing holding the probe's text twice", "Q Q\n", rest)
	}
}

// htmlFirstLineControl is a comparisonFixtures entry of testdata/html-first-line.json, in the shape
// gen/compare-writers.ts reads: a name and a document.
type htmlFirstLineControl struct {
	Name   string    `json:"name"`
	PMJSON *jsonNode `json:"pm_json"`
}

// htmlFirstLineControls are the shapes outside R1 that keep main's bytes in every writer and main's
// reading or refusal in both readers: HTML in the middle of a line; HTML after a hard break; a
// value holding a line feed, and one holding a carriage return; the first paragraph of a task item,
// an ATX heading of level 3 and a table cell opening with each value the grid holds in every
// container; a paragraph of the one atom `<kbd>Ctrl</kbd>`, whose line opens no block; and each
// mark span in the middle of a line.
func htmlFirstLineControls(t *testing.T, g *firstLineGrid) []htmlFirstLineControl {
	t.Helper()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	var controls []htmlFirstLineControl
	add := func(name, markdown string, children ...*Node) {
		tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", name, markdown, err)
		}
		path, found := htmlFirstLinePlaceholderPath(tree)
		if !found {
			t.Fatalf("%s: %q does not read with the text PHX once, opening a paragraph or a heading", name, markdown)
		}
		textblock := nodeAtPath(tree, path)
		textblock.Children = slices.Concat(children, textblock.Children[1:])
		if err := tree.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		controls = append(controls, htmlFirstLineControl{Name: name, PMJSON: tree.toJSON()})
	}
	const paragraph = "PHX\n\nAfter\n"
	add("html-first-line-mid-line", paragraph, text("x "), htmlFirstLineNode("<div>"), text(" y"))
	add("html-first-line-after-a-hard-break", paragraph, text("x"), hardBreak, htmlFirstLineNode("<div>"))
	add("html-first-line-value-holding-a-line-feed", paragraph, htmlFirstLineNode("<div>\nx"))
	add("html-first-line-value-holding-a-carriage-return", paragraph, htmlFirstLineNode("<div>\rx"))
	add("html-first-line-one-atom-opening-no-block", paragraph, htmlFirstLineNode("<kbd>Ctrl</kbd>"))
	count := 0
	for _, value := range g.values {
		if !value.every {
			continue
		}
		count++
		add(fmt.Sprintf("html-first-line-task-item-first-paragraph-%02d", count), "- [ ] PHX\n  - [ ] Bravo\n- [ ] Charlie\n", htmlFirstLineNode(value.html))
		add(fmt.Sprintf("html-first-line-atx-heading-%02d", count), "### PHX\n\nAfter\n", htmlFirstLineNode(value.html))
		add(fmt.Sprintf("html-first-line-table-cell-%02d", count), "| a |\n| --- |\n| PHX |\n\nAfter\n", htmlFirstLineNode(value.html))
	}
	count = 0
	for _, span := range readHTMLMarkSpans(t) {
		if !span.MarkSpan {
			continue
		}
		count++
		add(fmt.Sprintf("html-first-line-mid-line-mark-span-%02d", count), paragraph, text("x "), htmlFirstLineNode(span.HTML), text(" y"))
	}
	return controls
}

// testdata/html-first-line.json's comparisonFixtures are the shapes outside R1
// (htmlFirstLineControls), in the shape gen/compare-writers.ts reads, which compares each writer's
// writing of them at two checkouts; -update writes the file, and the test fails where it differs.
// The one atom `<kbd>Ctrl</kbd>` stands among them because its line opens no block of HTML.
func TestTheHTMLFirstLineControlsAreShapesOutsideTheRule(t *testing.T) {
	t.Parallel()
	if htmlFirstLineR1(false, "<kbd>Ctrl</kbd>", "") {
		t.Error("the line <kbd>Ctrl</kbd> opens a block of HTML, so its control is no shape outside R1")
	}
	controls := htmlFirstLineControls(t, htmlFirstLineGrid(t))
	var encoded bytes.Buffer
	encoded.WriteString("{\n  \"comparisonFixtures\": [\n")
	encodeHardBreakGridLines(t, &encoded, controls)
	encoded.WriteString("  ]\n}\n")
	if *updateGoldens {
		if err := os.WriteFile(htmlFirstLineControlsPath, encoded.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", htmlFirstLineControlsPath, err)
		}
		return
	}
	committed, err := os.ReadFile(htmlFirstLineControlsPath)
	if err != nil {
		t.Fatalf("read %s: %v (run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`)", htmlFirstLineControlsPath, err, t.Name())
	}
	if !bytes.Equal(committed, encoded.Bytes()) {
		t.Errorf("%s differs from the controls this build computes: run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`", htmlFirstLineControlsPath, t.Name())
	}
}
