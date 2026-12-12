package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This file builds the grid of textblocks that open with inline HTML (htmlFirstLineGrid), the rule
// that says which of its rows each writer's line puts in R1 (htmlFirstLineR1), and the two goldens
// the grid is written to: testdata/html-first-line-grid.json, which
// TestEachWriterKeepsABlockThatOpensWithHTML writes with -update, and
// testdata/html-first-line-grid-browser.json, the browser editor's writers' writing of every row of
// the first, which packages/proof-editor/tests/html-first-line.test.ts writes in its update mode
// and which the Go test reads. html_first_line_test.go holds the tests. After any change to a writer
// or to the grid, regenerate the three files in these four steps, in this order, and commit them
// together:
//
//  1. testdata/html-first-line.json, the controls, which the grid's values decide:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestTheHTMLFirstLineControlsAreShapesOutsideTheRule$' -update
//
//  2. testdata/html-first-line-grid.json, the Go golden, which fails while the browser golden was
//     written from other inputs:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestEachWriterKeepsABlockThatOpensWithHTML$' -update
//
//  3. testdata/html-first-line-grid-browser.json, the browser golden: the update mode of
//     packages/proof-editor/tests/html-first-line.test.ts.
//  4. testdata/html-first-line-grid.json again, which now writes the verdicts on the browser
//     writers' lines (editorR1, goOpens) into it:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestEachWriterKeepsABlockThatOpensWithHTML$' -update
//
// A change of the grid's rows or controls also changes the pins of main's bytes, which -update
// does not write (updateMainPins in html_first_line_test.go).

// htmlFirstLineAccepted names the record that accepted the composite, unclosed and mark-span
// classes (htmlFirstLineClass) for text substitution. The golden carries it beside the values whose
// expected trees it authorizes: only a value of one of those classes reads back as text, and only
// in a row whose line opens a block of HTML (htmlFirstLineR1).
const htmlFirstLineAccepted = "dispatch://LINUX-3568/comment/2c31535e-1743-415c-8407-4d1c257a375f"

var (
	htmlFirstLineGridPath        = filepath.Join("testdata", "html-first-line-grid.json")
	htmlFirstLineGridBrowserPath = filepath.Join("testdata", "html-first-line-grid-browser.json")
	htmlFirstLineControlsPath    = filepath.Join("testdata", "html-first-line.json")
	htmlMarkSpansPath            = filepath.Join("testdata", "html-mark-spans.json")
)

// htmlFirstLineEnterCorpus is the corpus file whose document the Enter row splits: Enter right after
// `Ctrl` moves `</kbd>` and the sublist under it into an item of their own.
const htmlFirstLineEnterCorpus = "inline-html-split-in-a-list-item.md"

// htmlFirstLinePlaceholder is the text that stands, alone, at the start of each container's
// textblock, where a row's nodes go.
const htmlFirstLinePlaceholder = "PHX"

// htmlFirstLineProbeText is the text a probe stands in the html node's place: a letter no writer
// escapes and no container holds, so what a writer writes after it on its line is what that writer
// writes after the node there (htmlFirstLineRest).
const htmlFirstLineProbeText = "Q"

// htmlFirstLineClass is what a value's node reads back as in a row whose line opens a block of HTML
// (htmlFirstLineR1). A kept value both readers read, written so that no block opens, as one html
// node of the value; a value of the three accepted classes (htmlFirstLineAccepted) no Markdown
// keeps as one node in both readers, so its node reads back as a text node of its characters.
type htmlFirstLineClass string

const (
	keptHTML htmlFirstLineClass = ""
	// compositeHTML opens a block of HTML and holds more than one construct, or a construct and
	// text: Go's reader reads one inline construct as an html node, and the engine reads several
	// as one only as a whole block of HTML, which Go refuses.
	compositeHTML htmlFirstLineClass = "composite"
	// unclosedHTML opens a block of HTML and is no complete construct, which both readers read as
	// text inline.
	unclosedHTML htmlFirstLineClass = "unclosed"
	// markSpanHTML is an opening `<span>` tag a reader's recognizer takes as a mark's opening
	// (testdata/html-mark-spans.json), which that reader reads as a mark and no node.
	markSpanHTML htmlFirstLineClass = "markSpan"
)

// htmlFirstLineKinds is one value of each kind of block of HTML, of goldmark's own (`<meta>`,
// `<script/>`), and the lone tag the Enter row holds, which stand in every container.
var htmlFirstLineKinds = []string{
	"<kbd>", "</kbd>", "<div>", "<pre>", "<!-- c -->", "<?x?>", "<!X>", "<![CDATA[x]]>", "<meta>", "<script/>",
}

// htmlFirstLineComposites are the values of the composite class, which stand in every container.
var htmlFirstLineComposites = []string{
	"<div>x</div>", "<!-- a --><b>", "<pre>x</pre>", "<div>**x**</div>", "<div> text", "<!-- a --> b",
	"<?x?> y", "<![CDATA[x]]> y", "<!X> y", "<script>a()</script>",
	"<div> ", "</kbd> ", "</kbd>\t", "<kbd> ", "<?>x", "<?> tail",
}

// htmlFirstLineUnclosed are the values of the unclosed class, which stand in every container.
var htmlFirstLineUnclosed = []string{
	"<!-- c", "<?x", "<![CDATA[x", "<!X", "<div", "<pre", "<div x", "<script",
	"<script\f>", "<PRE\fx", "<style\f",
}

// htmlFirstLineGoldmarkUnclosed are values of the unclosed class that goldmark's block parser alone
// opens a block of HTML on, and micromark reads as text: a closing tag with spaces after its slash,
// or one `/>` ends. goldmark's type 7 (htmlBlockType7Regexp) opens one on a line of the tag and
// nothing but spaces after it alone (aloneOnly); its type 6 (htmlBlockType6Regexp) opens one on a
// closing tag of a block-level name whatever follows it. Each stands at the top level alone: the
// rule judges the line alone, whatever its container.
var htmlFirstLineGoldmarkUnclosed = []htmlFirstLineGoldmarkValue{
	{"</ kbd>", true}, {"</kbd />", true}, {`</ kbd a="b">`, true}, {"</ div>", false},
}

// htmlFirstLineGoldmarkValue is a value of htmlFirstLineGoldmarkUnclosed: its HTML, and whether
// goldmark opens a block on it only alone on its line.
type htmlFirstLineGoldmarkValue struct {
	html      string
	aloneOnly bool
}

// htmlFirstLineGoldmarkExclusions are lines goldmark's type 7 matches and opens no block on, a raw
// name (`script`) and a closing tag that holds an attribute and no space after its slash, which
// micromark reads as text too: rows outside R1 that pin main's bytes, and that hold the browser
// writers' goldmark rule to the exclusions (goOpens). Each stands at the top level alone.
var htmlFirstLineGoldmarkExclusions = []string{"</ script>", `</kbd a="b">`}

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
// added to (htmlFirstLineGrid): each markdown is read alone. A list stands as an ordered list
// (orderedList) where a bullet list follows the textblock already, so two lists of one kind never
// stand side by side.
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

// htmlFirstLineEnterJSON is the tree the live editor holds after Enter right after `Ctrl` in the
// document of htmlFirstLineEnterCorpus, as the editor wrote it (its block ids left out): `</kbd>`
// alone in the paragraph of a new second item, with the sublist `Bravo` under that item.
const htmlFirstLineEnterJSON = `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` +
	`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Alpha "},{"type":"html","attrs":{"value":"<kbd>"}},{"type":"text","text":"Ctrl"}]}]},` +
	`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"html","attrs":{"value":"</kbd>"}}]},` +
	`{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Bravo"}]}]}]}]},` +
	`{"type":"list_item","attrs":{"label":"\u2022","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Charlie"}]}]}]}]}`

// htmlMarkSpanEntry is a value of testdata/html-mark-spans.json, the one list both writers' rule of
// the mark-span class is held to: an opening `<span>` tag, a lone `</span>` or a plain span, the
// recognizers that take it as a mark's opening (Go's parseAnchorMark, the engine's
// parseProofSpanToken and parseDispatchSpanToken, the last one's values but `ask` refused by every
// engine parse), and whether it is of the class, which it is exactly where one takes it.
type htmlMarkSpanEntry struct {
	HTML     string   `json:"html"`
	TakenBy  []string `json:"takenBy"`
	MarkSpan bool     `json:"markSpan"`
}

// readHTMLMarkSpans reads testdata/html-mark-spans.json.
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

// firstLineGrid is the grid: each value, container, follower and following block, and the rows
// that put a value's node, then a follower, at the start of a container's textblock. A row's tree
// is built from them (tree), as every reader of the golden builds it. The probes are no rows of the
// grid: each puts the probe's text where a row puts the node, so that a writer's writing of it
// shows what that writer writes after the node on its line (htmlFirstLineRest).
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

// firstLineContainer is a container: its tree, the path to the textblock the text PHX opens in it
// (each index into the children of the node above), and whether a task item's box stands before
// that textblock, which no rule judges (taskBox). A container a following block was added to names
// the container it was added to (base), the block (block, an index of htmlFirstLineBlocks), the
// depth along base's path that the block stands after (depth: right after the textblock at the
// path's last index, after the node holding it one less), and the deepest depth where the tree
// with the block validates and Go's writing of it reads with the block there (firstDepth): depth is
// firstDepth unless the probe there is no written container's (withBlock). All four are -1 for the
// others. Its tree is the reading of Go's writing of base with the block (written), but where
// htmlFirstLineProbeInputs sets a field of it.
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
// Go's writing of it (withBlock): the following list's spread is set to spread, the one value with
// which every writer's writing of the container's probe reads back as the probe, in both readers,
// and each writer writes that reading again as it is
// (dispatch://LINUX-3568/comment/b360fd4f-6b41-472a-8d6f-7b387f2d8b25).
type htmlFirstLineProbeInput struct {
	base, block string
	spread      bool
}

// htmlFirstLineProbeInputs is every container whose input is not the reading of Go's writing of it,
// which withBlock applies. In a quote, both browser writers write a blank line between the ordered
// list and the bullet list after it, which both readers read as a spread ordered list, so only a
// spread one reads back from every writer. Each other container's probe reads back from every
// writer as it is. TestTheHTMLFirstLineGridHoldsEveryValueContainerFollowerAndBlock pins the
// combination, the field, its value and the probe's writings apart from this list.
var htmlFirstLineProbeInputs = []htmlFirstLineProbeInput{
	{base: "in a quote before a list", block: "a list", spread: true},
}

// htmlFirstLineProbeInputOf is the entry of htmlFirstLineProbeInputs for block after base, and
// false where none is.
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
// ending, as asWritten gives the tree with a soft break in its place (editorAfter, editorRead), as
// hardBreakGridValue.readBack reads them. Every other follower reads back as it is.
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

// htmlFirstLineValues are the grid's values, each once, in this order: every single-line value of
// hardBreakGridValues (each name of goldmarkBlockTags, htmlRawNames and htmlBlockNames, and span
// and custom-el, in each one-line form, in lower and upper case; a comment, a processing
// instruction, a declaration of each case and a CDATA section), at the top level alone; one value
// of each kind (htmlFirstLineKinds), each value of the composite and unclosed classes, and each
// span of testdata/html-mark-spans.json, in every container; then the goldmark-only unclosed
// values and the exclusions of goldmark's type 7, at the top level alone.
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
	return values
}

// htmlFirstLineGrid builds the grid. Each of its values (htmlFirstLineValues) stands before every
// follower, at the top level or in every container as the value says. Each value of
// htmlFirstLineBlockValues stands, alone, before each following block in every container. Each
// container is the reading of its markdown, its block ids from a counter.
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

// htmlFirstLineContainerOf is the container markdown reads as, its block ids from a counter.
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
// textblock where the document is still a written container: right after the textblock, or, where
// that does not hold, right after the nearest node above it where it does. A place holds where the
// tree validates (Validate), Go's reader reads Go's writing of it with the block there, and the
// writing of its probe (htmlFirstLineProbeOf) is a written container's (htmlFirstLineVerdict.written):
// a typed block of paragraphs alone holds no list, a reading stands only at its decision's end,
// and an ask's display draws paragraphs alone, so the block follows the decision or the ask there.
// The container is the reading of Go's writing of that tree, so that its attributes, a list's
// spread among them, are what Go's reader gives it, which still holds the block there; where
// htmlFirstLineProbeInputs names the container, the following list's spread is its entry's.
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
			refused = append(refused, fmt.Sprintf("at depth %d: Go writes %q, which Go reads with no textblock opening with PHX that deep (%v)", depth, written, err))
			continue
		}
		path, found := htmlFirstLinePlaceholderPath(reread)
		if !found || depth >= len(path) {
			refused = append(refused, fmt.Sprintf("at depth %d: Go writes %q, which Go reads with no textblock opening with PHX that deep (%v)", depth, written, err))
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
// grid: this build reads a plan role's typed block and writes none (refuseUncreatable), so it
// refuses every writing in a plan role, a probe's and a row's alike, for that alone.
const htmlFirstLineUnwritable = `outside Proof schema: this Dispatch build reads typed block "plan_role" but cannot write it yet. Remove it from your markdown, or write it again after the next release`

// htmlFirstLineDisplayModes are the display reads a writing is drawn in (ReadForDisplay).
var htmlFirstLineDisplayModes = []struct {
	name string
	mode DisplayMode
}{{"DisplayVersion", DisplayVersion}, {"DisplayLatest", DisplayLatest}}

// htmlFirstLineVerdict is what the checks of a written document answer of a writing that Go's
// reader reads: ParseForWrite's refusal, "" where it takes the writing, and whether ReadForDisplay
// draws it, in each of htmlFirstLineDisplayModes, as Parse reads it but for the server-owned
// attributes the mode strips (displayModeSteps). A row's writing must answer what its probe's does
// in the same container before the same follower: what those checks refuse there is the
// container's, not the node's.
type htmlFirstLineVerdict struct {
	WriteRefusal string
	Displays     [2]bool
}

// written reports whether the verdict is a written container's: ParseForWrite takes the writing,
// or refuses it as it refuses the probe of the container it was made from (base), and each display
// read draws it as Parse reads it.
func (v htmlFirstLineVerdict) written(base htmlFirstLineVerdict) bool {
	return (v.WriteRefusal == "" || v.WriteRefusal == base.WriteRefusal) && v.Displays == [2]bool{true, true}
}

// htmlFirstLineVerdictOf is the verdict on written, whose reading by Parse is read.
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

// htmlFirstLineContainerVerdict is the verdict on Go's writing of container's probe
// (htmlFirstLineProbeOf), which Go's reader must read.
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

// htmlFirstLinePlaceholderPath is the path from tree to the textblock the text PHX opens, each index
// into the children of the node above, and false unless exactly one text node of tree is PHX and it
// opens a paragraph or a heading.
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

// htmlFirstLineNode is an html node holding value.
func htmlFirstLineNode(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

// htmlFirstLineFollowers are the followers, each mark as Go's reader gives it: nothing; the text
// ` tail`; `bold` under each mark of renderedMarkTypes, then ` tail`; a hard break and `next`; a
// soft break and `next`; the text "\nnext"; the html node `<i>`; an image; and a footnote
// reference, whose definition the document ends with.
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
// document's end, and each run of text nodes that stand side by side under the same marks joined,
// as both readers join them.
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

// rowTree is row's tree before follower: the value's html node, then the follower.
func (g *firstLineGrid) rowTree(row firstLineRow, follower int) *Node {
	before := g.followers[follower]
	return g.tree(row.container, htmlFirstLineNode(g.values[row.value].html), before.after, before.tail)
}

// probeTree is the probe's tree in container before follower: the probe's text in the node's place.
func (g *firstLineGrid) probeTree(container, follower int) *Node {
	before := g.followers[follower]
	return g.tree(container, &Node{Type: "text", Text: htmlFirstLineProbeText}, before.after, before.tail)
}

// want is the tree a writer's writing of row before follower must read back as where that
// writer's line puts the row in R1 (htmlFirstLineR1): the row's tree, its follower as that writer's
// writing of it reads back (read for Go's writer, editorRead for the browser editor's), and its
// node as a text node of its characters where its value is of an accepted class. Outside R1 a
// writing must be main's, which the goldens pin byte for byte and gen/compare-writers.ts compares
// with main's: no tree is wanted there.
func (g *firstLineGrid) want(row firstLineRow, follower int, editor bool) *Node {
	value := g.values[row.value]
	first := htmlFirstLineNode(value.html)
	if value.class != keptHTML {
		first = &Node{Type: "text", Text: value.html}
	}
	before := g.followers[follower]
	read := before.read
	if editor {
		read = before.editorRead
	}
	return g.tree(row.container, first, read, before.tail)
}

// wantFromInput is want made from the row's tree by R1's two exceptions alone: the node of an
// accepted class as a text node of its characters, and a soft break or a line feed in text read
// as hardBreakGridValue.readBack reads it, asWritten of the tree, the browser editor's writers'
// line feed a soft break first.
func (g *firstLineGrid) wantFromInput(row firstLineRow, follower int, editor bool) *Node {
	value := g.values[row.value]
	first := htmlFirstLineNode(value.html)
	if value.class != keptHTML {
		first = &Node{Type: "text", Text: value.html}
	}
	before := g.followers[follower]
	after := before.after
	if editor && before.editorAfter != nil {
		after = before.editorAfter
	}
	tree := g.tree(row.container, first, after, before.tail)
	if before.breaks {
		return asWritten(tree)
	}
	return tree
}

// followersOf is each follower row stands before.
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

// rowName names row before follower in a failure.
func (g *firstLineGrid) rowName(row firstLineRow, follower int) string {
	value := "the probe"
	if row.value >= 0 {
		value = fmt.Sprintf("%q", g.values[row.value].html)
	}
	return fmt.Sprintf("%s %s %s", value, g.followers[follower].name, g.containers[row.container].name)
}

// htmlFirstLineEnterTree is htmlFirstLineEnterJSON's tree, its block ids from a counter.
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

// firstLineOpensHTML reports whether line, a textblock's first line from its first inline node to
// the line's end as a writer writes it, opens a block of HTML in either reader there, as Go's
// writer judges its own line (opensHTMLBlockAlone): the browser editor's parser's seven kinds, or
// a block Go's reader refuses the line for, goldmark's own beyond them included.
func firstLineOpensHTML(line string) bool {
	return opensHTMLBlockAlone([]byte(line))
}

// htmlFirstLineR1 is R1's verdict on one writer's writing of a row: whether the textblock's first
// line, value and then rest (what that writer writes after the node on the line,
// htmlFirstLineRest), opens a block of HTML in either reader, where no task item's box stands
// before the node (taskBox). It reads the line as the writer writes it, rest included: a lone tag
// opens a block only where nothing but spaces and tabs follows it, and the browser editor's writers
// end the line after the node where Go writes a soft break as a space and a line feed in text as a
// backslash. The Go golden records it for each writer's line (r1, editorR1).
func htmlFirstLineR1(taskBox bool, value, rest string) bool {
	return !taskBox && firstLineOpensHTML(value+rest)
}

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

// htmlFirstLineGolden is testdata/html-first-line-grid.json. Every tree is in Node.JSON's form.
//
// A row's tree is its container's tree with the text PHX replaced by the row's first node (the
// html node `html` holding values[value].html) and its follower's after, the follower's tail
// appended to the document, and text nodes side by side under the same marks joined. A probe's tree
// is the same with the text node `probe` in the html node's place. A row's followers are its
// followers' indexes, or every follower in order where it names none, and each list of a row or a
// probe holds one entry per follower of it.
//
// For each follower, r1 holds whether Go's line puts the row in R1 (htmlFirstLineR1, over what Go
// writes after the probe's text in the probe of the row's container and follower), and editorR1
// whether the browser editor's writers' line does (over what the live editor writes after it, in
// the browser golden), each nil where no follower's does, true where every one's does, and else one
// entry per follower; goOpens likewise holds whether Go's reader refuses the browser writers' line
// alone for a block of HTML, what the browser writers' goldmark-only rule must answer. editorR1 and
// goOpens are set only where editorVerdicts is.
//
// Where a writer's line puts a row in R1, both readers must read that writer's writing back as the
// row's tree with read (Go's writer) or editorRead (the browser editor's writers) in the place of
// after, and the first node a text node of its characters where the value's class is one of those
// accepted (accepted). Outside R1 no tree is wanted: such a writing is pinned here and in the
// browser golden, and gen/compare-writers.ts compares it with main's.
//
// markdown is Go's writing of each row and probe, and again, where any differs, Go's writing of its
// reading of it: "" where that is the first writing. inputs is the SHA-256, in hex, of the golden's
// JSON (encoding/json, compact) before any writing, verdict or digest is set in it; the browser
// golden carries the inputs it was written from.
type htmlFirstLineGolden struct {
	Accepted       string                         `json:"accepted"`
	Inputs         string                         `json:"inputs"`
	EditorVerdicts bool                           `json:"editorVerdicts"`
	HTML           *jsonNode                      `json:"html"`
	Probe          *jsonNode                      `json:"probe"`
	Containers     []htmlFirstLineGoldenContainer `json:"containers"`
	Followers      []htmlFirstLineGoldenFollower  `json:"followers"`
	Blocks         []string                       `json:"blocks"`
	Values         []htmlFirstLineGoldenValue     `json:"values"`
	Enter          htmlFirstLineGoldenEnter       `json:"enter"`
	Probes         []htmlFirstLineGoldenProbe     `json:"probes"`
	Rows           []htmlFirstLineGoldenRow       `json:"rows"`
}

// htmlFirstLineGoldenContainer is a container (firstLineContainer): taskBox where a task item's box
// stands before its textblock, and base, block and depth where a following block was added to
// container base, block naming one of blocks and depth the place along base's textblock's path the
// block stands after, which the probe alone chose (withBlock).
type htmlFirstLineGoldenContainer struct {
	Name    string    `json:"name"`
	Tree    *jsonNode `json:"tree"`
	TaskBox bool      `json:"taskBox,omitempty"`
	Base    *int      `json:"base,omitempty"`
	Block   *int      `json:"block,omitempty"`
	Depth   *int      `json:"depth,omitempty"`
}

// htmlFirstLineGoldenFollower is a follower (firstLineFollower). breaks marks a soft break or a line
// feed in text, where read and editorRead differ from after.
type htmlFirstLineGoldenFollower struct {
	Name       string      `json:"name"`
	After      []*jsonNode `json:"after"`
	Read       []*jsonNode `json:"read"`
	EditorRead []*jsonNode `json:"editorRead"`
	Tail       []*jsonNode `json:"tail,omitempty"`
	Breaks     bool        `json:"breaks,omitempty"`
}

// htmlFirstLineGoldenValue is a value: its class where it is one of the accepted ones, and every
// where it stands in every container.
type htmlFirstLineGoldenValue struct {
	HTML  string             `json:"html"`
	Class htmlFirstLineClass `json:"class,omitempty"`
	Every bool               `json:"every,omitempty"`
}

// htmlFirstLineGoldenEnter is the Enter row: the corpus file it splits and where, the tree after
// Enter, which every writer's writing must read back as, Go's writing of its probe (`</kbd>`
// replaced by the probe's text), and Go's writing of it, where r1 says Go's line puts it in R1.
type htmlFirstLineGoldenEnter struct {
	Corpus   string    `json:"corpus"`
	Caret    string    `json:"caret"`
	Tree     *jsonNode `json:"tree"`
	Probe    string    `json:"probe"`
	Markdown string    `json:"markdown"`
	R1       bool      `json:"r1"`
}

// htmlFirstLineGoldenProbe is a probe, no row of the grid: Go's writing of the probe's tree in its
// container before each of its followers.
type htmlFirstLineGoldenProbe struct {
	Container int      `json:"container"`
	Followers []int    `json:"followers,omitempty"`
	Markdown  []string `json:"markdown"`
}

// htmlFirstLineGoldenRow is a row of the grid.
type htmlFirstLineGoldenRow struct {
	Value     int      `json:"value"`
	Container int      `json:"container"`
	Followers []int    `json:"followers,omitempty"`
	Markdown  []string `json:"markdown"`
	Again     []string `json:"again,omitempty"`
	R1        any      `json:"r1,omitempty"`
	EditorR1  any      `json:"editorR1,omitempty"`
	GoOpens   any      `json:"goOpens,omitempty"`
}

// htmlFirstLineBrowserGolden is testdata/html-first-line-grid-browser.json, the browser editor's
// writers' writing of the Go golden, which packages/proof-editor/tests/html-first-line.test.ts
// writes in its update mode, and otherwise fails on any byte it writes otherwise. inputs is the Go
// golden's inputs it was written from. Each probe and each row is the Go golden's of the same index,
// and each of its lists holds one writing per follower of that probe or row: live is the live
// editor's writing of its tree (setDocumentJSON, then getMarkdown), headless the headless engine's
// (serializeMarkdown); liveAgain and headlessAgain are each writer's writing of the engine's reading
// of its first writing, "" where that is the first writing, the list left out where every one is.
// enter holds the same of the Go golden's tree after Enter, and each writer's writing of its probe;
// its second holds the tree the live editor holds after a second Enter on the corpus file, block
// ids left out, and each writer's writing of it, which Go's reader must read back as that tree.
// A writer that throws on a tree fails the update: the file holds every writing.
type htmlFirstLineBrowserGolden struct {
	Inputs string                         `json:"inputs"`
	Probes []htmlFirstLineBrowserWritings `json:"probes"`
	Rows   []htmlFirstLineBrowserWritings `json:"rows"`
	Enter  htmlFirstLineBrowserEnter      `json:"enter"`
}

type htmlFirstLineBrowserWritings struct {
	Live          []string `json:"live"`
	Headless      []string `json:"headless"`
	LiveAgain     []string `json:"liveAgain,omitempty"`
	HeadlessAgain []string `json:"headlessAgain,omitempty"`
}

type htmlFirstLineBrowserEnter struct {
	Live          string                           `json:"live"`
	Headless      string                           `json:"headless"`
	LiveAgain     string                           `json:"liveAgain,omitempty"`
	HeadlessAgain string                           `json:"headlessAgain,omitempty"`
	ProbeLive     string                           `json:"probeLive"`
	ProbeHeadless string                           `json:"probeHeadless"`
	Second        *htmlFirstLineBrowserSecondEnter `json:"second,omitempty"`
}

// htmlFirstLineBrowserSecondEnter is the tree after a second Enter, in ProseMirror's JSON, and each
// browser writer's writing of it.
type htmlFirstLineBrowserSecondEnter struct {
	Tree     json.RawMessage `json:"tree"`
	Live     string          `json:"live"`
	Headless string          `json:"headless"`
}

// golden is the grid as the golden holds it, every writing, verdict and the digest unset but
// inputs, which is set from the rest.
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
		Accepted: htmlFirstLineAccepted,
		HTML:     htmlFirstLineNode("").toJSON(),
		Probe:    (&Node{Type: "text", Text: htmlFirstLineProbeText}).toJSON(),
		Enter:    htmlFirstLineGoldenEnter{Corpus: htmlFirstLineEnterCorpus, Caret: "after Ctrl", Tree: g.enter.toJSON()},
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

// readHTMLFirstLineBrowserGolden reads the browser golden, and fails where it does not exist, was
// written from other inputs than golden's, or holds another count of probes, rows or writings.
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
		again := func(list []string) bool { return list == nil || len(list) == count }
		return len(writings.Live) == count && len(writings.Headless) == count && again(writings.LiveAgain) && again(writings.HeadlessAgain)
	}
	if len(browser.Probes) != len(golden.Probes) || len(browser.Rows) != len(golden.Rows) {
		return nil, fmt.Errorf("%s holds %d probes and %d rows, want %d and %d", htmlFirstLineGridBrowserPath, len(browser.Probes), len(browser.Rows), len(golden.Probes), len(golden.Rows))
	}
	for index, probe := range golden.Probes {
		if !fits(browser.Probes[index], len(probe.Markdown)) {
			return nil, fmt.Errorf("%s: probe %d holds another count of writings than its %d followers", htmlFirstLineGridBrowserPath, index+1, len(probe.Markdown))
		}
	}
	for index, row := range golden.Rows {
		if !fits(browser.Rows[index], len(row.Markdown)) {
			return nil, fmt.Errorf("%s: row %d holds another count of writings than its %d followers", htmlFirstLineGridBrowserPath, index+1, len(row.Markdown))
		}
	}
	if enter := browser.Enter; enter.Live == "" || enter.Headless == "" || enter.ProbeLive == "" || enter.ProbeHeadless == "" {
		return nil, fmt.Errorf("%s holds no writing of the tree after Enter or of its probe by each writer", htmlFirstLineGridBrowserPath)
	}
	if second := browser.Enter.Second; second == nil || len(second.Tree) == 0 || second.Live == "" || second.Headless == "" {
		return nil, fmt.Errorf("%s holds no tree after a second Enter, or no writing of it by each writer (enter.second)", htmlFirstLineGridBrowserPath)
	}
	return &browser, nil
}

// encodeHTMLFirstLineGolden is golden as the file holds it: each container, follower, value, probe
// and row compact on a line of its own, its HTML written as it is rather than escaped, as the hard
// break grid's golden is (encodeHardBreakGrid).
func encodeHTMLFirstLineGolden(t *testing.T, golden *htmlFirstLineGolden) []byte {
	t.Helper()
	var out bytes.Buffer
	field := func(name string, value any) {
		fmt.Fprintf(&out, "  %q: ", name)
		out.Write(encodeHardBreakGridItem(t, value))
		out.WriteString(",\n")
	}
	field("accepted", golden.Accepted)
	field("inputs", golden.Inputs)
	field("editorVerdicts", golden.EditorVerdicts)
	field("html", golden.HTML)
	field("probe", golden.Probe)
	out.WriteString("  \"containers\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Containers)
	out.WriteString("  ],\n  \"followers\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Followers)
	out.WriteString("  ],\n")
	field("blocks", golden.Blocks)
	out.WriteString("  \"values\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Values)
	out.WriteString("  ],\n")
	field("enter", golden.Enter)
	out.WriteString("  \"probes\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Probes)
	out.WriteString("  ],\n  \"rows\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Rows)
	out.WriteString("  ]\n")
	return append([]byte("{\n"), append(out.Bytes(), "}\n"...)...)
}

// htmlFirstLineOutline is tree on one line, to name a reading in a failure: each block's type, a
// heading's level, a task item's box, and each textblock's inline nodes (inlineShape).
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
