package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This file builds the inputs of the first-line HTML tests in html_first_line_test.go: the grid of
// textblocks that open with an html node (htmlFirstLineGrid), the tree after Enter, the controls
// and the original inputs, and the goldens they are written to.
//
//   - testdata/html-first-line-grid.json, the Go golden: the inputs, Go's writing of each, and the
//     verdicts on each writer's line, which TestEachWriterKeepsABlockThatOpensWithHTML writes with
//     -update.
//   - testdata/html-first-line-grid-browser.json, the browser golden: the live editor's and the
//     headless engine's writing of each input of the Go golden, and the engine's reading of every
//     writing, Go's among them, which packages/proof-editor/tests/html-first-line.test.ts writes
//     in its update mode.
//   - testdata/html-first-line-main.json and testdata/html-first-line-main-browser.json, the
//     writings of main's writers, which TestHTMLFirstLineMainPins and the main-pins mode of that
//     Bun test write at main alone (updateMainPins).
//
// After a change to a writer, to a reader or to the inputs, regenerate them in this order, from
// packages/envoy for the Go steps and packages/proof-editor for the Bun steps:
//
//  1. The Go golden's inputs and Go's writings; the test fails until the steps below have run:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestEachWriterKeepsABlockThatOpensWithHTML$' -update
//
//  2. Only where the inputs changed: main's writings, at main 49c6a355 (RendererVersion 10) with
//     these test files but html_first_line_test.go, which calls the guard's own functions:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestHTMLFirstLineMainPins$' -update-main-pins
//	HTML_FIRST_LINE_MAIN_PINS=1 bun test tests/html-first-line.test.ts --timeout 3600000
//
//  3. The browser golden:
//
//	HTML_FIRST_LINE_UPDATE=1 bun test tests/html-first-line.test.ts --timeout 3600000
//
//  4. The Go golden again, which now judges every writer's line with both readers:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestEachWriterKeepsABlockThatOpensWithHTML$' -update

var (
	htmlFirstLineGridPath        = filepath.Join("testdata", "html-first-line-grid.json")
	htmlFirstLineGridBrowserPath = filepath.Join("testdata", "html-first-line-grid-browser.json")
	htmlFirstLineMainPath        = filepath.Join("testdata", "html-first-line-main.json")
	htmlFirstLineMainBrowserPath = filepath.Join("testdata", "html-first-line-main-browser.json")
	htmlFirstLineOriginalsPath   = filepath.Join("testdata", "html-first-line-original-inputs.json")
	htmlMarkSpansPath            = filepath.Join("testdata", "html-mark-spans.json")
)

// updateMainPins rewrites testdata/html-first-line-main.json. Main's writer is the one before the
// guard (htmlFirstLineMainRendererVersion), so the flag is refused under any other writer: a pin
// written by the guarded writer would hold the guard to itself.
var updateMainPins = flag.Bool("update-main-pins", false, "rewrite testdata/html-first-line-main.json, at main 49c6a355 alone")

// htmlFirstLineMainBase is the commit whose writers wrote the pins, and
// htmlFirstLineMainRendererVersion the RendererVersion of its Go writer.
const (
	htmlFirstLineMainBase            = "49c6a355c8d3758573cd917e23fd7599fdb0198b"
	htmlFirstLineMainRendererVersion = 10
)

// htmlFirstLinePlaceholder is the text that stands, alone, at the start of each container's
// textblock, where a row's nodes go.
const htmlFirstLinePlaceholder = "PHX"

// htmlFirstLineProbeText is the text a probe stands in the html node's place: a letter no writer
// escapes and no container holds, so what a writer writes after it on its line is what that writer
// writes after the node there (htmlFirstLineRest).
const htmlFirstLineProbeText = "Q"

// htmlFirstLineClass is what the guard owes a value. The guard writes `[]()` before a node of a
// kept value, which both readers read after `[]()` as one html node of the value, wherever the
// line would open a block of HTML. A composite or unclosed value, which neither reader keeps after
// `[]()`, and a mark span, which the guard excludes, keep main's bytes. A reader-dependent value is
// one the readers disagree on: a writer writes `[]()` before it where its own reader keeps it, and
// that writing owes both readers the row's tree like any guarded writing, which the other reader
// does not read, so those rows fail where a writer guards them.
type htmlFirstLineClass string

const (
	keptHTML            htmlFirstLineClass = ""
	compositeHTML       htmlFirstLineClass = "composite"
	unclosedHTML        htmlFirstLineClass = "unclosed"
	markSpanHTML        htmlFirstLineClass = "markSpan"
	readerDependentHTML htmlFirstLineClass = "readerDependent"
)

// htmlFirstLineKinds is one value of each kind of block of HTML, of goldmark's own (`<meta>`,
// `<script/>`), the lone tag the Enter row holds, and the values of the original inputs the guard
// keeps, which stand in every container.
var htmlFirstLineKinds = []string{
	"<kbd>", "</kbd>", "<div>", "<pre>", "</pre>", "<script>", "<!-- c -->", "<?x?>", "<!X>", "<![CDATA[x]]>", "<meta>", "<script/>",
}

// htmlFirstLineComposites are values that hold more than one construct, or a construct and text,
// which stand in every container.
var htmlFirstLineComposites = []string{
	"<div>x</div>", "<!-- a --><b>", "<pre>x</pre>", "<div>**x**</div>", "<div> text", "<!-- a --> b",
	"<?x?> y", "<![CDATA[x]]> y", "<!X> y", "<script>a()</script>",
}

// htmlFirstLineUnclosed are values that are no complete construct, which stand in every container.
var htmlFirstLineUnclosed = []string{"<!-- c", "<?x", "<![CDATA[x", "<!X", "<div", "<pre", "<div x", "<script"}

// htmlFirstLineGoldmarkUnclosed are unclosed values goldmark's block parser alone opens a block of
// HTML on, and micromark reads as text: goldmark's type 7 only on a line of the tag and nothing but
// spaces after it (aloneOnly), its type 6 on a closing tag of a block-level name whatever follows
// it. Each stands at the top level alone.
var htmlFirstLineGoldmarkUnclosed = []htmlFirstLineGoldmarkValue{
	{"</ kbd>", true}, {"</kbd />", true}, {`</ kbd a="b">`, true}, {"</ div>", false},
}

type htmlFirstLineGoldmarkValue struct {
	html      string
	aloneOnly bool
}

// htmlFirstLineGoldmarkExclusions are lines goldmark's type 7 matches and opens no block on, which
// micromark reads as text too. Each stands at the top level alone.
var htmlFirstLineGoldmarkExclusions = []string{"</ script>", `</kbd a="b">`}

// htmlFirstLineReaderEdges are values at an edge between the two readers, in one list so the grid
// keeps its rows in order, each standing at the top level alone. Both readers read a processing
// instruction, `<?>` alone among them, and an unquoted attribute value holding a later slash or a
// C0 control as one html node after `[]()` (instructionAtom and parseOpenTag in raw_html.go; the
// engine's html-text patch), so the empty link keeps them. A tag that white space follows, and a
// raw name before a form feed, which goldmark's type 1 alone opens a block on, a writer writes as
// it is where the other reader refuses it.
var htmlFirstLineReaderEdges = []struct {
	html  string
	class htmlFirstLineClass
}{
	{"<?>", keptHTML}, {"<?>?>", keptHTML}, {"<?> a ?>", keptHTML}, {"<kbd a=//b>", keptHTML},
	{"<kbd a=b\x01>", keptHTML}, {"<div a=\x1b>", keptHTML}, {"<div> ", readerDependentHTML},
	{"</kbd> ", readerDependentHTML}, {"</kbd>\t", readerDependentHTML}, {"<script\f>", readerDependentHTML},
	{"<div class=a/b>", keptHTML}, {"<DIV CLASS=A/B>", keptHTML}, {"<link href=/css/a.css>", keptHTML},
	{"<iframe src=//x.test/e>", keptHTML},
}

// htmlFirstLineSlashControls are unquoted attribute values that open with a slash, which both
// readers keep after `[]()`. Each stands at the top level alone.
var htmlFirstLineSlashControls = []string{"<kbd a=/b>", "<kbd a=/>"}

// htmlFirstLineBlockValues stand, alone, before each following block in every container: a lone
// tag (kind 7), a block-level tag (kind 6), and an unclosed comment, whose block runs to the
// container's end.
var htmlFirstLineBlockValues = []string{"</kbd>", "<div>", "<!-- c"}

// htmlFirstLineContainers are where a row's textblock stands: the markdown Go's reader reads as the
// container, the text PHX standing alone at the start of the textblock. A heading of level 1 or 2
// holds a hard break and `next` after it, so every writer writes it setext.
var htmlFirstLineContainers = []struct{ name, markdown string }{
	{"at the top level before a paragraph", "PHX\n\nAfter\n"},
	{"at the top level before a list", "PHX\n\n- After\n"},
	{"in a quote before a paragraph", "> PHX\n>\n> After\n"},
	{"in a quote before a list", "> PHX\n>\n> - After\n"},
	{"alone in a quote", "> PHX\n"},
	{"in a bullet item before its sublist and a sibling", "- PHX\n  - Bravo\n- Charlie\n"},
	{"in a bullet item before a sibling", "- PHX\n- Charlie\n"},
	{"in a bullet item before a paragraph of its own", "- PHX\n\n  After\n"},
	{"in a later bullet item before its sublist", "- Alpha\n- PHX\n  - Bravo\n"},
	{"in a bullet item in a quote before its sublist and a sibling", "> - PHX\n>   - Bravo\n> - Charlie\n"},
	{"in an ordered item before its sublist and a sibling", "1. PHX\n   1. Bravo\n2. Charlie\n"},
	{"in an ordered item before a sibling", "1. PHX\n2. Charlie\n"},
	{"in an ordered item before a paragraph of its own", "1. PHX\n\n   After\n"},
	{"in an ordered sublist's item before its own sublist", "1. Alpha\n   1. PHX\n      1. Bravo\n"},
	{"in a task item before its sublist and a sibling", "- [ ] PHX\n  - [ ] Bravo\n- [ ] Charlie\n"},
	{"in a task item before a sibling", "- [ ] PHX\n- [x] Charlie\n"},
	{"in a task item before a paragraph of its own", "- [ ] PHX\n\n  After\n"},
	{"in a task item's later paragraph", "- [ ] Alpha\n\n  PHX\n- [ ] Charlie\n"},
	{"in a bullet item's second paragraph before its sublist", "- Alpha\n\n  PHX\n  - Bravo\n"},
	{"in a bullet item after its sublist", "- Alpha\n  - Bravo\n\n  PHX\n- Charlie\n"},
	{"in a footnote definition's first paragraph", "Text[^z].\n\n[^z]: PHX\n"},
	{"in a footnote definition's later paragraph", "Text[^z].\n\n[^z]: Alpha\n\n    PHX\n"},
	{"in a callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\nPHX\n\nAfter\n:::\n"},
	{"in an ask", ":::ask{#a1}\nPHX\n\nAfter\n:::\n"},
	{"in a requirement", ":::requirement{#r1}\nPHX\n\nAfter\n:::\n"},
	{"in a plan task", ":::plan_task{#t1}\nPHX\n\nAfter\n:::\n"},
	{"in a check", ":::check{#k1}\nPHX\n\nAfter\n:::\n"},
	{"in a decision", ":::decision{#d1}\nPHX\n\nAfter\n:::\n"},
	{"in a decision's reading", "::::decision{#d1}\nWe ship.\n\n:::reading{#g1}\nPHX\n\nAfter\n:::\n::::\n"},
	{"in a plan role", ":::plan_role{#p1}\nPHX\n\nAfter\n:::\n"},
	{"in a heading of level 1 at the top level", "PHX\\\nnext\n===\n"},
	{"in a heading of level 2 at the top level", "PHX\\\nnext\n---\n"},
	{"in a heading of level 1 in a quote", "> PHX\\\n> next\n> ===\n"},
	{"in a heading of level 2 in a quote", "> PHX\\\n> next\n> ---\n"},
	{"in a heading of level 1 in a bullet item", "- PHX\\\n  next\n  ===\n- Charlie\n"},
	{"in a heading of level 2 in a bullet item", "- PHX\\\n  next\n  ---\n- Charlie\n"},
}

// htmlFirstLineBlocks are the blocks that follow a row's textblock in the containers a block was
// added to: each markdown is read alone. A list stands as an ordered list where a bullet list
// follows the textblock already, so two lists of one kind never stand side by side.
var htmlFirstLineBlocks = []struct{ name, markdown string }{
	{"a paragraph", "Following.\n"},
	{"a list", "- Following\n"},
	{"a heading", "## Following\n"},
	{"a code block", "```\ncode\n```\n"},
	{"a table", "| a |\n| --- |\n| b |\n"},
	{"a rule", "***\n"},
	{"a quote", "> Following\n"},
}

// htmlFirstLineOrderedList is the list a following list stands as before a bullet list.
const htmlFirstLineOrderedList = "1. Following\n"

// htmlFirstLineEnterInput is the document the Enter row splits: the reported list whose first item
// holds `<kbd>Ctrl</kbd>`. htmlFirstLineEnterJSON is the tree the live editor holds after Enter
// right after `Ctrl`, its block ids left out: `</kbd>` alone in the paragraph of a new second item,
// with the sublist `Bravo` under that item.
const (
	htmlFirstLineEnterInput = "- Alpha <kbd>Ctrl</kbd>\n  - Bravo\n- Charlie\n"
	htmlFirstLineEnterJSON  = `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` +
		`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Alpha "},{"type":"html","attrs":{"value":"<kbd>"}},{"type":"text","text":"Ctrl"}]}]},` +
		`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"html","attrs":{"value":"</kbd>"}}]},` +
		`{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Bravo"}]}]}]}]},` +
		`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Charlie"}]}]}]}]}`
)

// htmlMarkSpanEntry is a value of testdata/html-mark-spans.json, the one list both writers' rule of
// the mark-span class is held to: an opening `<span>` tag, a lone `</span>` or a plain span, the
// recognizers that take it as a mark's opening (Go's parseAnchorMark, the engine's
// parseProofSpanToken and parseDispatchSpanToken), and whether it is of the class, which it is
// exactly where one takes it.
type htmlMarkSpanEntry struct {
	HTML     string   `json:"html"`
	TakenBy  []string `json:"takenBy"`
	MarkSpan bool     `json:"markSpan"`
}

func readHTMLMarkSpans(t testing.TB) []htmlMarkSpanEntry {
	t.Helper()
	raw, err := os.ReadFile(htmlMarkSpansPath)
	if err != nil {
		t.Fatalf("read %s: %v", htmlMarkSpansPath, err)
	}
	var file struct {
		Spans []htmlMarkSpanEntry `json:"spans"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode %s: %v", htmlMarkSpansPath, err)
	}
	if len(file.Spans) == 0 {
		t.Fatalf("%s holds no span", htmlMarkSpansPath)
	}
	return file.Spans
}

// firstLineGrid is the grid: each value, container and follower, and the rows that put a value's
// node, then a follower, at the start of a container's textblock. The probes are no rows: each puts
// the probe's text where a row puts the node, so that a writer's writing of it shows what that
// writer writes after the node on its line (htmlFirstLineRest).
type firstLineGrid struct {
	values     []firstLineValue
	containers []firstLineContainer
	followers  []firstLineFollower
	rows       []firstLineRow
	probes     []firstLineRow
	enter      *Node
}

// firstLineValue is an html node's value, its class, and whether it stands in every container
// (every) or at the top level before a paragraph alone.
type firstLineValue struct {
	html  string
	class htmlFirstLineClass
	every bool
}

// firstLineContainer is a container: its tree, the path to the textblock the text PHX opens in it,
// and whether a task item's box stands before that textblock, which no writer judges (taskBox). A
// container a following block was added to names the container it was added to (base), the block
// (an index of htmlFirstLineBlocks), the depth along base's path that the block stands after, and
// the deepest depth where the tree with the block validates and Go's writing of it reads with the
// block there (firstDepth); all four are -1 for the others. Its tree is the reading of Go's writing
// of base with the block (written), but where htmlFirstLineProbeInputs sets a field of it.
type firstLineContainer struct {
	name              string
	tree              *Node
	path              []int
	taskBox           bool
	base, block       int
	depth, firstDepth int
	written           *Node
}

// following is the block a container with a following block holds after its textblock.
func (c firstLineContainer) following(tree *Node) *Node {
	return nodeAtPath(tree, c.path[:c.depth]).Children[c.path[c.depth]+1]
}

// htmlFirstLineProbeInput is a container with a following block whose tree is not the reading of
// Go's writing of it: the following list's spread is set to spread, the one value with which every
// writer's writing of the container's probe reads back as the probe in both readers.
type htmlFirstLineProbeInput struct {
	base, block string
	spread      bool
}

// htmlFirstLineProbeInputs is every container whose input is not the reading of Go's writing of
// it. In a quote, both browser writers write a blank line between the ordered list and the bullet
// list after it, which both readers read as a spread ordered list.
var htmlFirstLineProbeInputs = []htmlFirstLineProbeInput{
	{base: "in a quote before a list", block: "a list", spread: true},
}

func htmlFirstLineProbeInputOf(base, block string) (htmlFirstLineProbeInput, bool) {
	at := slices.IndexFunc(htmlFirstLineProbeInputs, func(input htmlFirstLineProbeInput) bool {
		return input.base == base && input.block == block
	})
	if at < 0 {
		return htmlFirstLineProbeInput{}, false
	}
	return htmlFirstLineProbeInputs[at], true
}

// firstLineFollower is what follows the node in its textblock (after), and the blocks the document
// ends with for it (tail: a footnote reference's definition). breaks marks a soft break or a line
// feed in text, which markdown has no form of its own for: Go's writing reads back as asWritten
// gives the row's tree (read), and the browser editor's writers', which write a line feed as a line
// ending, as asWritten gives the tree with a soft break in its place (editorAfter, editorRead).
type firstLineFollower struct {
	name               string
	after, editorAfter []*Node
	tail               []*Node
	breaks             bool
	read, editorRead   []*Node
}

// firstLineRow is a value (an index of firstLineGrid.values, -1 for a probe), a container and the
// followers it stands before: every follower where followers is nil.
type firstLineRow struct {
	value, container int
	followers        []int
}

// htmlFirstLineValues are the grid's values, each once: every single-line value of
// hardBreakGridValues at the top level; one value of each kind, each composite and unclosed value,
// and each span of testdata/html-mark-spans.json, in every container; then the goldmark-only
// unclosed values, the exclusions of goldmark's type 7, the slash controls and the
// reader-dependent values, at the top level.
func htmlFirstLineValues(t testing.TB) []firstLineValue {
	t.Helper()
	var values []firstLineValue
	index := make(map[string]int)
	add := func(html string, class htmlFirstLineClass, every bool) {
		if at, found := index[html]; found {
			if values[at].class != class {
				t.Fatalf("%q is in two classes, %q and %q", html, values[at].class, class)
			}
			values[at].every = values[at].every || every
			return
		}
		index[html] = len(values)
		values = append(values, firstLineValue{html: html, class: class, every: every})
	}
	for _, value := range hardBreakGridValues() {
		if !strings.Contains(value.html, "\n") {
			add(value.html, keptHTML, false)
		}
	}
	for _, html := range htmlFirstLineKinds {
		add(html, keptHTML, true)
	}
	for _, html := range htmlFirstLineComposites {
		add(html, compositeHTML, true)
	}
	for _, html := range htmlFirstLineUnclosed {
		add(html, unclosedHTML, true)
	}
	for _, span := range readHTMLMarkSpans(t) {
		class := keptHTML
		if span.MarkSpan {
			class = markSpanHTML
		}
		add(span.HTML, class, true)
	}
	for _, value := range htmlFirstLineGoldmarkUnclosed {
		add(value.html, unclosedHTML, false)
	}
	for _, html := range htmlFirstLineGoldmarkExclusions {
		add(html, keptHTML, false)
	}
	for _, html := range htmlFirstLineSlashControls {
		add(html, keptHTML, false)
	}
	for _, edge := range htmlFirstLineReaderEdges {
		add(edge.html, edge.class, false)
	}
	return values
}

// htmlFirstLineGrid builds the grid. Each value stands before every follower, at the top level or
// in every container as the value says. Each value of htmlFirstLineBlockValues stands, alone,
// before each following block in every container. Each container is the reading of its markdown,
// its block ids from a counter.
func htmlFirstLineGrid(t testing.TB) *firstLineGrid {
	t.Helper()
	g := &firstLineGrid{values: htmlFirstLineValues(t)}

	for _, container := range htmlFirstLineContainers {
		g.containers = append(g.containers, htmlFirstLineContainerOf(t, container.name, container.markdown))
	}
	bases := len(g.containers)
	for base := range bases {
		for block := range htmlFirstLineBlocks {
			g.containers = append(g.containers, g.withBlock(t, base, block))
		}
	}
	g.followers = htmlFirstLineFollowers(t)
	g.readFollowers()

	for value := range g.values {
		if !g.values[value].every {
			g.rows = append(g.rows, firstLineRow{value: value})
			continue
		}
		for container := range bases {
			g.rows = append(g.rows, firstLineRow{value: value, container: container})
		}
	}
	blockValues := make([]int, len(htmlFirstLineBlockValues))
	for at, html := range htmlFirstLineBlockValues {
		value := slices.IndexFunc(g.values, func(value firstLineValue) bool { return value.html == html })
		if value < 0 {
			t.Fatalf("htmlFirstLineBlockValues holds %q, which no other list of values does", html)
		}
		blockValues[at] = value
	}
	for container := bases; container < len(g.containers); container++ {
		for _, value := range blockValues {
			g.rows = append(g.rows, firstLineRow{value: value, container: container, followers: []int{0}})
		}
	}
	for container := range g.containers {
		probe := firstLineRow{value: -1, container: container}
		if container >= bases {
			probe.followers = []int{0}
		}
		g.probes = append(g.probes, probe)
	}
	g.enter = htmlFirstLineEnterTree(t)
	return g
}

func htmlFirstLineContainerOf(t testing.TB, name, markdown string) firstLineContainer {
	t.Helper()
	tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
	if err != nil {
		t.Fatalf("%s: ParseWithBlockIDs(%q): %v", name, markdown, err)
	}
	path, found := htmlFirstLinePlaceholderPath(tree)
	if !found {
		t.Fatalf("%s: %q does not read with the text PHX once, opening a paragraph or a heading", name, markdown)
	}
	textblock := nodeAtPath(tree, path)
	switch {
	case textblock.Type == "paragraph" && len(textblock.Children) != 1:
		t.Fatalf("%s: %q reads with PHX and more in its paragraph: %s", name, markdown, inlineShape(textblock))
	case textblock.Type == "heading" && !holdsHardBreak(textblock.Children):
		t.Fatalf("%s: %q reads with PHX in a heading that holds no hard break, which no writer writes setext", name, markdown)
	}
	parent, at := nodeAtPath(tree, path[:len(path)-1]), path[len(path)-1]
	_, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get()
	return firstLineContainer{
		name:       name,
		tree:       tree,
		path:       path,
		taskBox:    parent.Type == "list_item" && at == 0 && task,
		base:       -1,
		block:      -1,
		depth:      -1,
		firstDepth: -1,
	}
}

// withBlock is container base with htmlFirstLineBlocks[block] at the deepest place after its
// textblock where the document is still a written container: the tree validates, Go's reader reads
// Go's writing of it with the block there, and the writing of its probe is a written container's
// (htmlFirstLineVerdict.written). A typed block of paragraphs alone holds no list, a reading stands
// only at its decision's end, and an ask's display draws paragraphs alone, so there the block
// follows the decision or the ask. The container is the reading of Go's writing of that tree, so
// that its attributes are what Go's reader gives it.
func (g *firstLineGrid) withBlock(t testing.TB, base, block int) firstLineContainer {
	t.Helper()
	container := g.containers[base]
	name := fmt.Sprintf("%s, before %s", container.name, htmlFirstLineBlocks[block].name)
	baseVerdict, err := htmlFirstLineContainerVerdict(container)
	if err != nil {
		t.Fatalf("%s: the probe of %s: %v", name, container.name, err)
	}
	mint := counterBlockIDs()
	following := func() string { return "f" + mint() }
	var refused []string
	firstDepth := -1
	for depth := len(container.path) - 1; depth >= 0; depth-- {
		tree := cloneNode(container.tree)
		parent, at := nodeAtPath(tree, container.path[:depth]), container.path[depth]+1
		markdown := htmlFirstLineBlocks[block].markdown
		if at < len(parent.Children) && parent.Children[at].Type == "bullet_list" && strings.HasPrefix(markdown, "- ") {
			markdown = htmlFirstLineOrderedList
		}
		read, err := ParseWithBlockIDs(markdown, following)
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", name, markdown, err)
		}
		parent.Children = slices.Insert(parent.Children, at, read.Children...)
		if err := tree.Validate(); err != nil {
			refused = append(refused, fmt.Sprintf("at depth %d: %v", depth, err))
			continue
		}
		written, err := Render(tree)
		if err != nil {
			t.Fatalf("%s: Render: %v", name, err)
		}
		reread, err := ParseWithBlockIDs(written, counterBlockIDs())
		if err != nil {
			refused = append(refused, fmt.Sprintf("at depth %d: Go writes %q, which Go refuses (%v)", depth, written, err))
			continue
		}
		path, found := htmlFirstLinePlaceholderPath(reread)
		if !found || depth >= len(path) {
			refused = append(refused, fmt.Sprintf("at depth %d: Go writes %q, which Go reads with no textblock opening with PHX that deep", depth, written))
			continue
		}
		if after, again := nodeAtPath(reread, path[:depth]), path[depth]+1; again >= len(after.Children) || after.Children[again].Type != read.Children[0].Type {
			refused = append(refused, fmt.Sprintf("at depth %d: Go writes %q, which Go reads with no %s after the textblock", depth, written, read.Children[0].Type))
			continue
		}
		if firstDepth < 0 {
			firstDepth = depth
		}
		withBlock := htmlFirstLineContainerOf(t, name, written)
		withBlock.base, withBlock.block, withBlock.depth, withBlock.firstDepth = base, block, depth, firstDepth
		withBlock.written = cloneNode(withBlock.tree)
		if input, found := htmlFirstLineProbeInputOf(container.name, htmlFirstLineBlocks[block].name); found {
			setListSpread(withBlock.following(withBlock.tree), Some(input.spread))
		}
		verdict, err := htmlFirstLineContainerVerdict(withBlock)
		if err != nil || !verdict.written(baseVerdict) {
			refused = append(refused, fmt.Sprintf("at depth %d: the probe's writing is no written container's: %+v (%v)", depth, verdict, err))
			continue
		}
		return withBlock
	}
	t.Fatalf("%s: no node above the textblock holds %s after it in a written container: %s", name, htmlFirstLineBlocks[block].name, strings.Join(refused, "; "))
	return firstLineContainer{}
}

// htmlFirstLineUnwritable is the one refusal ParseForWrite answers the probe of a container of the
// grid: this build reads a plan role's typed block and writes none, so it refuses every writing in
// a plan role, a probe's and a row's alike.
const htmlFirstLineUnwritable = `outside Proof schema: this Dispatch build reads typed block "plan_role" but cannot write it yet. Remove it from your markdown, or write it again after the next release`

var htmlFirstLineDisplayModes = []struct {
	name string
	mode DisplayMode
}{{"DisplayVersion", DisplayVersion}, {"DisplayLatest", DisplayLatest}}

// htmlFirstLineVerdict is what the checks of a written document answer of a writing Go's reader
// reads: ParseForWrite's refusal, "" where it takes the writing, and whether ReadForDisplay draws
// it, in each of htmlFirstLineDisplayModes, as Parse reads it but for the attributes the mode
// strips. A row's writing must answer what its probe's does in the same container before the same
// follower: what those checks refuse there is the container's, not the node's.
type htmlFirstLineVerdict struct {
	WriteRefusal string
	Displays     [2]bool
}

// written reports whether the verdict is a written container's: ParseForWrite takes the writing,
// or refuses it as it refuses the probe of the container it was made from, and each display read
// draws it as Parse reads it.
func (v htmlFirstLineVerdict) written(base htmlFirstLineVerdict) bool {
	return (v.WriteRefusal == "" || v.WriteRefusal == base.WriteRefusal) && v.Displays == [2]bool{true, true}
}

func htmlFirstLineVerdictOf(written string, read *Node) htmlFirstLineVerdict {
	var verdict htmlFirstLineVerdict
	if _, err := ParseForWrite(written, nil); err != nil {
		verdict.WriteRefusal = err.Error()
	}
	for index, display := range htmlFirstLineDisplayModes {
		verdict.Displays[index] = ReadForDisplay(written, display.mode).Equal(displayModeSteps(cloneNode(read), display.mode))
	}
	return verdict
}

func htmlFirstLineContainerVerdict(container firstLineContainer) (htmlFirstLineVerdict, error) {
	written, err := Render(htmlFirstLineProbeOf(container))
	if err != nil {
		return htmlFirstLineVerdict{}, err
	}
	read, err := Parse(written)
	if err != nil {
		return htmlFirstLineVerdict{}, fmt.Errorf("Go reads its writing %q: %w", written, err)
	}
	return htmlFirstLineVerdictOf(written, read), nil
}

// htmlFirstLineProbeOf is container's tree with the probe's text in the place of the text PHX, and
// no follower.
func htmlFirstLineProbeOf(container firstLineContainer) *Node {
	tree := cloneNode(container.tree)
	textblock := nodeAtPath(tree, container.path)
	textblock.Children = slices.Concat([]*Node{{Type: "text", Text: htmlFirstLineProbeText}}, textblock.Children[1:])
	return tree
}

// htmlFirstLinePlaceholderPath is the path from tree to the textblock the text PHX opens, and false
// unless exactly one text node of tree is PHX and it opens a paragraph or a heading.
func htmlFirstLinePlaceholderPath(tree *Node) ([]int, bool) {
	var found [][]int
	var visit func(node *Node, path []int)
	visit = func(node *Node, path []int) {
		for index, child := range node.Children {
			if child.Type == "text" && child.Text == htmlFirstLinePlaceholder {
				if index == 0 && (node.Type == "paragraph" || node.Type == "heading") {
					found = append(found, path)
				} else {
					found = append(found, nil)
				}
				continue
			}
			visit(child, slices.Concat(path, []int{index}))
		}
	}
	visit(tree, nil)
	if len(found) != 1 || len(found[0]) == 0 {
		return nil, false
	}
	return found[0], true
}

func htmlFirstLineNode(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

// htmlFirstLineFollowers are the followers, each mark as Go's reader gives it: nothing; the text
// ` tail`; `bold` under each mark Markdown writes, then ` tail`; a hard break and `next`; a soft
// break and `next`; the text "\nnext"; the html node `<i>`; an image; and a footnote reference,
// whose definition the document ends with.
func htmlFirstLineFollowers(t testing.TB) []firstLineFollower {
	t.Helper()
	read := func(markdown string, mint func() string) *Node {
		tree, err := ParseWithBlockIDs(markdown, mint)
		if err != nil {
			t.Fatalf("ParseWithBlockIDs(%q): %v", markdown, err)
		}
		return tree
	}
	marked := func(markdown string) *Node {
		paragraph := firstNodeOfType(read(markdown+"\n", counterBlockIDs()), "paragraph")
		if paragraph == nil || len(paragraph.Children) != 1 || paragraph.Children[0].Text != "bold" || len(paragraph.Children[0].Marks) != 1 {
			t.Fatalf("%q does not read as the text bold under one mark", markdown)
		}
		return paragraph.Children[0]
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	softBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	image := firstNodeOfType(read("![a](u)\n", counterBlockIDs()), "paragraph")
	if image == nil || len(image.Children) != 1 || image.Children[0].Type != "image" {
		t.Fatal("![a](u) does not read as an image")
	}
	// The definition's block id comes from a counter of its own, which no container's shares.
	mint := counterBlockIDs()
	note := read("Q[^n]\n\n[^n]: Note.\n", func() string { return "n" + mint() })
	referencing := firstNodeOfType(note, "paragraph")
	if len(note.Children) != 2 || note.Children[1].Type != "footnote_definition" || referencing == nil || len(referencing.Children) != 2 || referencing.Children[1].Type != "footnote_reference" {
		t.Fatal("Q[^n] and its definition do not read as a footnote reference and its definition")
	}
	return []firstLineFollower{
		{name: "alone"},
		{name: "before the text \" tail\"", after: []*Node{text(" tail")}},
		{name: "before strong text", after: []*Node{marked("**bold**"), text(" tail")}},
		{name: "before emphasized text", after: []*Node{marked("*bold*"), text(" tail")}},
		{name: "before struck-through text", after: []*Node{marked("~~bold~~"), text(" tail")}},
		{name: "before linked text", after: []*Node{marked("[bold](u)"), text(" tail")}},
		{name: "before inline code", after: []*Node{marked("`bold`"), text(" tail")}},
		{name: "before a hard break and next", after: []*Node{hardBreak, text("next")}},
		{name: "before a soft line break and next", after: []*Node{softBreak, text("next")}, breaks: true},
		{name: "before the text \"\\nnext\"", after: []*Node{text("\nnext")}, editorAfter: []*Node{softBreak, text("next")}, breaks: true},
		{name: "before the html node <i>", after: []*Node{htmlFirstLineNode("<i>")}},
		{name: "before an image", after: []*Node{image.Children[0]}},
		{name: "before a footnote reference", after: []*Node{referencing.Children[1]}, tail: []*Node{note.Children[1]}},
	}
}

// readFollowers sets each follower's read and editorRead: the nodes after the node in the tree its
// writing reads back as at the top level, an html node standing for the node, where nothing joins
// it with them.
func (g *firstLineGrid) readFollowers() {
	stand := htmlFirstLineNode("<i>")
	afterNode := func(tree *Node) []*Node {
		nodes := nodeAtPath(tree, g.containers[0].path).Children[1:]
		out := make([]*Node, len(nodes))
		for index, node := range nodes {
			out[index] = cloneNode(node)
		}
		return out
	}
	for index := range g.followers {
		follower := &g.followers[index]
		editorAfter := follower.after
		if follower.editorAfter != nil {
			editorAfter = follower.editorAfter
		}
		follower.read, follower.editorRead = follower.after, editorAfter
		if follower.breaks {
			follower.read = afterNode(asWritten(g.tree(0, stand, follower.after, follower.tail)))
			follower.editorRead = afterNode(asWritten(g.tree(0, stand, editorAfter, follower.tail)))
		}
	}
}

// tree is container's tree with first and after in the place of the text PHX, tail at the
// document's end, and each run of text nodes under the same marks joined, as both readers join
// them.
func (g *firstLineGrid) tree(container int, first *Node, after, tail []*Node) *Node {
	place := g.containers[container]
	tree := cloneNode(place.tree)
	textblock := nodeAtPath(tree, place.path)
	nodes := make([]*Node, 0, len(textblock.Children)+len(after))
	nodes = append(nodes, cloneNode(first))
	for _, node := range after {
		nodes = append(nodes, cloneNode(node))
	}
	textblock.Children = joinTexts(append(nodes, textblock.Children[1:]...))
	for _, block := range tail {
		tree.Children = append(tree.Children, cloneNode(block))
	}
	return tree
}

func (g *firstLineGrid) rowTree(row firstLineRow, follower int) *Node {
	before := g.followers[follower]
	return g.tree(row.container, htmlFirstLineNode(g.values[row.value].html), before.after, before.tail)
}

func (g *firstLineGrid) probeTree(container, follower int) *Node {
	before := g.followers[follower]
	return g.tree(container, &Node{Type: "text", Text: htmlFirstLineProbeText}, before.after, before.tail)
}

// want is the tree a writer's guarded writing of row before follower must read back as: the row's
// tree with its follower as that writer's writing of it reads back (read for Go's writer,
// editorRead for the browser editor's).
func (g *firstLineGrid) want(row firstLineRow, follower int, editor bool) *Node {
	before := g.followers[follower]
	read := before.read
	if editor {
		read = before.editorRead
	}
	return g.tree(row.container, htmlFirstLineNode(g.values[row.value].html), read, before.tail)
}

func (g *firstLineGrid) followersOf(row firstLineRow) []int {
	if row.followers != nil {
		return row.followers
	}
	every := make([]int, len(g.followers))
	for index := range every {
		every[index] = index
	}
	return every
}

func (g *firstLineGrid) rowName(row firstLineRow, follower int) string {
	value := "the probe"
	if row.value >= 0 {
		value = fmt.Sprintf("%q", g.values[row.value].html)
	}
	return fmt.Sprintf("%s %s %s", value, g.followers[follower].name, g.containers[row.container].name)
}

func htmlFirstLineEnterTree(t testing.TB) *Node {
	t.Helper()
	tree, err := FromJSON([]byte(htmlFirstLineEnterJSON))
	if err != nil {
		t.Fatalf("the tree after Enter: %v", err)
	}
	ensureBlockIDs(tree, counterBlockIDs())
	return tree
}

// htmlFirstLineEnterProbe is the tree after Enter with the probe's text in the place of `</kbd>`,
// the node its second item's paragraph opens with.
func htmlFirstLineEnterProbe(t testing.TB, enter *Node) *Node {
	t.Helper()
	probe := cloneNode(enter)
	list := probe.Children[0]
	if len(list.Children) != 3 || len(list.Children[1].Children) == 0 || list.Children[1].Children[0].Type != "paragraph" {
		t.Fatal("the tree after Enter holds no second item opening with a paragraph")
	}
	paragraph := list.Children[1].Children[0]
	if inlineShape(paragraph) != "html </kbd>" {
		t.Fatalf("the second item's paragraph after Enter is %s, want the html node </kbd>", inlineShape(paragraph))
	}
	paragraph.Children = []*Node{{Type: "text", Text: htmlFirstLineProbeText}}
	return probe
}

// htmlFirstLineGoOpens is Go's reader's half of the question whether line, a textblock's first line
// from its first node to the line's end as a writer writes it, would open a block of HTML: the
// reader's port of the browser editor's parser opens one there (htmlFlowKind), or the reader
// refuses the line for one (refusesBlockHTML), goldmark's own included. The engine's half is its
// own reading of the line, which the browser golden records.
func htmlFirstLineGoOpens(line string) bool {
	return htmlFlowKind(line, 0) != 0 || refusesBlockHTML([]byte(line))
}

// htmlFirstLineGoKeeps reports whether Go's reader reads `[]()` and value as one paragraph of one
// html node of that exact value, unmarked: what a guarded writing of the value must read back as.
// The engine's answer for each value is the browser golden's.
func htmlFirstLineGoKeeps(value string) bool {
	read, err := Parse(emptyLinkMarkdown + value + "\n")
	if err != nil || len(read.Children) != 1 || read.Children[0].Type != "paragraph" {
		return false
	}
	nodes := read.Children[0].Children
	return len(nodes) == 1 && nodes[0].Type == "html" && len(nodes[0].Marks) == 0 && attrsOf[HTMLAttrs](nodes[0].Attrs.Core).Value.Value() == value
}

// emptyLinkMarkdown is the empty link the guard writes before a node.
const emptyLinkMarkdown = "[]()"

// htmlFirstLineRest is what writing, a writer's writing of a probe, holds after the probe's text on
// that text's line.
func htmlFirstLineRest(writing string) (string, error) {
	if count := strings.Count(writing, htmlFirstLineProbeText); count != 1 {
		return "", fmt.Errorf("%q holds the probe's text %q %d times, want once", writing, htmlFirstLineProbeText, count)
	}
	rest := writing[strings.Index(writing, htmlFirstLineProbeText)+len(htmlFirstLineProbeText):]
	if end := strings.IndexByte(rest, '\n'); end >= 0 {
		rest = rest[:end]
	}
	return rest, nil
}

// htmlFirstLineDeguarded is writing with the empty link before the first node of value taken out,
// and false where writing holds no `[]()` right before value. A guarded writing must be main's
// writing with `[]()` written before the node and no other byte changed.
func htmlFirstLineDeguarded(writing, value string) (string, bool) {
	at := strings.Index(writing, emptyLinkMarkdown+value)
	if at < 0 {
		return "", false
	}
	return writing[:at] + writing[at+len(emptyLinkMarkdown):], true
}

// htmlFirstLineGuarded is markdown with `[]()` written right before the first occurrence of value:
// an original writing as the guard must write it.
func htmlFirstLineGuarded(markdown, value string) string {
	at := strings.Index(markdown, value)
	if at < 0 {
		return markdown
	}
	return markdown[:at] + emptyLinkMarkdown + markdown[at:]
}

// htmlFirstLineControl is a control: a shape outside the guard that keeps main's bytes in every
// writer.
type htmlFirstLineControl struct {
	Name   string    `json:"name"`
	PMJSON *jsonNode `json:"pm_json"`
}

// htmlFirstLineControls are the shapes outside the guard: HTML in the middle of a line; HTML after a
// hard break; a value holding a line feed, and one holding a carriage return; the first paragraph of
// a task item, an ATX heading of level 3 and a table cell opening with each value the grid holds in
// every container; a paragraph of the one atom `<kbd>Ctrl</kbd>`, whose line opens no block; and
// each mark span in the middle of a line.
func htmlFirstLineControls(t testing.TB, values []firstLineValue) []htmlFirstLineControl {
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
	for _, value := range values {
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

// htmlFirstLineOriginalsSHA256 is the SHA-256 of testdata/html-first-line-original-inputs.json,
// byte for byte the inventory `htmlprov-input.json` at commit 94e430b2550bd3477ad8bb80326ce2614e56555d
// and the member `original-inputs.json` of the handoff archive whose SHA-256 is
// baf2be5c121091ca1f62ae2c1c72115564471ab4aad1e93d921e29b4acb2dc9e: 37 rows, each its original key,
// its authored tree, and where recorded the browser writer's (browserMarkdown) and the Go writer's
// (baselineMarkdown) writing at 398b70c60159342a5175dc81bf6a27d3dfde8aac, which no guard wrote.
const htmlFirstLineOriginalsSHA256 = "3c7ba1c0113b5fc5fb2b9dcfff0e80bfbed5e87eab17c8d1a5cb8a07576e157a"

// htmlFirstLineGuardedOriginals are the values of the original inputs that the guard keeps, which
// html_first_line_test.go holds to both readers' judgement of each row.
var htmlFirstLineGuardedOriginals = []string{"</pre>", "<pre>", "<script>"}

// htmlFirstLineOriginal is a row of the original inputs.
type htmlFirstLineOriginal struct {
	Key              string          `json:"key"`
	Tree             json.RawMessage `json:"tree"`
	BrowserMarkdown  *string         `json:"browserMarkdown"`
	BaselineMarkdown *string         `json:"baselineMarkdown"`
}

// htmlFirstLineOriginalRow is an original row read: its tree, its block ids from a counter, and the
// value of the first html node of its document.
type htmlFirstLineOriginalRow struct {
	htmlFirstLineOriginal
	tree  *Node
	value string
}

func readHTMLFirstLineOriginals(t testing.TB) []htmlFirstLineOriginalRow {
	t.Helper()
	raw, err := os.ReadFile(htmlFirstLineOriginalsPath)
	if err != nil {
		t.Fatalf("read %s: %v", htmlFirstLineOriginalsPath, err)
	}
	if digest := sha256.Sum256(raw); hex.EncodeToString(digest[:]) != htmlFirstLineOriginalsSHA256 {
		t.Fatalf("%s is not the original inventory: its SHA-256 is %x, want %s", htmlFirstLineOriginalsPath, digest, htmlFirstLineOriginalsSHA256)
	}
	var rows []htmlFirstLineOriginal
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode %s: %v", htmlFirstLineOriginalsPath, err)
	}
	out := make([]htmlFirstLineOriginalRow, len(rows))
	for index, row := range rows {
		tree, err := FromJSON(row.Tree)
		if err != nil {
			t.Fatalf("%s: row %d: %v", htmlFirstLineOriginalsPath, index+1, err)
		}
		ensureBlockIDs(tree, counterBlockIDs())
		html := firstNodeOfType(tree, "html")
		if html == nil {
			t.Fatalf("%s: row %d holds no html node", htmlFirstLineOriginalsPath, index+1)
		}
		out[index] = htmlFirstLineOriginalRow{htmlFirstLineOriginal: row, tree: tree, value: attrsOf[HTMLAttrs](html.Attrs.Core).Value.Value()}
	}
	return out
}

// htmlFirstLineGolden is testdata/html-first-line-grid.json. Every tree is in Node.JSON's form.
//
// A row's tree is its container's tree with the text PHX replaced by the row's node (the html node
// `html` holding values[value].html) and its follower's after, the follower's tail appended to the
// document, and text nodes side by side under the same marks joined. A probe's tree is the same
// with the text node `probe` in the html node's place. A row's followers are its followers' indexes,
// or every follower in order where it names none, and each list of a row or a probe holds one
// entry per follower of it.
//
// markdown is Go's writing of each row and probe, again Go's writing of its reading of a guarded
// writing where that differs ("" where it is the first), and originals Go's writing of each
// original input. A writing Render refuses is a U+0000 and Render's error (htmlFirstLineWriting).
// goKeeps is whether Go's reader keeps a value after `[]()` (htmlFirstLineGoKeeps).
//
// Once the browser golden has been read (editorVerdicts), r1 holds whether Go's line, and editorR1
// whether the browser writers' line, would open a block of HTML in either reader: nil where no
// follower's does, true where every one's does, else one entry per follower. read holds the digest
// of Go's reading of each writer's writings of a row, over its followers (htmlFirstLineReading), and
// outlines, for a reader-dependent row, Go's reading of each writing outlined: data, which passes
// nothing. inputs is the SHA-256, in hex, of the golden's JSON (encoding/json, compact) before any
// writing, verdict or reading is set in it, which the browser golden and the pins carry too.
type htmlFirstLineGolden struct {
	Inputs         string                         `json:"inputs"`
	EditorVerdicts bool                           `json:"editorVerdicts"`
	HTML           *jsonNode                      `json:"html"`
	Probe          *jsonNode                      `json:"probe"`
	Containers     []htmlFirstLineGoldenContainer `json:"containers"`
	Followers      []htmlFirstLineGoldenFollower  `json:"followers"`
	Blocks         []string                       `json:"blocks"`
	Values         []htmlFirstLineGoldenValue     `json:"values"`
	Enter          htmlFirstLineGoldenEnter       `json:"enter"`
	Controls       []htmlFirstLineControl         `json:"controls"`
	Originals      []string                       `json:"originals"`
	Probes         []htmlFirstLineGoldenProbe     `json:"probes"`
	Rows           []htmlFirstLineGoldenRow       `json:"rows"`
}

type htmlFirstLineGoldenContainer struct {
	Name    string    `json:"name"`
	Tree    *jsonNode `json:"tree"`
	TaskBox bool      `json:"taskBox,omitempty"`
	Base    *int      `json:"base,omitempty"`
	Block   *int      `json:"block,omitempty"`
	Depth   *int      `json:"depth,omitempty"`
}

type htmlFirstLineGoldenFollower struct {
	Name       string      `json:"name"`
	After      []*jsonNode `json:"after"`
	Read       []*jsonNode `json:"read"`
	EditorRead []*jsonNode `json:"editorRead"`
	Tail       []*jsonNode `json:"tail,omitempty"`
	Breaks     bool        `json:"breaks,omitempty"`
}

type htmlFirstLineGoldenValue struct {
	HTML    string             `json:"html"`
	Class   htmlFirstLineClass `json:"class,omitempty"`
	Every   bool               `json:"every,omitempty"`
	GoKeeps bool               `json:"goKeeps,omitempty"`
}

// htmlFirstLineGoldenEnter is the Enter row: the document it splits and where, the tree after
// Enter, Go's writing of its probe (`</kbd>` replaced by the probe's text), and Go's writing of it.
type htmlFirstLineGoldenEnter struct {
	Input    string    `json:"input"`
	Caret    string    `json:"caret"`
	Tree     *jsonNode `json:"tree"`
	Probe    string    `json:"probe"`
	Markdown string    `json:"markdown"`
}

type htmlFirstLineGoldenProbe struct {
	Container int      `json:"container"`
	Followers []int    `json:"followers,omitempty"`
	Markdown  []string `json:"markdown"`
}

type htmlFirstLineGoldenRow struct {
	Value     int                    `json:"value"`
	Container int                    `json:"container"`
	Followers []int                  `json:"followers,omitempty"`
	Markdown  []string               `json:"markdown"`
	Again     []string               `json:"again,omitempty"`
	R1        any                    `json:"r1,omitempty"`
	EditorR1  any                    `json:"editorR1,omitempty"`
	Read      *htmlFirstLineWriters  `json:"read,omitempty"`
	Outlines  *htmlFirstLineOutlines `json:"outlines,omitempty"`
}

// htmlFirstLineWriters is one digest for each writer.
type htmlFirstLineWriters struct {
	Go       string `json:"go"`
	Live     string `json:"live"`
	Headless string `json:"headless"`
}

// htmlFirstLineOutlines is one reading per follower for each writer's writing.
type htmlFirstLineOutlines struct {
	Go       []string `json:"go"`
	Live     []string `json:"live"`
	Headless []string `json:"headless"`
}

// golden is the grid as the golden holds it, every writing, verdict and reading unset but inputs,
// which is set from the rest.
func (g *firstLineGrid) golden(t testing.TB) *htmlFirstLineGolden {
	t.Helper()
	nodes := func(nodes []*Node) []*jsonNode {
		out := make([]*jsonNode, len(nodes))
		for index, node := range nodes {
			out[index] = node.toJSON()
		}
		return out
	}
	golden := &htmlFirstLineGolden{
		HTML:      htmlFirstLineNode("").toJSON(),
		Probe:     (&Node{Type: "text", Text: htmlFirstLineProbeText}).toJSON(),
		Enter:     htmlFirstLineGoldenEnter{Input: htmlFirstLineEnterInput, Caret: "after Ctrl", Tree: g.enter.toJSON()},
		Controls:  htmlFirstLineControls(t, g.values),
		Originals: make([]string, len(readHTMLFirstLineOriginals(t))),
	}
	for _, container := range g.containers {
		entry := htmlFirstLineGoldenContainer{Name: container.name, Tree: container.tree.toJSON(), TaskBox: container.taskBox}
		if container.block >= 0 {
			entry.Base, entry.Block, entry.Depth = &container.base, &container.block, &container.depth
		}
		golden.Containers = append(golden.Containers, entry)
	}
	for _, follower := range g.followers {
		golden.Followers = append(golden.Followers, htmlFirstLineGoldenFollower{
			Name:       follower.name,
			After:      nodes(follower.after),
			Read:       nodes(follower.read),
			EditorRead: nodes(follower.editorRead),
			Tail:       nodes(follower.tail),
			Breaks:     follower.breaks,
		})
	}
	for _, block := range htmlFirstLineBlocks {
		golden.Blocks = append(golden.Blocks, block.name)
	}
	for _, value := range g.values {
		golden.Values = append(golden.Values, htmlFirstLineGoldenValue{HTML: value.html, Class: value.class, Every: value.every})
	}
	for _, probe := range g.probes {
		golden.Probes = append(golden.Probes, htmlFirstLineGoldenProbe{Container: probe.container, Followers: probe.followers})
	}
	for _, row := range g.rows {
		golden.Rows = append(golden.Rows, htmlFirstLineGoldenRow{Value: row.value, Container: row.container, Followers: row.followers})
	}
	encoded, err := json.Marshal(golden)
	if err != nil {
		t.Fatalf("encode the golden's inputs: %v", err)
	}
	digest := sha256.Sum256(encoded)
	golden.Inputs = hex.EncodeToString(digest[:])
	return golden
}

// encodeHTMLFirstLineGolden is golden as the file holds it: each container, follower, value,
// control, original, probe and row compact on a line of its own, its HTML written as it is rather
// than escaped, as the hard break grid's golden is.
func encodeHTMLFirstLineGolden(t *testing.T, golden *htmlFirstLineGolden) []byte {
	t.Helper()
	var out bytes.Buffer
	field := func(name string, value any) {
		fmt.Fprintf(&out, "  %q: ", name)
		out.Write(encodeHardBreakGridItem(t, value))
		out.WriteString(",\n")
	}
	list := func(name string, write func()) {
		fmt.Fprintf(&out, "  %q: [\n", name)
		write()
		out.WriteString("  ]")
	}
	field("inputs", golden.Inputs)
	field("editorVerdicts", golden.EditorVerdicts)
	field("html", golden.HTML)
	field("probe", golden.Probe)
	list("containers", func() { encodeHardBreakGridLines(t, &out, golden.Containers) })
	out.WriteString(",\n")
	list("followers", func() { encodeHardBreakGridLines(t, &out, golden.Followers) })
	out.WriteString(",\n")
	field("blocks", golden.Blocks)
	list("values", func() { encodeHardBreakGridLines(t, &out, golden.Values) })
	out.WriteString(",\n")
	field("enter", golden.Enter)
	list("controls", func() { encodeHardBreakGridLines(t, &out, golden.Controls) })
	out.WriteString(",\n")
	list("originals", func() { encodeHardBreakGridLines(t, &out, golden.Originals) })
	out.WriteString(",\n")
	list("probes", func() { encodeHardBreakGridLines(t, &out, golden.Probes) })
	out.WriteString(",\n")
	list("rows", func() { encodeHardBreakGridLines(t, &out, golden.Rows) })
	out.WriteString("\n")
	return append([]byte("{\n"), append(out.Bytes(), "}\n"...)...)
}

// htmlFirstLineBrowserGolden is testdata/html-first-line-grid-browser.json, which
// packages/proof-editor/tests/html-first-line.test.ts writes in its update mode from the Go golden
// of the same inputs, and otherwise fails on any byte it computes otherwise. keeps holds, for each
// value of the Go golden, whether the engine reads `[]()` and the value as one paragraph of one
// html node of that exact value. Each probe and row is the Go golden's of the same index.
type htmlFirstLineBrowserGolden struct {
	Inputs    string                         `json:"inputs"`
	Keeps     []bool                         `json:"keeps"`
	Probes    []htmlFirstLineBrowserWritings `json:"probes"`
	Rows      []htmlFirstLineBrowserRow      `json:"rows"`
	Enter     htmlFirstLineBrowserEnter      `json:"enter"`
	Originals []htmlFirstLineBrowserOriginal `json:"originals"`
}

// htmlFirstLineBrowserWritings is the live editor's writing of each follower's tree
// (setDocumentJSON, then getMarkdown), and the headless engine's (serializeMarkdown) where any
// differs from the live editor's.
type htmlFirstLineBrowserWritings struct {
	Live     []string `json:"live"`
	Headless []string `json:"headless,omitempty"`
}

// headless is the headless engine's writings.
func (w htmlFirstLineBrowserWritings) headless() []string {
	if w.Headless == nil {
		return w.Live
	}
	return w.Headless
}

// htmlFirstLineBrowserRow is a row's browser writings and the engine's reading of every writing of
// it, Go's among them, each verdict nil, true, or one per follower as the Go golden's r1 is:
//
//   - liveAgain and headlessAgain: each writer's writing of the engine's reading of its first
//     writing, "" where that is the first writing, the list left out where every one is;
//   - settled: for a writing again holds, whether the engine reads that second writing back as the
//     tree its writer's writing must read back as and the writer writes its reading as it is;
//   - opens: whether the engine opens a block of HTML on each writer's line, the value and then
//     what that writer writes after the probe's text there;
//   - back: whether the engine reads each writer's writing back as the tree it must read back as
//     (the Go golden's read for Go's writings, editorRead for the browser writers');
//   - read: the digest of the engine's reading of each writer's writings (readingRecord in
//     tests/html-first-line-grid.ts), data;
//   - outlines: for a reader-dependent row, the engine's reading of each writing, data.
type htmlFirstLineBrowserRow struct {
	htmlFirstLineBrowserWritings
	LiveAgain     []string                      `json:"liveAgain,omitempty"`
	HeadlessAgain []string                      `json:"headlessAgain,omitempty"`
	Settled       htmlFirstLineBrowserVerdicts2 `json:"settled"`
	Opens         htmlFirstLineBrowserVerdicts3 `json:"opens"`
	Back          htmlFirstLineBrowserVerdicts3 `json:"back"`
	Read          htmlFirstLineWriters          `json:"read"`
	Outlines      *htmlFirstLineOutlines        `json:"outlines,omitempty"`
}

type htmlFirstLineBrowserVerdicts2 struct {
	Live     any `json:"live,omitempty"`
	Headless any `json:"headless,omitempty"`
}

type htmlFirstLineBrowserVerdicts3 struct {
	Go       any `json:"go,omitempty"`
	Live     any `json:"live,omitempty"`
	Headless any `json:"headless,omitempty"`
}

// htmlFirstLineBrowserEnter is the same of the tree after Enter, one writing each, with each
// writer's writing of its probe.
type htmlFirstLineBrowserEnter struct {
	Live          string             `json:"live"`
	Headless      string             `json:"headless"`
	LiveAgain     string             `json:"liveAgain,omitempty"`
	HeadlessAgain string             `json:"headlessAgain,omitempty"`
	ProbeLive     string             `json:"probeLive"`
	ProbeHeadless string             `json:"probeHeadless"`
	Opens         htmlFirstLineFlags `json:"opens"`
	Back          htmlFirstLineFlags `json:"back"`
}

type htmlFirstLineFlags struct {
	Go       bool `json:"go,omitempty"`
	Live     bool `json:"live,omitempty"`
	Headless bool `json:"headless,omitempty"`
}

// htmlFirstLineBrowserOriginal is an original input's browser writings and the engine's readings:
// opens over Go's and the live editor's first line of the node (htmlFirstLineOriginalLine), keeps
// whether the engine keeps the value after `[]()`, back whether it reads each writing, and each
// recorded original writing, back as the authored tree, and outlines its readings, data.
type htmlFirstLineBrowserOriginal struct {
	Live     string                       `json:"live"`
	Headless string                       `json:"headless"`
	Opens    htmlFirstLineFlags           `json:"opens"`
	Keeps    bool                         `json:"keeps,omitempty"`
	Back     htmlFirstLineOriginalFlags   `json:"back"`
	Outlines htmlFirstLineOriginalOutline `json:"outlines"`
}

type htmlFirstLineOriginalFlags struct {
	Go       bool `json:"go,omitempty"`
	Live     bool `json:"live,omitempty"`
	Headless bool `json:"headless,omitempty"`
	Browser  bool `json:"browser,omitempty"`
	Baseline bool `json:"baseline,omitempty"`
}

type htmlFirstLineOriginalOutline struct {
	Go       string `json:"go"`
	Live     string `json:"live"`
	Headless string `json:"headless"`
	Browser  string `json:"browser,omitempty"`
	Baseline string `json:"baseline,omitempty"`
}

// readHTMLFirstLineBrowserGolden reads the browser golden, and fails where it does not exist, was
// written from other inputs than golden's, or holds another count of entries or writings.
func readHTMLFirstLineBrowserGolden(golden *htmlFirstLineGolden) (*htmlFirstLineBrowserGolden, error) {
	raw, err := os.ReadFile(htmlFirstLineGridBrowserPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist", htmlFirstLineGridBrowserPath)
	}
	if err != nil {
		return nil, err
	}
	var browser htmlFirstLineBrowserGolden
	if err := json.Unmarshal(raw, &browser); err != nil {
		return nil, fmt.Errorf("decode %s: %w", htmlFirstLineGridBrowserPath, err)
	}
	if browser.Inputs != golden.Inputs {
		return nil, fmt.Errorf("%s was written from the inputs %q, and %s holds %q", htmlFirstLineGridBrowserPath, browser.Inputs, htmlFirstLineGridPath, golden.Inputs)
	}
	fits := func(writings htmlFirstLineBrowserWritings, count int) bool {
		return len(writings.Live) == count && len(writings.headless()) == count
	}
	if len(browser.Keeps) != len(golden.Values) || len(browser.Probes) != len(golden.Probes) || len(browser.Rows) != len(golden.Rows) || len(browser.Originals) != len(golden.Originals) {
		return nil, fmt.Errorf("%s holds %d values, %d probes, %d rows and %d originals, want %d, %d, %d and %d", htmlFirstLineGridBrowserPath,
			len(browser.Keeps), len(browser.Probes), len(browser.Rows), len(browser.Originals), len(golden.Values), len(golden.Probes), len(golden.Rows), len(golden.Originals))
	}
	for index, probe := range golden.Probes {
		if !fits(browser.Probes[index], len(probe.Markdown)) {
			return nil, fmt.Errorf("%s: probe %d holds another count of writings than its %d followers", htmlFirstLineGridBrowserPath, index+1, len(probe.Markdown))
		}
	}
	for index, row := range golden.Rows {
		again := func(list []string) bool { return list == nil || len(list) == len(row.Markdown) }
		writings := browser.Rows[index]
		if !fits(writings.htmlFirstLineBrowserWritings, len(row.Markdown)) || !again(writings.LiveAgain) || !again(writings.HeadlessAgain) {
			return nil, fmt.Errorf("%s: row %d holds another count of writings than its %d followers", htmlFirstLineGridBrowserPath, index+1, len(row.Markdown))
		}
	}
	return &browser, nil
}

// htmlFirstLineMainPins is testdata/html-first-line-main.json: Go's writings at main
// (htmlFirstLineMainBase), whose renderer is htmlFirstLineMainRendererVersion, of the inputs of the
// Go golden whose digest is inputs. rows holds the digest of each row's writings over its followers
// (htmlFirstLineDigest), enter, controls and originals the writings themselves, and exchange the
// node exchange's writings. Every writing a guard leaves alone must be main's, and every guarded
// writing main's with `[]()` before the node.
type htmlFirstLineMainPins struct {
	Base            string                    `json:"base"`
	RendererVersion int                       `json:"rendererVersion"`
	Inputs          string                    `json:"inputs"`
	Enter           string                    `json:"enter"`
	Controls        []string                  `json:"controls"`
	Originals       []string                  `json:"originals"`
	Exchange        htmlFirstLineExchangePins `json:"exchange"`
	Rows            []string                  `json:"rows"`
}

// htmlFirstLineExchangePins is the node exchange's writing of the tree after Enter, and the digest
// of its writings of each row, over the row's followers, and of each control.
type htmlFirstLineExchangePins struct {
	Enter    string   `json:"enter"`
	Controls []string `json:"controls"`
	Rows     []string `json:"rows"`
}

// htmlFirstLineBrowserPins is testdata/html-first-line-main-browser.json, the browser writers'
// writings at main, which the main-pins mode of packages/proof-editor/tests/html-first-line.test.ts
// writes in the shape of htmlFirstLineMainPins, one set for each writer.
type htmlFirstLineBrowserPins struct {
	Base     string                     `json:"base"`
	Inputs   string                     `json:"inputs"`
	Live     htmlFirstLineBrowserWriter `json:"live"`
	Headless htmlFirstLineBrowserWriter `json:"headless"`
}

type htmlFirstLineBrowserWriter struct {
	Enter     string   `json:"enter"`
	Controls  []string `json:"controls"`
	Originals []string `json:"originals"`
	Rows      []string `json:"rows"`
}

// readHTMLFirstLinePins reads the file at path into pins, and fails where it was written from other
// inputs than the Go golden's.
func readHTMLFirstLinePins(path, inputs string, pins any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, pins); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	var head struct {
		Inputs string `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if head.Inputs != inputs {
		return fmt.Errorf("%s was written from the inputs %q, and the grid's are %q: write it again at main (html_first_line_grid_test.go, step 2)", path, head.Inputs, inputs)
	}
	return nil
}

// htmlFirstLineWriting is a writing as the pins and goldens hold it: the markdown, or a U+0000,
// which no writing holds, and the writer's refusal.
func htmlFirstLineWriting(markdown string, err error) string {
	if err != nil {
		return "\x00" + err.Error()
	}
	return markdown
}

// htmlFirstLineDigest names writings in a pin: the first eight bytes of the SHA-256 of the
// writings, each ended by a U+0000, in hex.
func htmlFirstLineDigest(writings []string) string {
	sum := sha256.New()
	for _, writing := range writings {
		sum.Write([]byte(writing))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil)[:8])
}

// htmlFirstLineReading is Go's reading of markdown as a record: the first eight bytes of the
// SHA-256 of Parse's tree as JSON with every block id left out, in hex, or `refused: ` and Parse's
// refusal.
func htmlFirstLineReading(markdown string) string {
	read, err := Parse(markdown)
	if err != nil {
		return "refused: " + err.Error()
	}
	encoded, err := json.Marshal(htmlFirstLineWithoutBlockIDs(read.toJSON()))
	if err != nil {
		return "unencodable: " + err.Error()
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:8])
}

func htmlFirstLineWithoutBlockIDs(node *jsonNode) *jsonNode {
	out := *node
	if _, found := node.Attrs["blockId"]; found {
		out.Attrs = make(map[string]any, len(node.Attrs))
		for name, value := range node.Attrs {
			if name != "blockId" {
				out.Attrs[name] = value
			}
		}
	}
	out.Content = make([]*jsonNode, len(node.Content))
	for index, child := range node.Content {
		out.Content[index] = htmlFirstLineWithoutBlockIDs(child)
	}
	return &out
}

// htmlFirstLineReadOutline is Go's reading of markdown outlined (htmlFirstLineOutline), or
// `refused: ` and Parse's refusal.
func htmlFirstLineReadOutline(markdown string) string {
	read, err := Parse(markdown)
	if err != nil {
		return "refused: " + err.Error()
	}
	return htmlFirstLineOutline(read)
}

// htmlFirstLineExchange is the node exchange's writing of tree, under one header and one revision
// for every block.
func htmlFirstLineExchange(tree *Node) string {
	exchange, err := RenderExchange(tree, ExchangeHeader{Base: "base", Document: "document"}, func(string) string { return "revision" })
	return htmlFirstLineWriting(exchange, err)
}

// htmlFirstLineControlTrees is each control as a tree.
func htmlFirstLineControlTrees(t testing.TB, controls []htmlFirstLineControl) []*Node {
	t.Helper()
	trees := make([]*Node, len(controls))
	for index, control := range controls {
		encoded, err := json.Marshal(control.PMJSON)
		if err != nil {
			t.Fatalf("%s: %v", control.Name, err)
		}
		tree, err := FromJSON(encoded)
		if err != nil {
			t.Fatalf("%s: %v", control.Name, err)
		}
		trees[index] = tree
	}
	return trees
}

// htmlFirstLineMainPinsOf is Go's writing of every input of the grid, as htmlFirstLineMainPins holds
// it, by this build's writers.
func htmlFirstLineMainPinsOf(t *testing.T, g *firstLineGrid, golden *htmlFirstLineGolden) htmlFirstLineMainPins {
	t.Helper()
	pins := htmlFirstLineMainPins{Base: htmlFirstLineMainBase, RendererVersion: RendererVersion, Inputs: golden.Inputs}
	pins.Enter = htmlFirstLineWriting(Render(g.enter))
	pins.Exchange.Enter = htmlFirstLineExchange(g.enter)
	for _, tree := range htmlFirstLineControlTrees(t, golden.Controls) {
		pins.Controls = append(pins.Controls, htmlFirstLineWriting(Render(tree)))
		pins.Exchange.Controls = append(pins.Exchange.Controls, htmlFirstLineDigest([]string{htmlFirstLineExchange(tree)}))
	}
	for _, original := range readHTMLFirstLineOriginals(t) {
		pins.Originals = append(pins.Originals, htmlFirstLineWriting(Render(original.tree)))
	}
	for _, row := range g.rows {
		var writings, exchanges []string
		for _, follower := range g.followersOf(row) {
			tree := g.rowTree(row, follower)
			writings = append(writings, htmlFirstLineWriting(Render(tree)))
			exchanges = append(exchanges, htmlFirstLineExchange(tree))
		}
		pins.Rows = append(pins.Rows, htmlFirstLineDigest(writings))
		pins.Exchange.Rows = append(pins.Exchange.Rows, htmlFirstLineDigest(exchanges))
	}
	return pins
}

// The pins hold main's writings of the grid's inputs as they are: written from the same inputs as
// the Go golden, by main's renderer, one for each row and control. With -update-main-pins, which
// main's renderer alone takes, the test writes them.
func TestHTMLFirstLineMainPins(t *testing.T) {
	t.Parallel()
	g := htmlFirstLineGrid(t)
	golden := g.golden(t)
	if *updateMainPins {
		if RendererVersion != htmlFirstLineMainRendererVersion {
			t.Fatalf("this build's renderer is version %d, and main's, which alone writes the pins, %d", RendererVersion, htmlFirstLineMainRendererVersion)
		}
		pins := htmlFirstLineMainPinsOf(t, g, golden)
		var encoded bytes.Buffer
		encoded.WriteString("{\n")
		for _, field := range []struct {
			name  string
			value any
		}{{"base", pins.Base}, {"rendererVersion", pins.RendererVersion}, {"inputs", pins.Inputs}, {"enter", pins.Enter}} {
			fmt.Fprintf(&encoded, "  %q: %s,\n", field.name, encodeHardBreakGridItem(t, field.value))
		}
		encoded.WriteString("  \"controls\": [\n")
		encodeHardBreakGridLines(t, &encoded, pins.Controls)
		encoded.WriteString("  ],\n  \"originals\": [\n")
		encodeHardBreakGridLines(t, &encoded, pins.Originals)
		fmt.Fprintf(&encoded, "  ],\n  \"exchange\": %s,\n  \"rows\": [\n", encodeHardBreakGridItem(t, pins.Exchange))
		encodeHardBreakGridLines(t, &encoded, pins.Rows)
		encoded.WriteString("  ]\n}\n")
		if err := os.WriteFile(htmlFirstLineMainPath, encoded.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", htmlFirstLineMainPath, err)
		}
		return
	}
	var pins htmlFirstLineMainPins
	if err := readHTMLFirstLinePins(htmlFirstLineMainPath, golden.Inputs, &pins); err != nil {
		t.Fatal(err)
	}
	if pins.Base != htmlFirstLineMainBase || pins.RendererVersion != htmlFirstLineMainRendererVersion {
		t.Errorf("%s was written at %s by renderer version %d, want main %s and version %d", htmlFirstLineMainPath, pins.Base, pins.RendererVersion, htmlFirstLineMainBase, htmlFirstLineMainRendererVersion)
	}
	if len(pins.Rows) != len(g.rows) || len(pins.Exchange.Rows) != len(g.rows) || len(pins.Controls) != len(golden.Controls) || len(pins.Exchange.Controls) != len(golden.Controls) || len(pins.Originals) != len(readHTMLFirstLineOriginals(t)) {
		t.Errorf("%s pins %d rows, %d controls and %d originals, and the grid holds %d, %d and %d", htmlFirstLineMainPath, len(pins.Rows), len(pins.Controls), len(pins.Originals), len(g.rows), len(golden.Controls), len(readHTMLFirstLineOriginals(t)))
	}
	var browser htmlFirstLineBrowserPins
	if err := readHTMLFirstLinePins(htmlFirstLineMainBrowserPath, golden.Inputs, &browser); err != nil {
		t.Fatal(err)
	}
	if browser.Base != htmlFirstLineMainBase {
		t.Errorf("%s was written at %s, want main %s", htmlFirstLineMainBrowserPath, browser.Base, htmlFirstLineMainBase)
	}
	for _, writer := range []struct {
		name string
		pins htmlFirstLineBrowserWriter
	}{{"live", browser.Live}, {"headless", browser.Headless}} {
		if len(writer.pins.Rows) != len(g.rows) || len(writer.pins.Controls) != len(golden.Controls) || len(writer.pins.Originals) != len(pins.Originals) || writer.pins.Enter == "" {
			t.Errorf("%s pins %d rows, %d controls and %d originals of the %s writer, and the grid holds %d, %d and %d", htmlFirstLineMainBrowserPath,
				len(writer.pins.Rows), len(writer.pins.Controls), len(writer.pins.Originals), writer.name, len(g.rows), len(golden.Controls), len(pins.Originals))
		}
	}
}

// htmlFirstLineOutline is tree on one line, to name a reading: each block's type, a heading's
// level, a task item's box, and each textblock's inline nodes (inlineShape).
func htmlFirstLineOutline(tree *Node) string {
	if tree == nil {
		return "nothing"
	}
	var out strings.Builder
	var visit func(node *Node)
	visit = func(node *Node) {
		out.WriteString(node.Type)
		switch node.Type {
		case "heading":
			fmt.Fprintf(&out, "%v(%s)", attrsOf[HeadingAttrs](node.Attrs.Core).Level.Value(), inlineShape(node))
			return
		case "paragraph":
			out.WriteString("(" + inlineShape(node) + ")")
			return
		case "list_item":
			if checked, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get(); task {
				fmt.Fprintf(&out, "[%t]", checked)
			}
		}
		if len(node.Children) == 0 {
			return
		}
		out.WriteString("[")
		for index, child := range node.Children {
			if index > 0 {
				out.WriteString(" ")
			}
			visit(child)
		}
		out.WriteString("]")
	}
	visit(tree)
	return out.String()
}

// htmlFirstLineDifference is how got differs from want in a failure: their outlines, or their JSON
// where the outlines are one.
func htmlFirstLineDifference(got, want *Node) string {
	gotOutline, wantOutline := htmlFirstLineOutline(got), htmlFirstLineOutline(want)
	if gotOutline == wantOutline {
		gotJSON, _ := json.Marshal(got.toJSON())
		wantJSON, _ := json.Marshal(want.toJSON())
		gotOutline, wantOutline = string(gotJSON), string(wantJSON)
	}
	return fmt.Sprintf("\n\t%s\nwant\n\t%s", gotOutline, wantOutline)
}
