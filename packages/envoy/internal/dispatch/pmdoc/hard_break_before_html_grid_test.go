package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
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
// parser/html_block.go of github.com/yuin/goldmark goldmarkBlockTagsVersion, on which its block
// parser, which Go's reader keeps, opens a block of HTML of kind 6. goldmark does not export the
// list, so the grid's test fails while the test binary links another version of goldmark
// (goldmarkLinked).
var goldmarkBlockTags = []string{
	"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
	"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption",
	"figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head",
	"header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem", "meta",
	"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section", "summary",
	"table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
}

// goldmarkBlockTagsVersion is the version of goldmark that goldmarkBlockTags is copied from.
const goldmarkBlockTagsVersion = "v1.8.6"

// goldmarkLinked is the module of goldmark the test binary links, as its build information records
// it: the version alone, or the path and version of a replacement.
func goldmarkLinked(t *testing.T) string {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("the test binary holds no build information, so the version of goldmark it links is unknown")
	}
	for _, dependency := range info.Deps {
		if dependency.Path != "github.com/yuin/goldmark" {
			continue
		}
		if replacement := dependency.Replace; replacement != nil {
			return fmt.Sprintf("%s %s (replacing %s)", replacement.Path, replacement.Version, dependency.Version)
		}
		return dependency.Version
	}
	t.Fatal("the test binary's build information lists no github.com/yuin/goldmark")
	return ""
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

// hardBreakGridEnding is what follows a grid value's HTML in its paragraph.
type hardBreakGridEnding int

const (
	// endsParagraph: nothing.
	endsParagraph hardBreakGridEnding = iota
	// beforeTail: the text `tail`.
	beforeTail
	// beforeHardBreak: a hard break and the text `y`.
	beforeHardBreak
	// beforeSoftBreak: a soft line break and the text `y`. The browser editor holds a soft break
	// as a hard break with isInline, which it draws as a space.
	beforeSoftBreak
	// beforeLineFeed: the text "\ny", whose line feed the browser editor draws as a line break.
	beforeLineFeed
	// hardBreakGridEndings is how many endings there are.
	hardBreakGridEndings
)

// String names the ending in the golden and in a failure.
func (e hardBreakGridEnding) String() string {
	return [...]string{
		endsParagraph:   "",
		beforeTail:      "before the text tail",
		beforeHardBreak: "before a hard break and y",
		beforeSoftBreak: "before a soft line break and y",
		beforeLineFeed:  `before the text "\ny"`,
	}[e]
}

// hardBreakGridValue is an html node's value and what follows it in the paragraph.
type hardBreakGridValue struct {
	html   string
	ending hardBreakGridEnding
}

// written is the markdown a writer writes for the value's HTML and what follows it, the prefix of
// the paragraph's later lines being prefix: Go's writer, or the browser editor's writers (editor).
// Go writes the HTML's value as it is, so a later line of it stands with no prefix, where goldmark
// and the engine read it as a lazy continuation of the paragraph, and it writes a soft break as a
// space and a line feed in text as a hard break (asWritten). The browser editor's writers write a
// later line of the HTML behind the prefix, and both a soft break and a line feed in text as a
// line ending, so there the HTML's line ends right after it.
func (v hardBreakGridValue) written(prefix string, editor bool) string {
	html := v.html
	if editor {
		html = strings.ReplaceAll(html, "\n", "\n"+prefix)
	}
	switch v.ending {
	case beforeTail:
		return html + "tail"
	case beforeHardBreak:
		return html + "\\\n" + prefix + "y"
	case beforeSoftBreak:
		if editor {
			return html + "\n" + prefix + "y"
		}
		return html + " y"
	case beforeLineFeed:
		if editor {
			return html + "\n" + prefix + "y"
		}
		return html + "\\\n" + prefix + "y"
	}
	return html
}

// nodes is the paragraph's nodes after its hard break: an html node holding the value's HTML, as
// html is, and what follows it, a hard break being as hardBreak is.
func (v hardBreakGridValue) nodes(html, hardBreak *Node) []*Node {
	node := cloneNode(html)
	node.Attrs["value"] = v.html
	nodes := []*Node{node}
	switch v.ending {
	case beforeTail:
		nodes = append(nodes, &Node{Type: "text", Text: "tail"})
	case beforeHardBreak:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: "y"})
	case beforeSoftBreak:
		softBreak := cloneNode(hardBreak)
		softBreak.Attrs["isInline"] = true
		nodes = append(nodes, softBreak, &Node{Type: "text", Text: "y"})
	case beforeLineFeed:
		nodes = append(nodes, &Node{Type: "text", Text: "\ny"})
	}
	return nodes
}

// readBack is the tree both readers must read a writer's writing (written) of the value in base
// back as: the tree itself, but where the value ends before a soft break or a line feed in text,
// which markdown has no form of its own for. Go writes those as asWritten does, a soft break as a
// space and a line feed as a hard break, and its writing reads back as asWritten gives the tree.
// The browser editor's writers write both as a line ending, which the readers read as a soft
// break, a space: their writing of a line feed reads back as asWritten gives a soft break there.
func (v hardBreakGridValue) readBack(base, html, hardBreak *Node, editor bool) *Node {
	if editor && v.ending == beforeLineFeed {
		v.ending = beforeSoftBreak
	}
	tree := hardBreakGridTree(base, v.nodes(html, hardBreak))
	if v.ending == beforeSoftBreak || v.ending == beforeLineFeed {
		return asWritten(tree)
	}
	return tree
}

// String names the value in a failure.
func (v hardBreakGridValue) String() string {
	return strings.TrimSpace(fmt.Sprintf("%q %s", v.html, v.ending))
}

// hardBreakGridValues is every value of the grid: each name of goldmark's block-level list, of the
// raw names and of the browser editor's parser's block-level list, and `span` and `custom-el`,
// which are in none of them, in each of the forms below, its name in lower and in upper case; and
// a comment, a processing instruction, a declaration in either case, and a CDATA section, each
// alone and before the text `tail`. Whether goldmark opens a block on a tag a tab separates from
// its attributes turns on the whole line: its kind 7 takes only spaces before the `>`, and only
// spaces after it to the line's end. So a tag whose attribute follows a space, a tab, or a tab with
// a tab before its `>`, stands alone, before `tail`, before a hard break, which writes its
// backslash on the tag's line, and before a soft line break and before a text that opens with a
// line feed, after either of which the browser editor's writers end the line right after the tag.
// goldmark reads only a tag's first line, so a tag also breaks its line after its name and after
// an attribute, alone and before `tail`.
func hardBreakGridValues() []hardBreakGridValue {
	names := slices.Concat(goldmarkBlockTags, htmlRawNames, htmlBlockNames, []string{"span", "custom-el"})
	slices.Sort(names)
	names = slices.Compact(names)
	forms := []hardBreakGridValue{
		{html: "<%s>"}, {html: "</%s>"}, {html: "<%s/>"}, {html: "<%s >"}, {html: "<%s\t>"},
		{html: "<%s\t/>"}, {html: "</%s\t>"}, {html: `<%s a="b">`}, {html: "<%s\ta=\"b\">"},
		{html: `<%s a="b">`, ending: beforeTail}, {html: "<%s\ta=\"b\">", ending: beforeTail},
		{html: "<%s\ta=\"b\">", ending: beforeHardBreak}, {html: "<%s\ta=\"b\"/>"},
		{html: "<%s\ta=\"b\"\t>"}, {html: "<%s\ta=\"b\"\t>", ending: beforeTail},
		{html: "<%s\na=\"b\">"}, {html: "<%s\na=\"b\">", ending: beforeTail},
		{html: "<%s\ta=\"b\"\nc=\"d\">"}, {html: "<%s\ta=\"b\"\nc=\"d\">", ending: beforeTail},
		{html: `<%s a="b">`, ending: beforeHardBreak}, {html: `<%s a="b">`, ending: beforeSoftBreak},
		{html: `<%s a="b">`, ending: beforeLineFeed},
		{html: "<%s\ta=\"b\">", ending: beforeSoftBreak}, {html: "<%s\ta=\"b\">", ending: beforeLineFeed},
		{html: "<%s\ta=\"b\"\t>", ending: beforeHardBreak}, {html: "<%s\ta=\"b\"\t>", ending: beforeSoftBreak},
		{html: "<%s\ta=\"b\"\t>", ending: beforeLineFeed},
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
		values = append(values, hardBreakGridValue{html: html}, hardBreakGridValue{html: html, ending: beforeTail})
	}
	return values
}

// hardBreakGrid is the golden: each container's tree, whose first paragraph holds the text x and
// a hard break; the html node, whose value each value's HTML replaces; each ending's nodes, which
// follow it; and each value's HTML and ending, which follow the break in that paragraph to make a
// row's tree, with Go's writing of the row's tree in each container. The headless engine must read
// each writing back as Go's reader does (readBack), and the browser editor's writers must write
// Go's writing (with `*` for a bullet list's `-`), or the value's Editor where it has one. It holds
// each container's tree, the html node and each ending's nodes once rather than each row's, so it
// stays small.
type hardBreakGrid struct {
	Containers []hardBreakGridContainer `json:"containers"`
	HTML       *jsonNode                `json:"html"`
	Endings    []hardBreakGridAfter     `json:"endings"`
	Values     []hardBreakGridEntry     `json:"values"`
}

type hardBreakGridContainer struct {
	Name string    `json:"name"`
	Tree *jsonNode `json:"tree"`
}

// hardBreakGridAfter is an ending (hardBreakGridEnding), in their order: its name, the nodes that
// follow the HTML in the paragraph, and where a writing of them reads back otherwise (readBack),
// the nodes both readers read Go's writing of them back as (Read), and the browser editor's
// writers' where those are not Read's (EditorRead).
type hardBreakGridAfter struct {
	Name       string      `json:"name"`
	After      []*jsonNode `json:"after"`
	Read       []*jsonNode `json:"read,omitempty"`
	EditorRead []*jsonNode `json:"editorRead,omitempty"`
}

// hardBreakGridEntry is a value: its HTML, its ending (an index of hardBreakGrid.Endings), and Go's
// writing in each container, in the order of hardBreakGrid.Containers; and where the browser
// editor's writers write it otherwise than Go in some container (written), their writing in each
// container, with Go's `-` for a bullet list's `*`.
type hardBreakGridEntry struct {
	HTML     string              `json:"html"`
	Ending   hardBreakGridEnding `json:"ending,omitempty"`
	Markdown []string            `json:"markdown"`
	Editor   []string            `json:"editor,omitempty"`
}

// After a hard break, each writer writes four spaces before inline HTML (four columns past the
// paragraph's content) exactly where Go's reader refuses the line written with no indent, for a
// block of HTML (ErrBlockHTML): one goldmark's block parser opens, or one the browser editor's
// parser opens where goldmark reads a paragraph's line (browserBlockHTML). Everywhere else the
// HTML stands at the start of its line. The rows are each value of hardBreakGridValues in a
// paragraph of the text `x`, a hard break, the html node and what the value puts after it, at the
// top level, in a bullet list item and in a quote, each tree the reading of the text, a hard break
// and `<i>a</i>` there with the value in place of `<i>a</i>`. For each row and each writer's
// spelling of it (hardBreakGridValue.written), the test asks Parse whether it refuses the text
// with the HTML unindented, apart from the writers, and that decides the writer's bytes. It holds
// Render to Go's, and Parse to reading each writer's bytes back as the tree (readBack: a soft
// break and a line feed in text, which markdown has no form for, read back as each writer writes
// them). The browser editor's bytes are in the golden where they are not Go's.
//
// A value that is not one inline html node when read, four columns in where no block opens, is
// skipped and counted. The rows are the golden hardBreakGridPath, which the browser editor's half
// of the rule reads; -update writes it, and the test fails where it differs from what it computes.
func TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine(t *testing.T) {
	t.Parallel()
	if linked := goldmarkLinked(t); linked != goldmarkBlockTagsVersion {
		t.Fatalf("the test binary links goldmark %s, and goldmarkBlockTags is allowedBlockTags of goldmark %s: copy the list again from parser/html_block.go of the goldmark it links, and set goldmarkBlockTagsVersion to that version", linked, goldmarkBlockTagsVersion)
	}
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
	grid.HTML = html.toJSON()
	grid.Endings = make([]hardBreakGridAfter, hardBreakGridEndings)
	var endingsSeen [hardBreakGridEndings]bool
	skipped, indented, editorOtherwise := 0, 0, 0
	for _, value := range hardBreakGridValues() {
		after := value.nodes(html, hardBreak)
		indentedTop := hardBreakGridContainers[0].before + "    " + value.written("", false) + "\n"
		if read, err := Parse(indentedTop); err != nil || !read.Equal(value.readBack(bases[0], html, hardBreak, false)) {
			skipped++
			t.Logf("skipped %s: %q does not read as the text x, a hard break, the html node and what follows it (%v)", value, indentedTop, err)
			continue
		}
		ending := hardBreakGridEndingOf(value, bases[0], html, hardBreak)
		if !endingsSeen[value.ending] {
			grid.Endings[value.ending], endingsSeen[value.ending] = ending, true
		} else if !bytes.Equal(encodeHardBreakGridItem(t, ending), encodeHardBreakGridItem(t, grid.Endings[value.ending])) {
			t.Errorf("%s: its ending reads back otherwise than the ending of the grid's other values, which the golden holds once", value)
		}
		entry := hardBreakGridEntry{HTML: value.html, Ending: value.ending}
		var editor []string
		for index, container := range hardBreakGridContainers {
			name := fmt.Sprintf("%s %s", value, container.name)
			tree := hardBreakGridTree(bases[index], after)
			if err := tree.Validate(); err != nil {
				t.Fatalf("%s: the tree: %v", name, err)
			}
			want, unindented, refused := hardBreakGridWriting(container.before, value.written(container.prefix, false))
			if refused {
				indented++
			}
			written, err := Render(tree)
			if err != nil {
				t.Errorf("%s: Render: %v", name, err)
				continue
			}
			if written != want {
				t.Errorf("%s: Go writes %q, want %q (Parse(%q) refuses it for a block of HTML: %t)", name, written, want, unindented, refused)
			}
			hardBreakGridReadsBack(t, name+", as Go writes it,", written, value.readBack(bases[index], html, hardBreak, false))
			entry.Markdown = append(entry.Markdown, written)
			editorWrites, _, _ := hardBreakGridWriting(container.before, value.written(container.prefix, true))
			hardBreakGridReadsBack(t, name+", as the browser editor writes it,", editorWrites, value.readBack(bases[index], html, hardBreak, true))
			editor = append(editor, editorWrites)
			if editorWrites != want {
				editorOtherwise++
			}
		}
		if !slices.Equal(editor, entry.Markdown) {
			entry.Editor = editor
		}
		grid.Values = append(grid.Values, entry)
	}
	for ending, seen := range endingsSeen {
		if !seen {
			t.Errorf("no value of the grid has the ending %d (%q)", ending, hardBreakGridEnding(ending))
		}
	}
	t.Logf("%d rows (%d values in %d containers), %d of them indented by Go and %d written otherwise by the browser editor; %d values skipped",
		len(grid.Values)*len(grid.Containers), len(grid.Values), len(grid.Containers), indented, editorOtherwise, skipped)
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

// hardBreakGridWriting is the markdown a writer must write for a row: before, then rest, the HTML
// and what follows it, four spaces in exactly where Parse refuses it with no indent for a block of
// HTML (ErrBlockHTML); and the markdown with no indent, and whether Parse refuses that.
func hardBreakGridWriting(before, rest string) (want, unindented string, refused bool) {
	unindented = before + rest + "\n"
	if _, err := Parse(unindented); errors.Is(err, ErrBlockHTML) {
		return before + "    " + rest + "\n", unindented, true
	}
	return unindented, unindented, false
}

// hardBreakGridReadsBack holds Parse to reading markdown, the writing of the row name names, back
// as tree.
func hardBreakGridReadsBack(t *testing.T, name, markdown string, tree *Node) {
	t.Helper()
	back, err := Parse(markdown)
	if err != nil {
		t.Errorf("%s %q, which Go does not read: %v", name, markdown, err)
		return
	}
	if !back.Equal(tree) {
		got, _ := back.JSON()
		want, _ := tree.JSON()
		t.Errorf("%s %q, which Go reads back as\n\t%s\nwant\n\t%s", name, markdown, got, want)
	}
}

// hardBreakGridEndingOf is the golden's record of value's ending: its name and the paragraph's nodes
// after the value's HTML in its tree in base, and in the trees both readers must read Go's writing
// and the browser editor's back as (readBack), where those are otherwise.
func hardBreakGridEndingOf(value hardBreakGridValue, base, html, hardBreak *Node) hardBreakGridAfter {
	afterHTML := func(tree *Node) []*jsonNode {
		nodes := hardBreakGridParagraph(tree).Children[3:]
		out := make([]*jsonNode, 0, len(nodes))
		for _, node := range nodes {
			out = append(out, node.toJSON())
		}
		return out
	}
	tree := hardBreakGridTree(base, value.nodes(html, hardBreak))
	read := value.readBack(base, html, hardBreak, false)
	editorRead := value.readBack(base, html, hardBreak, true)
	ending := hardBreakGridAfter{Name: value.ending.String(), After: afterHTML(tree)}
	if !read.Equal(tree) {
		ending.Read = afterHTML(read)
	}
	if !editorRead.Equal(read) {
		ending.EditorRead = afterHTML(editorRead)
	}
	return ending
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

// encodeHardBreakGrid is grid as the golden holds it: the html node, and each container, ending and
// value, compact on a line of its own, its HTML written as it is rather than escaped.
func encodeHardBreakGrid(t *testing.T, grid hardBreakGrid) []byte {
	t.Helper()
	var out bytes.Buffer
	out.WriteString("{\n  \"containers\": [\n")
	encodeHardBreakGridLines(t, &out, grid.Containers)
	out.WriteString("  ],\n  \"html\": ")
	out.Write(encodeHardBreakGridItem(t, grid.HTML))
	out.WriteString(",\n  \"endings\": [\n")
	encodeHardBreakGridLines(t, &out, grid.Endings)
	out.WriteString("  ],\n  \"values\": [\n")
	encodeHardBreakGridLines(t, &out, grid.Values)
	out.WriteString("  ]\n}\n")
	return out.Bytes()
}

func encodeHardBreakGridLines[T any](t *testing.T, out *bytes.Buffer, items []T) {
	t.Helper()
	for index, item := range items {
		out.WriteString("    ")
		out.Write(encodeHardBreakGridItem(t, item))
		if index < len(items)-1 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
	}
}

func encodeHardBreakGridItem(t *testing.T, item any) []byte {
	t.Helper()
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(item); err != nil {
		t.Fatalf("encode the grid: %v", err)
	}
	return bytes.TrimSuffix(line.Bytes(), []byte("\n"))
}
