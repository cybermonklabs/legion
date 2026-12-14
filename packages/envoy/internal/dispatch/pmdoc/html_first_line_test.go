package pmdoc

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// htmlFirstLineChunk is how many rows of the grid each subtest checks, so that the rows are checked
// side by side and each failure names its subtest's rows.
const htmlFirstLineChunk = 100

// The grid holds each member its rule names: every single-line value of hardBreakGridValues, at the
// top level; one value of each kind of block of HTML and of goldmark's own, the original inputs'
// kept values `</pre>`, `<pre>` and `<script>`, each composite and unclosed value, and each span of
// testdata/html-mark-spans.json, in every container; the unclosed values goldmark alone opens a
// block on, the two lines goldmark's type 7 excludes, the slash controls and the reader-dependent
// values at the top level; every value before every follower; and each following block in every
// container. Its containers are a paragraph at the top level, in a quote, in a footnote
// definition, in each typed block of the schema, and the first and a later paragraph of bullet,
// ordered and task items, nested too, before a sublist, a sibling item and another paragraph, and a
// heading of level 1 and of level 2 that holds a hard break at the top level, in a quote and in a
// bullet item. Each is a written container: Go's reader reads Go's writing of its probe before each
// follower, ParseForWrite takes it but in a plan role, which this build refuses with
// htmlFirstLineUnwritable alone, and each display read draws it as Parse reads it. The tree after
// Enter is the reported document split before `</kbd>`.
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
			kinds[int(htmlFlowKind(html, 0))] = true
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
		for _, html := range htmlFirstLineGuardedOriginals {
			holds(t, html, keptHTML, true)
		}
		for _, list := range []struct {
			class  htmlFirstLineClass
			values []string
		}{{compositeHTML, htmlFirstLineComposites}, {unclosedHTML, htmlFirstLineUnclosed}} {
			for _, html := range list.values {
				holds(t, html, list.class, true)
				if !htmlFirstLineGoOpens(html) {
					t.Errorf("%q, a value of the %s class, opens no block of HTML in Go's reader alone on its line", html, list.class)
				}
			}
		}
		for _, value := range htmlFirstLineGoldmarkUnclosed {
			holds(t, value.html, unclosedHTML, false)
			if kind := htmlFlowKind(value.html, 0); kind != 0 || !refusesBlockHTML([]byte(value.html)) {
				t.Errorf("%q opens a block of HTML of kind %d in the browser editor's parser, and Go's reader refuses it: %t; want goldmark's alone", value.html, kind, refusesBlockHTML([]byte(value.html)))
			}
			if followed := htmlFirstLineGoOpens(value.html + " x"); followed == value.aloneOnly {
				t.Errorf("%q opens a block of HTML with text after it on its line: %t, want %t", value.html, followed, !value.aloneOnly)
			}
		}
		for _, html := range htmlFirstLineGoldmarkExclusions {
			holds(t, html, keptHTML, false)
			if htmlFirstLineGoOpens(html) {
				t.Errorf("%q, an exclusion of goldmark's type 7, opens a block of HTML alone on its line", html)
			}
		}
		for _, html := range htmlFirstLineSlashControls {
			holds(t, html, keptHTML, false)
		}
		for _, edge := range htmlFirstLineReaderEdges {
			holds(t, edge.html, edge.class, false)
		}
		spans := readHTMLMarkSpans(t)
		recognizers := make(map[string]bool)
		for _, span := range spans {
			if span.MarkSpan != (len(span.TakenBy) > 0) {
				t.Errorf("%s: %q is a mark span: %t, but its recognizers are %q", htmlMarkSpansPath, span.HTML, span.MarkSpan, span.TakenBy)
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
			listed := map[htmlFirstLineClass]bool{
				compositeHTML: slices.Contains(htmlFirstLineComposites, value.html),
				unclosedHTML: slices.Contains(htmlFirstLineUnclosed, value.html) ||
					slices.ContainsFunc(htmlFirstLineGoldmarkUnclosed, func(goldmark htmlFirstLineGoldmarkValue) bool { return goldmark.html == value.html }),
				markSpanHTML: slices.ContainsFunc(spans, func(span htmlMarkSpanEntry) bool { return span.MarkSpan && span.HTML == value.html }),
				readerDependentHTML: slices.ContainsFunc(htmlFirstLineReaderEdges, func(edge struct {
					html  string
					class htmlFirstLineClass
				}) bool {
					return edge.class == readerDependentHTML && edge.html == value.html
				}),
			}
			if value.class != keptHTML && !listed[value.class] {
				t.Errorf("%q is in the class %q, and no list of that class holds it", value.html, value.class)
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
		for _, probe := range g.probes {
			place := htmlFirstLinePlaceOf(g.containers[probe.container])
			planRole := slices.ContainsFunc(place.chain, func(node *Node) bool { return node.Type == "plan_role" })
			for _, follower := range g.followersOf(probe) {
				name := g.rowName(probe, follower)
				written, err := Render(g.probeTree(probe.container, follower))
				if err != nil {
					t.Errorf("%s: Go's Render: %v", name, err)
					continue
				}
				read, err := Parse(written)
				if err != nil {
					t.Errorf("%s: Go writes %q, which Go's reader refuses: %v", name, written, err)
					continue
				}
				verdict := htmlFirstLineVerdictOf(written, read)
				if verdict.WriteRefusal != "" && !(planRole && verdict.WriteRefusal == htmlFirstLineUnwritable) {
					t.Errorf("%s: ParseForWrite refuses Go's writing %q: %s", name, written, verdict.WriteRefusal)
				}
				for index, display := range htmlFirstLineDisplayModes {
					if !verdict.Displays[index] {
						t.Errorf("%s: ReadForDisplay in %s draws Go's writing %q otherwise than Parse reads it", name, display.name, written)
					}
				}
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
		// A following block stands at the deepest place where the tree validates and Go's writing
		// reads with the block there, and shallower only in a typed block, where that place's probe
		// is no written container's.
		for _, container := range g.containers {
			if container.block < 0 || container.depth == container.firstDepth {
				continue
			}
			chain := htmlFirstLinePlaceOf(g.containers[container.base]).chain
			typed := slices.ContainsFunc(chain, func(node *Node) bool {
				_, typed := typedBlock(node.Type)
				return typed
			})
			if container.depth > container.firstDepth || !typed {
				t.Errorf("%s: the block stands after depth %d of its textblock's path, and validates and reads back first after depth %d: only a typed block's container moves it, and only shallower", container.name, container.depth, container.firstDepth)
			}
		}
	})

	// A container with a following block is the reading of Go's writing of it, but one: in a quote
	// before a list, the following ordered list is spread, which htmlFirstLineProbeInputs says. The
	// subtest pins that combination, the field and its value apart from that list, with the probe's
	// writings that chose it, and holds every other container's input to the reading.
	t.Run("probe inputs", func(t *testing.T) {
		pinned := struct {
			base, block, container   string
			written, chosen, browser string
		}{
			base:      "in a quote before a list",
			block:     "a list",
			container: "in a quote before a list, before a list",
			written:   "> Q\n>\n> 1. Following\n> - After\n",
			chosen:    "> Q\n>\n> 1. Following\n>\n> - After\n",
			browser:   "> Q\n>\n> 1. Following\n>\n> * After\n",
		}
		if want := []htmlFirstLineProbeInput{{base: pinned.base, block: pinned.block, spread: true}}; !slices.Equal(htmlFirstLineProbeInputs, want) {
			t.Errorf("htmlFirstLineProbeInputs holds %+v, want %+v alone", htmlFirstLineProbeInputs, want)
		}
		found := false
		for index, container := range g.containers {
			if container.block < 0 {
				continue
			}
			tree := cloneNode(container.tree)
			if container.name == pinned.container {
				found = true
				following, read := container.following(container.tree), container.following(container.written)
				if base, block := g.containers[container.base].name, htmlFirstLineBlocks[container.block].name; base != pinned.base || block != pinned.block || following.Type != "ordered_list" {
					t.Errorf("%s: is %s before %s, its following block of type %s, want %s before %s, an ordered list", container.name, base, block, following.Type, pinned.base, pinned.block)
				}
				if value, held := listSpread(following).Get(); !held || !value {
					t.Errorf("%s: its following list is not spread", container.name)
				}
				readSpread := listSpread(read)
				if value, held := readSpread.Get(); held && value {
					t.Errorf("%s: the reading of Go's writing of it holds a spread following list already, so its input sets no field", container.name)
				}
				setListSpread(container.following(tree), readSpread)
				readProbe := htmlFirstLineProbeOf(firstLineContainer{tree: container.written, path: container.path})
				if written, err := Render(readProbe); err != nil || written != pinned.written {
					t.Errorf("%s: Go writes the probe with the reading's spread as %q (%v), measured %q", container.name, written, err, pinned.written)
				}
				if written, err := Render(htmlFirstLineProbeOf(container)); err != nil || written != pinned.chosen {
					t.Errorf("%s: Go writes its probe as %q (%v), measured with spread true %q", container.name, written, err, pinned.chosen)
				}
				if read, err := Parse(pinned.browser); err != nil || !read.Equal(htmlFirstLineProbeOf(container)) || read.Equal(readProbe) {
					t.Errorf("%s: Go's reader reads the browser editor's writing of the probe %q otherwise than as its probe with spread true (%v)", container.name, pinned.browser, err)
				}
			}
			if !tree.EqualWithBlockIDs(container.written) {
				t.Errorf("%s: its input differs from the reading of Go's writing of it in a field this test pins for no container:%s", container.name, htmlFirstLineDifference(tree, container.written))
			}
			for _, follower := range g.followersOf(g.probes[index]) {
				name := g.rowName(g.probes[index], follower)
				probe := g.probeTree(index, follower)
				written, err := Render(probe)
				if err != nil {
					t.Errorf("%s: Go's Render: %v", name, err)
					continue
				}
				read, err := Parse(written)
				if err != nil {
					t.Errorf("%s: Go writes %q, which Go's reader refuses: %v", name, written, err)
					continue
				}
				if !read.Equal(probe) {
					t.Errorf("%s: Go writes the probe as %q, which Go reads back as%s", name, written, htmlFirstLineDifference(read, probe))
				}
				if again, err := Render(read); err != nil || again != written {
					t.Errorf("%s: Go writes the probe as %q, and its reading as %q (%v)", name, written, again, err)
				}
			}
		}
		if !found {
			t.Errorf("the grid holds no container %s", pinned.container)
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

	t.Run("the tree after Enter", func(t *testing.T) {
		before, err := Parse(htmlFirstLineEnterInput)
		if err != nil {
			t.Fatalf("Parse(%q): %v", htmlFirstLineEnterInput, err)
		}
		if joined := htmlFirstLineJoinedBack(t, g.enter); !before.Equal(joined) {
			t.Errorf("the tree after Enter, its second item joined back onto its first, is not the tree of %q:%s", htmlFirstLineEnterInput, htmlFirstLineDifference(joined, before))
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

// htmlFirstLineVerdictAt is a list of verdicts as the goldens hold it (hardBreakGridHeld), read
// back: the verdict at the follower at.
func htmlFirstLineVerdictAt(verdicts any, at int) bool {
	switch held := verdicts.(type) {
	case bool:
		return held
	case []any:
		value, _ := held[at].(bool)
		return value
	case []bool:
		return held[at]
	}
	return false
}

// htmlFirstLineProbeWriting is what a writer's writing of a probe judges the rows in the same
// container before the same follower by: what the writer writes after the probe's text on its line
// (htmlFirstLineRest), and the verdict on the writing, which each row's guarded writing must answer
// too.
type htmlFirstLineProbeWriting struct {
	rest    string
	verdict htmlFirstLineVerdict
}

func htmlFirstLineProbeWritingOf(writing string) (htmlFirstLineProbeWriting, error) {
	rest, err := htmlFirstLineRest(writing)
	if err != nil {
		return htmlFirstLineProbeWriting{}, err
	}
	read, err := Parse(writing)
	if err != nil {
		return htmlFirstLineProbeWriting{rest: rest}, fmt.Errorf("Go's reader refuses %q: %w", writing, err)
	}
	return htmlFirstLineProbeWriting{rest: rest, verdict: htmlFirstLineVerdictOf(writing, read)}, nil
}

// htmlFirstLineWriterProbes is the probe writing of Go's writer, the live editor and the headless
// engine, in that order, by container and follower.
type htmlFirstLineWriterProbes map[[2]int][3]htmlFirstLineProbeWriting

// htmlFirstLineHeads is the three writers, in the order of htmlFirstLineWriterProbes.
var htmlFirstLineHeads = [3]string{"Go's writer", "the live editor", "the headless engine"}

// Each writer keeps a paragraph, or a heading of level 1 or 2 that holds a hard break, whose first
// line opens with an html node that would open a block of HTML: Go's Render, the live Proof
// editor's getMarkdown and the headless engine's writer each write every row of the grid. A
// writer's row is guarded where that writer's line - the value, then what the writer writes after a
// probe's text there - would open a block of HTML in either reader (Go's reader, htmlFirstLineGoOpens,
// and the engine's own reading of the line, which the browser golden records), no task item's box
// stands before the node, the value is no mark span, and the writer's own reader reads `[]()` and
// the value as one html node of that value (htmlFirstLineGoKeeps, and the browser golden's keeps).
//
// Each guarded writing is main's writing with `[]()` before the node and no other byte changed
// (testdata/html-first-line-main.json and testdata/html-first-line-main-browser.json), and both
// readers read it back as the row's tree, with only a soft break or a line feed in text after the
// node read as each writer writes it (firstLineGrid.want); ParseForWrite answers each writing as
// it answers that writer's probe, and reads each writing it takes back as the same tree; the display
// reads answer Go's writing as they answer its probe's; and each writer writes its reading again as
// it is, or, after a soft break or a line feed in text, writes that second writing again as it is.
// Every other writing is main's, byte for byte: a composite, unclosed or mark-span value, a line
// that opens no block, and a value the writer's own reader does not keep. A reader-dependent row's
// guarded writing, which its own reader keeps and the other reader reads otherwise, fails the
// subtest of those rows; each reading of every writing of such a row is recorded in the goldens
// (outlines). The tree after Enter is guarded in every writer.
//
// The rows are the golden htmlFirstLineGridPath: -update writes it, and the test fails where it
// differs from what it computes, where the browser golden or the pins are missing or were written
// from other inputs (html_first_line_grid_test.go says in which order to write them).
func TestEachWriterKeepsABlockThatOpensWithHTML(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden, goProbes := g.goldenWritten(t)
	enterProbe := htmlFirstLineEnterProbe(t, g.enter)

	browser, err := readHTMLFirstLineBrowserGolden(golden)
	var pins htmlFirstLineMainPins
	var browserPins htmlFirstLineBrowserPins
	if err == nil {
		err = readHTMLFirstLinePins(htmlFirstLineMainPath, golden.Inputs, &pins)
	}
	if err == nil {
		err = readHTMLFirstLinePins(htmlFirstLineMainBrowserPath, golden.Inputs, &browserPins)
	}
	if err != nil {
		t.Errorf("%v: write the files in the order html_first_line_grid_test.go gives", err)
	} else {
		golden.EditorVerdicts = true
		probes := g.writerProbes(t, golden, browser, goProbes)
		check := htmlFirstLineCheck{g: g, golden: golden, browser: browser, pins: &pins, browserPins: &browserPins, probes: probes}
		readerDependent := func(index int) bool { return g.values[g.rows[index].value].class == readerDependentHTML }
		t.Run("rows", func(t *testing.T) {
			for start := 0; start < len(g.rows); start += htmlFirstLineChunk {
				end := min(start+htmlFirstLineChunk, len(g.rows))
				t.Run(fmt.Sprintf("rows %d to %d", start+1, end), func(t *testing.T) {
					t.Parallel()
					for index := start; index < end; index++ {
						if !readerDependent(index) {
							check.row(t, index)
						}
					}
				})
			}
		})
		t.Run("reader-dependent rows", func(t *testing.T) {
			for index := range g.rows {
				if readerDependent(index) {
					check.row(t, index)
				}
			}
		})
		check.enter(t, enterProbe)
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

// goldenWritten is the Go golden with Go's reader's verdict on each value after `[]()` (goKeeps)
// and Go's writing of each probe, row, the tree after Enter and its probe, and each original
// input, with Go's writing of each probe by container and follower.
func (g *firstLineGrid) goldenWritten(t *testing.T) (*htmlFirstLineGolden, map[[2]int]htmlFirstLineProbeWriting) {
	t.Helper()
	golden := g.golden(t)
	for index, value := range g.values {
		golden.Values[index].GoKeeps = htmlFirstLineGoKeeps(value.html)
	}
	goProbes := g.writeProbesWithGo(t, golden)
	for index, row := range g.rows {
		entry := &golden.Rows[index]
		for _, follower := range g.followersOf(row) {
			entry.Markdown = append(entry.Markdown, htmlFirstLineWriting(Render(g.rowTree(row, follower))))
		}
	}
	golden.Enter.Probe = htmlFirstLineWriting(Render(htmlFirstLineEnterProbe(t, g.enter)))
	golden.Enter.Markdown = htmlFirstLineWriting(Render(g.enter))
	for index, original := range readHTMLFirstLineOriginals(t) {
		golden.Originals[index] = htmlFirstLineWriting(Render(original.tree))
	}
	return golden, goProbes
}

// writeProbesWithGo writes each probe with Go into golden, and answers Go's writing of each, by
// container and follower.
func (g *firstLineGrid) writeProbesWithGo(t *testing.T, golden *htmlFirstLineGolden) map[[2]int]htmlFirstLineProbeWriting {
	t.Helper()
	probes := make(map[[2]int]htmlFirstLineProbeWriting)
	for index, probe := range g.probes {
		entry := &golden.Probes[index]
		for _, follower := range g.followersOf(probe) {
			name := g.rowName(probe, follower)
			written, err := Render(g.probeTree(probe.container, follower))
			if err != nil {
				t.Errorf("%s: Go's Render: %v", name, err)
			}
			entry.Markdown = append(entry.Markdown, written)
			writing, err := htmlFirstLineProbeWritingOf(written)
			if err != nil {
				t.Errorf("%s, as Go writes it: %v", name, err)
			}
			probes[[2]int{probe.container, follower}] = writing
		}
	}
	return probes
}

// writerProbes is every writer's probe writing (htmlFirstLineWriterProbes). Each writer's writing
// of the probe of a container with a following block must read back as the probe in Go's reader,
// and in the engine (the browser golden's settled verdicts are held for rows, and the Bun test
// holds the probes).
func (g *firstLineGrid) writerProbes(t *testing.T, golden *htmlFirstLineGolden, browser *htmlFirstLineBrowserGolden, goProbes map[[2]int]htmlFirstLineProbeWriting) htmlFirstLineWriterProbes {
	t.Helper()
	probes := make(htmlFirstLineWriterProbes)
	for index, probe := range g.probes {
		writings := browser.Probes[index]
		for at, follower := range g.followersOf(probe) {
			name := g.rowName(probe, follower)
			key := [2]int{probe.container, follower}
			entry := [3]htmlFirstLineProbeWriting{goProbes[key]}
			for writer, writing := range [][]string{writings.Live, writings.headless()} {
				read, err := htmlFirstLineProbeWritingOf(writing[at])
				if err != nil {
					t.Errorf("%s, as %s writes it: %v", name, htmlFirstLineHeads[writer+1], err)
				}
				entry[writer+1] = read
				if g.containers[probe.container].block < 0 {
					continue
				}
				if read, err := Parse(writing[at]); err != nil || !read.Equal(g.probeTree(probe.container, follower)) {
					t.Errorf("%s: %s writes the probe as %q, which Go reads otherwise than the probe (%v)", name, htmlFirstLineHeads[writer+1], writing[at], err)
				}
			}
			probes[key] = entry
		}
	}
	return probes
}

// htmlFirstLineCheck holds each row's writings to what the guard owes them.
type htmlFirstLineCheck struct {
	g           *firstLineGrid
	golden      *htmlFirstLineGolden
	browser     *htmlFirstLineBrowserGolden
	pins        *htmlFirstLineMainPins
	browserPins *htmlFirstLineBrowserPins
	probes      htmlFirstLineWriterProbes
}

// row checks row index and sets its verdicts and readings in the Go golden.
func (c htmlFirstLineCheck) row(t *testing.T, index int) {
	t.Helper()
	g, row := c.g, c.g.rows[index]
	entry, written := &c.golden.Rows[index], c.browser.Rows[index]
	value, container := g.values[row.value], g.containers[row.container]
	markSpan := value.class == markSpanHTML
	keeps := [3]bool{c.golden.Values[row.value].GoKeeps, c.browser.Keeps[row.value], c.browser.Keeps[row.value]}
	var goR1, editorR1 []bool
	var again [3][]string
	var mains, readings, outlines [3][]string
	for at, follower := range g.followersOf(row) {
		name := fmt.Sprintf("row %d, %s", index+1, g.rowName(row, follower))
		probes := c.probes[[2]int{row.container, follower}]
		writings := [3]string{entry.Markdown[at], written.Live[at], written.headless()[at]}
		opens := [3]any{written.Opens.Go, written.Opens.Live, written.Opens.Headless}
		backs := [3]any{written.Back.Go, written.Back.Live, written.Back.Headless}
		var r1 [3]bool
		for writer := range writings {
			line := value.html + probes[writer].rest
			engineOpens := htmlFirstLineVerdictAt(opens[writer], at)
			if port := htmlFlowKind(line, 0) != 0; port != engineOpens {
				t.Errorf("%s: Go's port of the browser editor's parser opens a block of HTML on %s's line %q: %t, and the engine: %t", name, htmlFirstLineHeads[writer], line, port, engineOpens)
			}
			r1[writer] = !container.taskBox && (htmlFirstLineGoOpens(line) || engineOpens)
			switch {
			case r1[writer] && value.class == keptHTML && !keeps[writer]:
				t.Errorf("%s: %q is a kept value on a line that would open a block of HTML, and %s's reader does not read it after []() as one html node of it", name, value.html, htmlFirstLineHeads[writer])
			case r1[writer] && (value.class == compositeHTML || value.class == unclosedHTML) && keeps[writer]:
				t.Errorf("%q is a %s value, and %s's reader reads it after []() as one html node of it", value.html, value.class, htmlFirstLineHeads[writer])
			}
		}
		if r1[1] != r1[2] {
			t.Errorf("%s: the live editor's line puts the row in R1: %t, the headless engine's: %t", name, r1[1], r1[2])
		}
		goR1, editorR1 = append(goR1, r1[0]), append(editorR1, r1[1])
		breaks := g.followers[follower].breaks
		for writer, writing := range writings {
			second := ""
			guarded := r1[writer] && !markSpan && keeps[writer]
			if !guarded {
				mains[writer] = append(mains[writer], writing)
			} else {
				deguarded, found := htmlFirstLineDeguarded(writing, value.html)
				if !found {
					t.Errorf("%s: %s's line would open a block of HTML, and it writes %q, with no []() right before the node", name, htmlFirstLineHeads[writer], writing)
					deguarded = writing
				}
				mains[writer] = append(mains[writer], deguarded)
				if value.class == keptHTML || value.class == readerDependentHTML {
					if !htmlFirstLineVerdictAt(backs[writer], at) {
						t.Errorf("%s: %s writes %q, which the engine reads otherwise than the row's tree", name, htmlFirstLineHeads[writer], writing)
					}
					if writer == 0 {
						second = checkHTMLFirstLineGoWriting(t, name, writing, g.want(row, follower, false), breaks, probes[0].verdict)
					} else {
						c.checkBrowserWriting(t, name, index, writer, at, writing, g.want(row, follower, true), breaks, probes[writer].verdict.WriteRefusal)
					}
				}
			}
			if writer == 0 {
				again[0] = append(again[0], second)
			}
			readings[writer] = append(readings[writer], htmlFirstLineReading(writing))
			if value.class == readerDependentHTML {
				outlines[writer] = append(outlines[writer], htmlFirstLineReadOutline(writing))
			}
		}
	}
	entry.R1, entry.EditorR1 = hardBreakGridHeld(goR1), hardBreakGridHeld(editorR1)
	if slices.ContainsFunc(again[0], func(writing string) bool { return writing != "" }) {
		entry.Again = again[0]
	}
	entry.Read = &htmlFirstLineWriters{Go: htmlFirstLineDigest(readings[0]), Live: htmlFirstLineDigest(readings[1]), Headless: htmlFirstLineDigest(readings[2])}
	if value.class == readerDependentHTML {
		entry.Outlines = &htmlFirstLineOutlines{Go: outlines[0], Live: outlines[1], Headless: outlines[2]}
	}
	pinned := [3]string{c.pins.Rows[index], c.browserPins.Live.Rows[index], c.browserPins.Headless.Rows[index]}
	for writer := range pinned {
		if htmlFirstLineDigest(mains[writer]) != pinned[writer] {
			t.Errorf("row %d, %q %s: %s's writings, each guarded one without its []() before the node, are not main's: %q", index+1, value.html, container.name, htmlFirstLineHeads[writer], mains[writer])
		}
	}
}

// checkBrowserWriting holds a browser writer's guarded writing of a kept value: Go's reader reads it
// back as want and ParseForWrite answers it as it answers that writer's probe, and the writer writes
// the engine's reading of it as it is, or, after a soft break or a line feed in text, one second
// writing that the engine reads back and the writer writes again as it is (settled).
func (c htmlFirstLineCheck) checkBrowserWriting(t *testing.T, name string, index, writer, at int, written string, want *Node, breaks bool, refusal string) {
	t.Helper()
	checkHTMLFirstLineBrowserWriting(t, name, htmlFirstLineHeads[writer], written, want, refusal)
	row := c.browser.Rows[index]
	againList, settled := row.LiveAgain, row.Settled.Live
	if writer == 2 {
		againList, settled = row.HeadlessAgain, row.Settled.Headless
	}
	if againList == nil || againList[at] == "" {
		return
	}
	if !breaks {
		t.Errorf("%s: %s writes the engine's reading of %q as %q, want the same writing", name, htmlFirstLineHeads[writer], written, againList[at])
		return
	}
	if !htmlFirstLineVerdictAt(settled, at) {
		t.Errorf("%s: %s writes the engine's reading of %q as %q, which the engine reads otherwise than the tree or the writer writes otherwise again", name, htmlFirstLineHeads[writer], written, againList[at])
	}
}

// enter checks the tree after Enter, which every writer's line puts in R1 and every writer guards.
func (c htmlFirstLineCheck) enter(t *testing.T, enterProbe *Node) {
	t.Helper()
	const name, value = "the tree after Enter", "</kbd>"
	enter, browser := c.golden.Enter, c.browser.Enter
	at := slices.IndexFunc(c.g.values, func(candidate firstLineValue) bool { return candidate.html == value })
	if at < 0 || !c.golden.Values[at].GoKeeps || !c.browser.Keeps[at] {
		t.Fatalf("%s: a reader does not keep %s after []()", name, value)
	}
	probeWritings := [3]string{enter.Probe, browser.ProbeLive, browser.ProbeHeadless}
	writings := [3]string{enter.Markdown, browser.Live, browser.Headless}
	opens := [3]bool{browser.Opens.Go, browser.Opens.Live, browser.Opens.Headless}
	backs := [3]bool{browser.Back.Go, browser.Back.Live, browser.Back.Headless}
	pinned := [3]string{c.pins.Enter, c.browserPins.Live.Enter, c.browserPins.Headless.Enter}
	againWritings := [3]string{"", browser.LiveAgain, browser.HeadlessAgain}
	for writer := range writings {
		probe, err := htmlFirstLineProbeWritingOf(probeWritings[writer])
		if err != nil {
			t.Errorf("%s, as %s writes its probe: %v", name, htmlFirstLineHeads[writer], err)
			continue
		}
		if line := value + probe.rest; !htmlFirstLineGoOpens(line) && !opens[writer] {
			t.Errorf("%s: %s writes its probe as %q, whose line from %s on opens no block of HTML in either reader", name, htmlFirstLineHeads[writer], probeWritings[writer], value)
		}
		deguarded, found := htmlFirstLineDeguarded(writings[writer], value)
		if !found || deguarded != pinned[writer] {
			t.Errorf("%s: %s writes %q, want main's %q with []() before %s", name, htmlFirstLineHeads[writer], writings[writer], pinned[writer], value)
		}
		if !backs[writer] {
			t.Errorf("%s: %s writes %q, which the engine reads otherwise than the tree", name, htmlFirstLineHeads[writer], writings[writer])
		}
		if writer == 0 {
			checkHTMLFirstLineGoWriting(t, name, writings[0], c.g.enter, false, probe.verdict)
			continue
		}
		checkHTMLFirstLineBrowserWriting(t, name, htmlFirstLineHeads[writer], writings[writer], c.g.enter, probe.verdict.WriteRefusal)
		if againWritings[writer] != "" {
			t.Errorf("%s: %s writes the engine's reading of %q as %q, want the same writing", name, htmlFirstLineHeads[writer], writings[writer], againWritings[writer])
		}
	}
	if written, err := Render(enterProbe); err != nil || written != enter.Probe {
		t.Errorf("%s: Go writes its probe as %q (%v), and the golden holds %q", name, written, err, enter.Probe)
	}
}

// checkHTMLFirstLineGoWriting holds Go's guarded writing to its tree: Go's reader reads it back as
// want; ParseForWrite answers it as it answers probe, Go's writing of the row's probe, and where it
// takes it reads it back as want; the display reads answer it as they answer probe; and Go writes
// its reading and want itself as the writing, or, where a soft break or a line feed in text follows
// the node (breaks), as one writing that reads back as want and that Go writes again as it is. It
// answers Go's writing of its reading where that is not the writing, and "" where it is.
func checkHTMLFirstLineGoWriting(t *testing.T, name, written string, want *Node, breaks bool, probe htmlFirstLineVerdict) string {
	t.Helper()
	read, err := Parse(written)
	if err != nil {
		t.Errorf("%s: Go writes %q, which Go's reader refuses: %v", name, written, err)
		return ""
	}
	if !read.Equal(want) {
		t.Errorf("%s: Go writes %q, which Go reads back as%s", name, written, htmlFirstLineDifference(read, want))
	}
	strict, err := ParseForWrite(written, nil)
	if errorText(err) != probe.WriteRefusal {
		t.Errorf("%s: ParseForWrite answers Go's writing %q with the refusal %q, and its probe's with %q", name, written, errorText(err), probe.WriteRefusal)
	} else if err == nil && !strict.Equal(want) {
		t.Errorf("%s: Go writes %q, which ParseForWrite reads back as%s", name, written, htmlFirstLineDifference(strict, want))
	}
	for index, display := range htmlFirstLineDisplayModes {
		shown, parsed := ReadForDisplay(written, display.mode), displayModeSteps(cloneNode(read), display.mode)
		if drawn := shown.Equal(parsed); drawn != probe.Displays[index] {
			t.Errorf("%s: ReadForDisplay in %s draws Go's writing %q as Parse reads it: %t, and its probe's: %t:%s", name, display.name, written, drawn, probe.Displays[index], htmlFirstLineDifference(shown, parsed))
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

// checkHTMLFirstLineBrowserWriting holds a browser writer's writing to want: Go's reader reads it
// back as want, and ParseForWrite answers it with probe, its answer to that writer's writing of the
// row's probe ("" where it takes it), and where it takes it reads it back as want.
func checkHTMLFirstLineBrowserWriting(t *testing.T, name, writer, written string, want *Node, probe string) {
	t.Helper()
	if read, err := Parse(written); err != nil {
		t.Errorf("%s: %s writes %q, which Go's reader refuses: %v", name, writer, written, err)
	} else if !read.Equal(want) {
		t.Errorf("%s: %s writes %q, which Go reads back as%s", name, writer, written, htmlFirstLineDifference(read, want))
	}
	strict, err := ParseForWrite(written, nil)
	if errorText(err) != probe {
		t.Errorf("%s: ParseForWrite answers %s's writing %q with the refusal %q, and its writing of the probe with %q", name, writer, written, errorText(err), probe)
	} else if err == nil && !strict.Equal(want) {
		t.Errorf("%s: %s writes %q, which ParseForWrite reads back as%s", name, writer, written, htmlFirstLineDifference(strict, want))
	}
}

// htmlFirstLineOriginalLine is the first line of the node of value as writing writes it: from the
// value, past a `[]()` before it, to the line's end.
func htmlFirstLineOriginalLine(writing, value string) string {
	if deguarded, found := htmlFirstLineDeguarded(writing, value); found {
		writing = deguarded
	}
	at := strings.Index(writing, value)
	if at < 0 {
		return ""
	}
	line := writing[at:]
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	return line
}

// The original inputs (testdata/html-first-line-original-inputs.json, htmlFirstLineOriginalsSHA256)
// are the authored trees whose writings lost their structure: a list item, a footnote definition or
// a nested item whose paragraph is `</pre>`, `<pre>` or `<script>` alone, the five closing tags
// among them in both list-marker spellings, and the unclosed values and paired spans beside them.
// Both readers' judgement of each row's line (htmlFirstLineGoOpens and the engine's reading of it)
// and of the value after `[]()` guards exactly the rows of htmlFirstLineGuardedOriginals in each
// writer. Go writes each guarded row as its recorded Go writing with `[]()` before the node, which
// Parse and ParseForWrite read back as the authored tree, and which Go writes a second and a third
// time as it is; Go's reader reads the browser writers' guarded writing, which the Bun test holds
// to the recorded browser writing with `[]()` before the node, back as the tree too, and the engine
// reads every guarded writing back as it. The recorded writings themselves are the failing
// control: ParseForWrite refuses each or reads it otherwise, or the engine reads it otherwise.
// Every other row keeps its recorded writings where they were recorded, and main's writing in every
// writer. Each guarded writing is main's with `[]()` before the node.
func TestTheOriginalHTMLInputsKeepTheirTreesOrMainsBytes(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden, _ := g.goldenWritten(t)
	browser, err := readHTMLFirstLineBrowserGolden(golden)
	if err != nil {
		t.Fatal(err)
	}
	var pins htmlFirstLineMainPins
	var browserPins htmlFirstLineBrowserPins
	if err := readHTMLFirstLinePins(htmlFirstLineMainPath, golden.Inputs, &pins); err != nil {
		t.Fatal(err)
	}
	if err := readHTMLFirstLinePins(htmlFirstLineMainBrowserPath, golden.Inputs, &browserPins); err != nil {
		t.Fatal(err)
	}
	spans := readHTMLMarkSpans(t)
	originals := readHTMLFirstLineOriginals(t)
	guardedRows := 0
	for index, row := range originals {
		name := fmt.Sprintf("row %d, %s", index+1, row.Key)
		written, err := Render(row.tree)
		if err != nil {
			t.Errorf("%s: Go's Render: %v", name, err)
			continue
		}
		read := browser.Originals[index]
		markSpan := slices.ContainsFunc(spans, func(span htmlMarkSpanEntry) bool { return span.MarkSpan && span.HTML == row.value })
		goLine, liveLine := htmlFirstLineOriginalLine(written, row.value), htmlFirstLineOriginalLine(read.Live, row.value)
		goGuards := (htmlFirstLineGoOpens(goLine) || read.Opens.Go) && !markSpan && htmlFirstLineGoKeeps(row.value)
		editorGuards := (htmlFirstLineGoOpens(liveLine) || read.Opens.Live) && !markSpan && read.Keeps
		listed := slices.Contains(htmlFirstLineGuardedOriginals, row.value)
		if goGuards != listed || editorGuards != listed {
			t.Errorf("%s: the readers' judgement guards %q in Go's writer: %t and in the browser writers: %t (Go's line %q, the live editor's %q), and the list of guarded values says %t", name, row.value, goGuards, editorGuards, goLine, liveLine, listed)
		}
		if !listed {
			want := pins.Originals[index]
			if row.BaselineMarkdown != nil && *row.BaselineMarkdown != want {
				t.Errorf("%s: main's Go writer wrote %q, and the recorded Go writing is %q", name, want, *row.BaselineMarkdown)
			}
			if written != want {
				t.Errorf("%s: Go writes %q, want main's %q", name, written, want)
			}
			for _, writer := range []struct {
				name, written, pinned string
			}{{"the live editor", read.Live, browserPins.Live.Originals[index]}, {"the headless engine", read.Headless, browserPins.Headless.Originals[index]}} {
				if row.BrowserMarkdown != nil && *row.BrowserMarkdown != writer.pinned {
					t.Errorf("%s: %s wrote %q at main, and the recorded browser writing is %q", name, writer.name, writer.pinned, *row.BrowserMarkdown)
				}
				if writer.written != writer.pinned {
					t.Errorf("%s: %s writes %q, want main's %q", name, writer.name, writer.written, writer.pinned)
				}
			}
			continue
		}
		guardedRows++
		if row.BaselineMarkdown == nil || row.BrowserMarkdown == nil {
			t.Errorf("%s: a guarded row records no writing", name)
			continue
		}
		goWant, browserWant := htmlFirstLineGuarded(*row.BaselineMarkdown, row.value), htmlFirstLineGuarded(*row.BrowserMarkdown, row.value)
		if written != goWant {
			t.Errorf("%s: Go writes %q, want %q", name, written, goWant)
		}
		if read.Live != browserWant || read.Headless != browserWant {
			t.Errorf("%s: the live editor writes %q and the headless engine %q, want %q", name, read.Live, read.Headless, browserWant)
		}
		for _, writing := range []string{written, browserWant} {
			parsed, err := Parse(writing)
			if err != nil || !parsed.Equal(row.tree) {
				t.Errorf("%s: Parse reads %q as %s (%v), want the authored tree", name, writing, htmlFirstLineOutline(parsed), err)
			}
			strict, err := ParseForWrite(writing, nil)
			if err != nil || !strict.Equal(row.tree) {
				t.Errorf("%s: ParseForWrite reads %q as %s (%v), want the authored tree", name, writing, htmlFirstLineOutline(strict), err)
			}
		}
		if parsed, err := Parse(written); err == nil {
			second, err := Render(parsed)
			if err != nil || second != written {
				t.Errorf("%s: Go writes its reading of %q as %q (%v), want the same writing", name, written, second, err)
			} else if again, err := Parse(second); err != nil {
				t.Errorf("%s: Go refuses its second writing %q: %v", name, second, err)
			} else if third, err := Render(again); err != nil || third != written {
				t.Errorf("%s: Go's third writing is %q (%v), want %q", name, third, err, written)
			}
		}
		if !read.Back.Go || !read.Back.Live || !read.Back.Headless {
			t.Errorf("%s: the engine reads Go's guarded writing back as the authored tree: %t, the live editor's: %t, the headless engine's: %t", name, read.Back.Go, read.Back.Live, read.Back.Headless)
		}
		for _, control := range []struct {
			name, markdown  string
			engineReadsBack bool
		}{{"Go writing", *row.BaselineMarkdown, read.Back.Baseline}, {"browser writing", *row.BrowserMarkdown, read.Back.Browser}} {
			strict, err := ParseForWrite(control.markdown, nil)
			goReadsBack := err == nil && strict.Equal(row.tree)
			if goReadsBack && control.engineReadsBack {
				t.Errorf("%s: the recorded %s %q reads back as the authored tree in ParseForWrite and in the engine, so the row exercises no defect", name, control.name, control.markdown)
			}
		}
		for _, writer := range []struct {
			name, written, pinned string
		}{{"Go's writer", written, pins.Originals[index]}, {"the live editor", read.Live, browserPins.Live.Originals[index]}, {"the headless engine", read.Headless, browserPins.Headless.Originals[index]}} {
			if deguarded, found := htmlFirstLineDeguarded(writer.written, row.value); !found || deguarded != writer.pinned {
				t.Errorf("%s: %s writes %q, want main's %q with []() before %s", name, writer.name, writer.written, writer.pinned, row.value)
			}
		}
	}
	if guardedRows != 11 {
		t.Errorf("%d original rows hold a guarded value, want the 11 of `</pre>`, `<pre>` and `<script>`", guardedRows)
	}
}

// The empty link moves the source offsets of what follows it on its line and of every block after
// it by its four bytes, and nothing before it: RenderWithBlockOffsets and RenderWithLayout write each
// guarded original row, the tree after Enter and each grid row Go guards - its line would open a
// block of HTML in either reader, no task item's box stands before the node, the value is no mark
// span and Go's reader keeps it after `[]()` - as Render does, at the offsets Go writes the same
// tree with letters of the value's length in the node's place, each offset past the empty link four
// bytes later. After a kept paragraph, Splice of the block holding the node into the writing with
// the letters writes what the whole render writes, but where the block holds a footnote
// definition, which Splice declines.
func TestTheEmptyLinkMovesTheBlockOffsetsAfterIt(t *testing.T) {
	t.Parallel()
	type guarded struct {
		name  string
		tree  *Node
		value string
	}
	cases := []guarded{{"the tree after Enter", htmlFirstLineEnterTree(t), "</kbd>"}}
	for index, row := range readHTMLFirstLineOriginals(t) {
		if slices.Contains(htmlFirstLineGuardedOriginals, row.value) {
			cases = append(cases, guarded{fmt.Sprintf("original row %d, %s", index+1, row.Key), row.tree, row.value})
		}
	}
	g := htmlFirstLineGrid(t)
	golden, goProbes := g.goldenWritten(t)
	browser, err := readHTMLFirstLineBrowserGolden(golden)
	if err != nil {
		t.Fatal(err)
	}
	for index, row := range g.rows {
		value, container := g.values[row.value], g.containers[row.container]
		if container.taskBox || value.class == markSpanHTML || !golden.Values[row.value].GoKeeps {
			continue
		}
		for at, follower := range g.followersOf(row) {
			line := value.html + goProbes[[2]int{row.container, follower}].rest
			if htmlFirstLineGoOpens(line) || htmlFirstLineVerdictAt(browser.Rows[index].Opens.Go, at) {
				cases = append(cases, guarded{g.rowName(row, follower), g.rowTree(row, follower), value.html})
			}
		}
	}
	for _, guarded := range cases {
		name := guarded.name
		written, err := Render(guarded.tree)
		if err != nil {
			t.Errorf("%s: Render: %v", name, err)
			continue
		}
		at := strings.Index(written, emptyLinkMarkdown+guarded.value)
		if at < 0 {
			t.Errorf("%s: Go writes %q, with no []() before %s", name, written, guarded.value)
			continue
		}
		offsetsWritten, offsets, err := RenderWithBlockOffsets(guarded.tree)
		if err != nil || offsetsWritten != written {
			t.Errorf("%s: RenderWithBlockOffsets writes %q (%v), and Render %q", name, offsetsWritten, err, written)
		}
		layoutWritten, layoutOffsets, _, err := RenderWithLayout(guarded.tree)
		if err != nil || layoutWritten != written || !reflect.DeepEqual(layoutOffsets, offsets) {
			t.Errorf("%s: RenderWithLayout writes %q at %+v (%v), and RenderWithBlockOffsets %q at %+v", name, layoutWritten, layoutOffsets, err, written, offsets)
		}

		letters := strings.Repeat("x", len(guarded.value))
		probe := cloneNode(guarded.tree)
		holder := -1
		var replace func(node *Node, top int) bool
		replace = func(node *Node, top int) bool {
			for index, child := range node.Children {
				if child.Type == "html" && attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value() == guarded.value {
					node.Children[index] = &Node{Type: "text", Text: letters}
					holder = top
					return true
				}
				next := top
				if node == probe {
					next = index
				}
				if replace(child, next) {
					return true
				}
			}
			return false
		}
		if replace(probe, -1); holder < 0 {
			t.Errorf("%s: the tree holds no html node of %q", name, guarded.value)
			continue
		}
		probeWritten, probeOffsets, _, err := RenderWithLayout(probe)
		if err != nil || len(probeWritten) < at+len(letters) || probeWritten[at:at+len(letters)] != letters {
			t.Errorf("%s: Go writes the tree with %q in the node's place as %q (%v), which holds the letters elsewhere than the node of %q", name, letters, probeWritten, err, written)
			continue
		}
		if want := probeWritten[:at] + emptyLinkMarkdown + guarded.value + probeWritten[at+len(letters):]; written != want {
			t.Errorf("%s: Go writes %q, and the tree with letters in the node's place as %q", name, written, probeWritten)
		}
		moved := func(offset int) int {
			if offset > at {
				return offset + len(emptyLinkMarkdown)
			}
			return offset
		}
		shifted := false
		if len(offsets) != len(probeOffsets) {
			t.Errorf("%s: Render records %d block offsets, and %d of the tree with letters", name, len(offsets), len(probeOffsets))
		} else {
			for index, offset := range offsets {
				before := probeOffsets[index]
				if offset.ID != before.ID || offset.Type != before.Type || offset.From != moved(before.From) || offset.To != moved(before.To) {
					t.Errorf("%s: block %s %q stands at %d-%d, and at %d-%d with letters in the node's place, want %d-%d", name, offset.Type, offset.ID, offset.From, offset.To, before.From, before.To, moved(before.From), moved(before.To))
				}
				shifted = shifted || offset.To != before.To
			}
		}
		if !shifted {
			t.Errorf("%s: no block offset moves past the empty link", name)
		}
		// Splice answers for a document of two blocks at least, so a kept paragraph, of one block
		// id in both trees, stands first.
		kept := func(tree *Node) *Node {
			paragraph := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Kept."}}}
			mint := counterBlockIDs()
			ensureBlockIDs(paragraph, func() string { return "k" + mint() })
			return &Node{Type: "doc", Children: slices.Concat([]*Node{paragraph}, tree.Children)}
		}
		before, next := kept(probe), kept(guarded.tree)
		beforeWritten, beforeOffsets, beforeLayout, err := RenderWithLayout(before)
		if err != nil {
			t.Errorf("%s: RenderWithLayout of the tree with letters after a kept paragraph: %v", name, err)
			continue
		}
		answered := assertSpliceIsWhole(t, name, beforeWritten, beforeOffsets, beforeLayout, next, changedRuns(len(next.Children), []int{holder + 1}))
		if definition := holdsFootnoteDefinition(guarded.tree.Children[holder]); answered == definition {
			t.Errorf("%s: Splice of block %d after a kept paragraph answers: %t, and the block holds a footnote definition: %t", name, holder+1, answered, definition)
		}
	}
}

// Every shape outside the guard that the controls hold keeps the bytes main's Go writer wrote of it
// (testdata/html-first-line-main.json): HTML in the middle of a line and after a hard break, a value
// holding a line feed and one holding a carriage return, a task item's first paragraph, an ATX
// heading of level 3 and a table cell opening with each value the grid holds in every container,
// the one atom `<kbd>Ctrl</kbd>`, and each mark span in the middle of a line. Render,
// RenderWithBlockOffsets and RenderWithLayout each write the pinned bytes; the Bun test holds the
// browser writers to theirs.
func TestHTMLOutsideTheFirstLineShapeKeepsMainsBytes(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden := g.golden(t)
	var pins htmlFirstLineMainPins
	if err := readHTMLFirstLinePins(htmlFirstLineMainPath, golden.Inputs, &pins); err != nil {
		t.Fatal(err)
	}
	if htmlFirstLineGoOpens("<kbd>Ctrl</kbd>") {
		t.Error("Go's reader opens a block of HTML on the line <kbd>Ctrl</kbd>, so its control is no shape outside the guard")
	}
	for index, tree := range htmlFirstLineControlTrees(t, golden.Controls) {
		name := golden.Controls[index].Name
		markdown := htmlFirstLineWriting(Render(tree))
		if markdown != pins.Controls[index] {
			t.Errorf("%s: Go writes %q, and main's writer wrote %q", name, markdown, pins.Controls[index])
		}
		if offsets, _, err := RenderWithBlockOffsets(tree); htmlFirstLineWriting(offsets, err) != markdown {
			t.Errorf("%s: RenderWithBlockOffsets writes %q (%v), and Render %q", name, offsets, err, markdown)
		}
		if layout, _, _, err := RenderWithLayout(tree); htmlFirstLineWriting(layout, err) != markdown {
			t.Errorf("%s: RenderWithLayout writes %q (%v), and Render %q", name, layout, err, markdown)
		}
	}
}

// Go's writer judges a mark span by one rule (htmlMarkSpan), the union of the readers' recognizers
// of a mark's opening, which testdata/html-mark-spans.json holds both writers' rules to: each span
// of the list is of the class exactly where the list says, Go's half of the rule (parseAnchorMark)
// takes it exactly where the list names parseAnchorMark, and the engine's half
// (engineSpanAttributes) takes a data-proof value exactly where it names parseProofSpanToken and a
// data-dispatch value exactly where it names parseDispatchSpanToken. Go's reader reads a span the
// list names parseAnchorMark for, in the middle of a line, as a mark and no html node, and every
// other one as an html node of its value. Go writes a paragraph of the span alone with `[]()`
// before it exactly where the span is of no class, the lone `</span>` and the spans of an empty
// data-proof or data-dispatch among them.
func TestTheMarkSpanRuleIsTheUnionOfTheReadersRecognizers(t *testing.T) {
	t.Parallel()
	for _, span := range readHTMLMarkSpans(t) {
		if got := htmlMarkSpan(span.HTML); got != span.MarkSpan {
			t.Errorf("htmlMarkSpan(%q) = %t, and %s says %t, its recognizers %q", span.HTML, got, htmlMarkSpansPath, span.MarkSpan, span.TakenBy)
		}
		_, goTakes := parseAnchorMark(span.HTML)
		attrs, opens := engineSpanAttributes(span.HTML)
		for _, recognizer := range []struct {
			name  string
			takes bool
		}{
			{"parseAnchorMark", goTakes},
			{"parseProofSpanToken", opens && attrs["data-proof"] != ""},
			{"parseDispatchSpanToken", opens && attrs["data-dispatch"] != ""},
		} {
			if named := slices.Contains(span.TakenBy, recognizer.name); named != recognizer.takes {
				t.Errorf("%q: the rule's half for %s takes it: %t, and %s names that recognizer for it: %t", span.HTML, recognizer.name, recognizer.takes, htmlMarkSpansPath, named)
			}
		}
		markdown := "x " + span.HTML + " y\n"
		read, err := Parse(markdown)
		if err != nil || len(read.Children) != 1 || read.Children[0].Type != "paragraph" {
			t.Errorf("%q: Go's reader reads %q as %s (%v), want one paragraph", span.HTML, markdown, htmlFirstLineOutline(read), err)
		} else if node := slices.ContainsFunc(read.Children[0].Children, func(node *Node) bool {
			return node.Type == "html" && attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() == span.HTML
		}); node == goTakes {
			t.Errorf("%q: Go's reader reads %q as %s, which holds it as an html node: %t, and parseAnchorMark takes it: %t", span.HTML, markdown, inlineShape(read.Children[0]), node, goTakes)
		}
		alone := &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Children: []*Node{htmlFirstLineNode(span.HTML)}},
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: "After"}}},
		}}
		written, err := Render(alone)
		if guarded := strings.HasPrefix(written, emptyLinkMarkdown+span.HTML); err != nil || guarded == span.MarkSpan {
			t.Errorf("%q: Go writes a paragraph of it alone as %q (%v), with []() before it: %t, and it is a mark span: %t", span.HTML, written, err, guarded, span.MarkSpan)
		}
	}
}

// The node exchange writes a paragraph's or a heading's inline body as main wrote it: the first-line
// judgement runs in the canonical writers alone. Every row of the grid, a paragraph and a heading
// of level 1 or 2 opening with each value before each follower in every container, a task item's
// first paragraph among them, the tree after Enter, and every control, a table cell among them, keep
// the exchange main's writer wrote (testdata/html-first-line-main.json).
func TestTheExchangeKeepsMainsBytesForABlockThatOpensWithHTML(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden := g.golden(t)
	var pins htmlFirstLineMainPins
	if err := readHTMLFirstLinePins(htmlFirstLineMainPath, golden.Inputs, &pins); err != nil {
		t.Fatal(err)
	}
	if enter := htmlFirstLineExchange(g.enter); enter != pins.Exchange.Enter {
		t.Errorf("the tree after Enter: the exchange writes %q, and main's wrote %q", enter, pins.Exchange.Enter)
	}
	for index, tree := range htmlFirstLineControlTrees(t, golden.Controls) {
		if digest := htmlFirstLineDigest([]string{htmlFirstLineExchange(tree)}); digest != pins.Exchange.Controls[index] {
			t.Errorf("%s: the exchange writes %q, otherwise than main's did", golden.Controls[index].Name, htmlFirstLineExchange(tree))
		}
	}
	t.Run("rows", func(t *testing.T) {
		for start := 0; start < len(g.rows); start += htmlFirstLineChunk {
			end := min(start+htmlFirstLineChunk, len(g.rows))
			t.Run(fmt.Sprintf("rows %d to %d", start+1, end), func(t *testing.T) {
				t.Parallel()
				for index := start; index < end; index++ {
					row := g.rows[index]
					var writings []string
					for _, follower := range g.followersOf(row) {
						writings = append(writings, htmlFirstLineExchange(g.rowTree(row, follower)))
					}
					if htmlFirstLineDigest(writings) != pins.Exchange.Rows[index] {
						t.Errorf("row %d, %q %s: the exchange writes %q, otherwise than main's did", index+1, g.values[row.value].html, g.containers[row.container].name, writings)
					}
				}
			})
		}
	})
}
