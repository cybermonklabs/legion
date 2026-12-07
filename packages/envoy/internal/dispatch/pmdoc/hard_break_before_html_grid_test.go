package pmdoc

import (
	"bytes"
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

// updateGoldens has a test that holds this build to a golden write the golden instead:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine$' -update
var updateGoldens = flag.Bool("update", false, "rewrite testdata/hard-break-before-html-grid.json from what TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine computes")

// hardBreakGridPath is the golden of the grid (hardBreakGrid), which
// packages/proof-editor/tests/hard-break-before-html.test.ts holds the browser editor's writers
// and its engine to.
var hardBreakGridPath = filepath.Join("testdata", "hard-break-before-html-grid.json")

// goldmarkBlockTags is goldmark's list of block-level names, allowedBlockTags in
// parser/html_block.go of github.com/yuin/goldmark v1.8.6, on which its block parser, which Go's
// reader keeps, opens a block of HTML of kind 6.
var goldmarkBlockTags = []string{
	"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
	"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption",
	"figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head",
	"header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem", "meta",
	"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section", "summary",
	"table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
}

// hardBreakGridContainers are where the grid's paragraph stands: its name, what Go writes before
// the HTML's line and on it before the HTML, which is also the markdown that with `<i>a</i>` after
// it reads as the paragraph and its containers, and the prefix Go writes each later line of the
// paragraph behind.
var hardBreakGridContainers = []struct{ name, before, prefix string }{
	{"at the top level", "x\\\n", ""},
	{"in a bullet list item", "- x\\\n  ", "  "},
	{"in a quote", "> x\\\n> ", "> "},
}

// hardBreakGridValue is an html node's value and what follows it in the paragraph: the text tail,
// a hard break and the text `y` (broken), or nothing.
type hardBreakGridValue struct {
	html, tail string
	broken     bool
}

// after is the markdown Go writes after the value's HTML, the prefix of the paragraph's later
// lines being prefix.
func (v hardBreakGridValue) after(prefix string) string {
	if v.broken {
		return "\\\n" + prefix + "y"
	}
	return v.tail
}

// nodes is the paragraph's nodes after its hard break: an html node holding the value's HTML, as
// html is, and what follows it, a hard break being as hardBreak is.
func (v hardBreakGridValue) nodes(html, hardBreak *Node) []*Node {
	node := cloneNode(html)
	node.Attrs["value"] = v.html
	nodes := []*Node{node}
	switch {
	case v.broken:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: "y"})
	case v.tail != "":
		nodes = append(nodes, &Node{Type: "text", Text: v.tail})
	}
	return nodes
}

// String names the value in the golden and in a failure.
func (v hardBreakGridValue) String() string {
	if v.broken {
		return fmt.Sprintf("%q, a hard break and y", v.html)
	}
	return fmt.Sprintf("%q", v.html+v.tail)
}

// hardBreakGridValues is every value of the grid: each name of goldmark's block-level list, of the
// raw names and of the browser editor's parser's block-level list, and `span` and `custom-el`,
// which are in none of them, in each of the forms below, its name in lower and in upper case; and
// a comment, a processing instruction, a declaration in either case, and a CDATA section. Whether
// goldmark opens a block on a tag a tab separates from its attributes turns on the whole line, so
// those forms stand alone, before the text `tail`, before a hard break, and closed by `/>`.
func hardBreakGridValues() []hardBreakGridValue {
	names := slices.Concat(goldmarkBlockTags, htmlRawNames, htmlBlockNames, []string{"span", "custom-el"})
	slices.Sort(names)
	names = slices.Compact(names)
	forms := []hardBreakGridValue{
		{html: "<%s>"}, {html: "</%s>"}, {html: "<%s/>"}, {html: "<%s >"}, {html: "<%s\t>"},
		{html: "<%s\t/>"}, {html: "</%s\t>"}, {html: `<%s a="b">`}, {html: "<%s\ta=\"b\">"},
		{html: `<%s a="b">`, tail: "tail"}, {html: "<%s\ta=\"b\">", tail: "tail"},
		{html: "<%s\ta=\"b\">", broken: true}, {html: "<%s\ta=\"b\"/>"},
	}
	var values []hardBreakGridValue
	for _, name := range names {
		for _, cased := range []string{name, strings.ToUpper(name)} {
			for _, form := range forms {
				form.html = fmt.Sprintf(form.html, cased)
				values = append(values, form)
			}
		}
	}
	for _, html := range []string{"<!-- c -->", "<?x?>", "<!DOCTYPE html>", "<!doctype html>", "<![CDATA[x]]>"} {
		values = append(values, hardBreakGridValue{html: html}, hardBreakGridValue{html: html, tail: "tail"})
	}
	return values
}

// hardBreakGrid is the golden: each container's tree, whose first paragraph holds the text x and
// a hard break, and each value's nodes, which follow the break in that paragraph to make a row's
// tree, with Go's writing of the row's tree in each container. The headless engine must read Go's
// writing back as the tree, and the browser editor's writers must write it (with `*` for a bullet
// list's `-`). It holds each container's tree once rather than each row's, so it stays small.
type hardBreakGrid struct {
	Containers []hardBreakGridContainer `json:"containers"`
	Values     []hardBreakGridEntry     `json:"values"`
}

type hardBreakGridContainer struct {
	Name string    `json:"name"`
	Tree *jsonNode `json:"tree"`
}

// hardBreakGridEntry is a value: its name, its nodes, and Go's writing in each container, in the
// order of hardBreakGrid.Containers.
type hardBreakGridEntry struct {
	Name     string      `json:"name"`
	After    []*jsonNode `json:"after"`
	Markdown []string    `json:"markdown"`
}

// After a hard break, Go writes four spaces before inline HTML (four columns past the paragraph's
// content) exactly where its reader refuses the line written with no indent, for a block of HTML
// (ErrBlockHTML): one goldmark's block parser opens, or one the browser editor's parser opens where
// goldmark reads a paragraph's line (browserBlockHTML). Everywhere else the HTML stands at the
// start of its line. The rows are each value of hardBreakGridValues in a paragraph of the text `x`,
// a hard break, the html node and what the value puts after it, at the top level, in a bullet list
// item and in a quote, each tree the reading of the text, a hard break and `<i>a</i>` there with
// the value in place of `<i>a</i>`. The test asks Parse whether it refuses the text with the HTML
// unindented, apart from the writer, and holds Render to writing four spaces before the HTML
// exactly there, and Parse to reading Go's writing back as the tree.
//
// A value that is not one inline html node when read, four columns in where no block opens, is
// skipped and counted. The rows are the golden hardBreakGridPath, which the browser editor's half
// of the rule reads; -update writes it, and the test fails where it differs from what it computes.
func TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine(t *testing.T) {
	t.Parallel()
	bases := make([]*Node, len(hardBreakGridContainers))
	var grid hardBreakGrid
	var html, hardBreak *Node
	for index, container := range hardBreakGridContainers {
		markdown := container.before + "<i>a</i>\n"
		tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("ParseWithBlockIDs(%q): %v", markdown, err)
		}
		paragraph := hardBreakGridParagraph(tree)
		if got := inlineShape(paragraph); got != "text x, hardbreak, html <i>, text a, html </i>" {
			t.Fatalf("%q reads as a paragraph of %s, want the text x, a hard break and <i>a</i>", markdown, got)
		}
		hardBreak, html = paragraph.Children[1], paragraph.Children[2]
		paragraph.Children = paragraph.Children[:2]
		bases[index] = tree
		grid.Containers = append(grid.Containers, hardBreakGridContainer{Name: container.name, Tree: tree.toJSON()})
	}
	skipped, indented := 0, 0
	for _, value := range hardBreakGridValues() {
		after := value.nodes(html, hardBreak)
		top := hardBreakGridTree(bases[0], after)
		indentedTop := hardBreakGridContainers[0].before + "    " + value.html + value.after(hardBreakGridContainers[0].prefix) + "\n"
		if read, err := Parse(indentedTop); err != nil || !read.Equal(top) {
			skipped++
			t.Logf("skipped %s: %q does not read as the text x, a hard break, the html node and what follows it (%v)", value, indentedTop, err)
			continue
		}
		entry := hardBreakGridEntry{Name: value.String()}
		for _, node := range after {
			entry.After = append(entry.After, node.toJSON())
		}
		for index, container := range hardBreakGridContainers {
			name := fmt.Sprintf("%s %s", value, container.name)
			tree := hardBreakGridTree(bases[index], after)
			if err := tree.Validate(); err != nil {
				t.Fatalf("%s: the tree: %v", name, err)
			}
			rest := value.after(container.prefix)
			unindented := container.before + value.html + rest + "\n"
			_, err := Parse(unindented)
			indent := ""
			if errors.Is(err, ErrBlockHTML) {
				indent = "    "
				indented++
			}
			want := container.before + indent + value.html + rest + "\n"
			written, err := Render(tree)
			if err != nil {
				t.Errorf("%s: Render: %v", name, err)
				continue
			}
			if written != want {
				t.Errorf("%s: Go writes %q, want %q (Parse(%q) refuses it for a block of HTML: %t)", name, written, want, unindented, indent != "")
			}
			if back, err := Parse(written); err != nil {
				t.Errorf("%s: Go writes %q, which Go does not read: %v", name, written, err)
			} else if !back.Equal(tree) {
				got, _ := back.JSON()
				want, _ := tree.JSON()
				t.Errorf("%s: Go writes %q, which Go reads back as\n\t%s\nwant\n\t%s", name, written, got, want)
			}
			entry.Markdown = append(entry.Markdown, written)
		}
		grid.Values = append(grid.Values, entry)
	}
	t.Logf("%d rows (%d values in %d containers), %d of them indented; %d values skipped",
		len(grid.Values)*len(grid.Containers), len(grid.Values), len(grid.Containers), indented, skipped)
	if skipped > 4 {
		t.Errorf("%d values of the grid are skipped, want at most 4: the grid no longer holds the values it names", skipped)
	}
	encoded := encodeHardBreakGrid(t, grid)
	if *updateGoldens {
		if err := os.WriteFile(hardBreakGridPath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", hardBreakGridPath, err)
		}
		return
	}
	committed, err := os.ReadFile(hardBreakGridPath)
	if err != nil {
		t.Fatalf("read %s: %v", hardBreakGridPath, err)
	}
	if !bytes.Equal(committed, encoded) {
		t.Errorf("%s differs from the rows this build computes: run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`", hardBreakGridPath, t.Name())
	}
}

// hardBreakGridParagraph is the first paragraph of tree.
func hardBreakGridParagraph(tree *Node) *Node {
	var paragraph *Node
	Walk(tree, func(node *Node) bool {
		if node.Type == "paragraph" && paragraph == nil {
			paragraph = node
		}
		return paragraph == nil
	})
	return paragraph
}

// inlineShape is paragraph's inline nodes, each as its type and its text or HTML value.
func inlineShape(paragraph *Node) string {
	if paragraph == nil {
		return "nothing"
	}
	parts := make([]string, 0, len(paragraph.Children))
	for _, child := range paragraph.Children {
		value, _ := child.Attrs["value"].(string)
		parts = append(parts, strings.TrimSpace(child.Type+" "+child.Text+value))
	}
	return strings.Join(parts, ", ")
}

// hardBreakGridTree is base, whose first paragraph holds the text x and a hard break, with after
// following them: the browser editor's half of the test builds a row's tree from the golden so.
func hardBreakGridTree(base *Node, after []*Node) *Node {
	tree := cloneNode(base)
	paragraph := hardBreakGridParagraph(tree)
	for _, node := range after {
		paragraph.Children = append(paragraph.Children, cloneNode(node))
	}
	return tree
}

// encodeHardBreakGrid is grid as the golden holds it: each container and each value compact on a
// line of its own, its HTML written as it is rather than escaped.
func encodeHardBreakGrid(t *testing.T, grid hardBreakGrid) []byte {
	t.Helper()
	var out bytes.Buffer
	out.WriteString("{\n  \"containers\": [\n")
	encodeHardBreakGridLines(t, &out, grid.Containers)
	out.WriteString("  ],\n  \"values\": [\n")
	encodeHardBreakGridLines(t, &out, grid.Values)
	out.WriteString("  ]\n}\n")
	return out.Bytes()
}

func encodeHardBreakGridLines[T any](t *testing.T, out *bytes.Buffer, items []T) {
	t.Helper()
	for index, item := range items {
		var line bytes.Buffer
		encoder := json.NewEncoder(&line)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(item); err != nil {
			t.Fatalf("encode the grid: %v", err)
		}
		out.WriteString("    ")
		out.Write(bytes.TrimSuffix(line.Bytes(), []byte("\n")))
		if index < len(items)-1 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
	}
}
