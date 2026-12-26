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

var updateGoldens = flag.Bool("update", false, "rewrite testdata/hard-break-before-html-grid.json from what TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine computes")

var hardBreakGridPath = filepath.Join("testdata", "hard-break-before-html-grid.json")

var goldmarkBlockTags = []string{
	"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
	"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption",
	"figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head",
	"header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem", "meta",
	"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section", "summary",
	"table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
}

const goldmarkBlockTagsVersion = "v1.8.6"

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

var hardBreakGridContainers = []struct{ name, before, prefix string }{
	{"at the top level", "x\\\n", ""},
	{"in a bullet list item", "- x\\\n  ", "  "},
	{"in a quote", "> x\\\n> ", "> "},
}

type hardBreakGridEnding int

const (
	endsParagraph hardBreakGridEnding = iota
	beforeTail
	beforeHardBreak
	beforeSoftBreak
	beforeLineFeed
	beforeSetextEquals
	beforeSetextEqual
	beforeSetextDashes
	beforeDelimiterRow
	beforeHTMLAndSetext
	hardBreakGridEndings
)

func (e hardBreakGridEnding) String() string {
	return [...]string{
		endsParagraph:       "",
		beforeTail:          "before the text tail",
		beforeHardBreak:     "before a hard break and y",
		beforeSoftBreak:     "before a soft line break and y",
		beforeLineFeed:      `before the text "\ny"`,
		beforeSetextEquals:  "before a hard break and ===",
		beforeSetextEqual:   "before a hard break and =",
		beforeSetextDashes:  "before a hard break and --",
		beforeDelimiterRow:  "before a hard break and |-|",
		beforeHTMLAndSetext: "before a hard break, the same HTML, a hard break and ===",
	}[e]
}

func (e hardBreakGridEnding) underline() string {
	switch e {
	case beforeSetextEquals, beforeHTMLAndSetext:
		return "==="
	case beforeSetextEqual:
		return "="
	case beforeSetextDashes:
		return "--"
	case beforeDelimiterRow:
		return "|-|"
	}
	return ""
}

// hardBreakGridValue is an html node's value and what follows it in the paragraph. asHeld marks a
// value one of whose later lines no text holds as the paragraph's (hardBreakGridLater) in every
// container, and heldUnquoted one whose line no text holds where no quote's marker opens it, at the
// top level and in a bullet list item: no reader reads the value back as it is, so the browser
// editor writes that line, and every one after it, as the value holds it, and Go writes the value
// in its nearest spelling, as text.
type hardBreakGridValue struct {
	html                 string
	ending               hardBreakGridEnding
	asHeld, heldUnquoted bool
}

func (v hardBreakGridValue) held(prefix string) bool {
	return v.asHeld || v.heldUnquoted && !strings.HasPrefix(prefix, ">")
}

func (v hardBreakGridValue) fixedPoint() bool {
	return strings.Contains(v.html, "\n") && v.ending != beforeSoftBreak && v.ending != beforeLineFeed
}

type hardBreakGridLine struct{ form, text string }

func (v hardBreakGridValue) written(prefix, indent string, later []hardBreakGridLine, editor bool) string {
	first, _, _ := strings.Cut(v.html, "\n")
	html := indent + first
	for _, line := range later {
		html += "\n" + line.form + line.text
	}
	underline := `\` + v.ending.underline()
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
	case beforeSetextEquals, beforeSetextEqual, beforeSetextDashes, beforeDelimiterRow:
		return html + "\\\n" + prefix + underline
	case beforeHTMLAndSetext:
		return html + "\\\n" + prefix + html + "\\\n" + prefix + underline
	}
	return html
}

func laterLinesBare(html string) string {
	lines := strings.Split(html, "\n")
	for index := 1; index < len(lines); index++ {
		lines[index] = strings.TrimLeft(lines[index], " \t")
	}
	return strings.Join(lines, "\n")
}

func (v hardBreakGridValue) nodes(html, hardBreak *Node) []*Node {
	node := cloneNode(html)
	node.Attrs.Core = HTMLAttrs{Value: Some(v.html)}
	nodes := []*Node{node}
	switch v.ending {
	case beforeTail:
		nodes = append(nodes, &Node{Type: "text", Text: "tail"})
	case beforeHardBreak:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: "y"})
	case beforeSoftBreak:
		softBreak := cloneNode(hardBreak)
		softBreak.Attrs.Core = HardbreakAttrs{IsInline: Some(true)}
		nodes = append(nodes, softBreak, &Node{Type: "text", Text: "y"})
	case beforeLineFeed:
		nodes = append(nodes, &Node{Type: "text", Text: "\ny"})
	case beforeSetextEquals, beforeSetextEqual, beforeSetextDashes, beforeDelimiterRow:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: v.ending.underline()})
	case beforeHTMLAndSetext:
		nodes = append(nodes, cloneNode(hardBreak), cloneNode(node), cloneNode(hardBreak), &Node{Type: "text", Text: v.ending.underline()})
	}
	return nodes
}

func (v hardBreakGridValue) readBack(base, html, hardBreak *Node, editor bool) *Node {
	v.html = laterLinesBare(v.html)
	if editor && v.ending == beforeLineFeed {
		v.ending = beforeSoftBreak
	}
	tree := hardBreakGridTree(base, v.nodes(html, hardBreak))
	if v.ending == beforeSoftBreak || v.ending == beforeLineFeed {
		return asWritten(tree)
	}
	return tree
}

func (v hardBreakGridValue) String() string {
	return strings.TrimSpace(fmt.Sprintf("%q %s", v.html, v.ending))
}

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
	var underlined []hardBreakGridEnding
	for ending := range hardBreakGridEndings {
		if ending.underline() != "" {
			underlined = append(underlined, ending)
		}
	}
	for _, html := range []string{"<%s>", "<%s\ta=\"b\">"} {
		for _, ending := range underlined {
			forms = append(forms, hardBreakGridValue{html: html, ending: ending})
		}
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
		for _, ending := range underlined {
			values = append(values, hardBreakGridValue{html: html, ending: ending})
		}
	}
	endsParagraphLines := []string{"1. y", "- y", "> y", "# h", "``` y", "<div> y"}
	for _, name := range []string{"span", "div", "meta", "script"} {
		for _, line := range slices.Concat([]string{"2) y", "===", "---", "|-|", "y"}, endsParagraphLines) {
			var spaces []string
			switch {
			case slices.Contains(endsParagraphLines, line):
				spaces = []string{" ", "  ", "    "}
			case line == "y":
				spaces = []string{" ", "\t"}
			}
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\">", name, line), ending: ending})
				for _, space := range spaces {
					values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s%s\">", name, space, line), ending: ending})
				}
			}
		}
		for ending := range hardBreakGridEndings {
			for _, space := range []string{"", " ", "\t"} {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"b\"\n%sc=\"d\">", name, space), ending: ending})
			}
		}
		for _, table := range [][2]string{
			{"|b|", "|-|-|"}, {"|b|", " |-|-|"}, {"|b|", "  |-|-|"}, {"|b|", "    |-|-|"}, {"|b|", "|-|"},
			{"|b|c|", "|-|-|-|"}, {"|b|c|", "|-|-|"},
		} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"%s\n%s\nc\">", name, table[0], table[1]), ending: ending})
			}
		}
		for _, line := range []string{" ", "    ", ":::requirement{#r}"} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\nb\">", name, line), ending: ending, asHeld: true})
			}
		}
		var lines []string
		for _, line := range []string{"--", "- y", "# y", "> y", "===", "```", "1. y"} {
			lines = append(lines, line+" ", line+"\t")
		}
		for _, line := range append(lines, "[^a]: b", " [^a]: b", "[^a]:", "[^1]: x") {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\n\">", name, line), ending: ending})
			}
		}
		for _, line := range []string{"::x", " ::x", "::x{}", ":x{a=b}", "::::", ":::x", "::::x"} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\n\">", name, line), ending: ending, heldUnquoted: true})
			}
		}
		for ending := range hardBreakGridEndings {
			values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s\n  a=\"b\" \nc>", name), ending: ending})
		}
	}
	return values
}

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

type hardBreakGridAfter struct {
	Name       string      `json:"name"`
	After      []*jsonNode `json:"after"`
	Read       []*jsonNode `json:"read,omitempty"`
	EditorRead []*jsonNode `json:"editorRead,omitempty"`
}

type hardBreakGridEntry struct {
	HTML             string              `json:"html"`
	Ending           hardBreakGridEnding `json:"ending,omitempty"`
	Markdown         []string            `json:"markdown"`
	Editor           []string            `json:"editor,omitempty"`
	EngineHTML       any                 `json:"engineHTML,omitempty"`
	EditorEngineHTML any                 `json:"editorEngineHTML,omitempty"`
	AsHeld           any                 `json:"asHeld,omitempty"`
	FixedPoint       bool                `json:"fixedPoint,omitempty"`
}

func hardBreakGridHeld(held []bool) any {
	switch {
	case !slices.Contains(held, true):
		return nil
	case !slices.Contains(held, false):
		return true
	}
	return held
}

func hardBreakGridHTMLs(values []string, usual func(index int) string) any {
	differs := false
	for index, value := range values {
		differs = differs || value != usual(index)
	}
	switch {
	case !differs:
		return nil
	case slices.Equal(values, slices.Repeat(values[:1], len(values))):
		return values[0]
	}
	return values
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
// with the HTML unindented, apart from the writers, and that decides the writer's bytes, with how
// each later line of the HTML reads after the lines above it (hardBreakGridLater). It holds
// Render to Go's, and Parse to reading each writer's bytes back as the tree (readBack: a soft
// break and a line feed in text, which markdown has no form for, read back as each writer writes
// them), but in a container where a later line of the value no text holds (held): there Parse
// reads Go's bytes back as the tree in its nearest spelling, and the rows hold only each writer's
// bytes. Elsewhere, for a value holding a line feed that ends before neither a soft break nor a
// line feed in text (fixedPoint), it holds Go's second writing of what it reads to its first. The
// browser editor's bytes are in the golden where they are not Go's.
//
// The rows are the golden hardBreakGridPath, which the browser editor's half of the rule reads;
// -update writes it, and the test fails where it differs from what it computes.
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
		paragraph := firstNodeOfType(tree, "paragraph")
		if got := inlineShape(paragraph); got != "text x, hardbreak, html <i>, text a, html </i>" {
			t.Fatalf("%q reads as a paragraph of %s, want the text x, a hard break and <i>a</i>", markdown, got)
		}
		hardBreak, html = paragraph.Children[1], paragraph.Children[2]
		paragraph.Children = paragraph.Children[:2]
		bases[index] = tree
		grid.Containers = append(grid.Containers, hardBreakGridContainer{Name: container.name, Tree: tree.toJSON()})
	}
	grid.HTML = html.toJSON()
	for ending := range hardBreakGridEndings {
		grid.Endings = append(grid.Endings, hardBreakGridEndingOf(hardBreakGridValue{ending: ending}, bases[0], html, hardBreak))
	}
	indented, editorOtherwise, held := 0, 0, 0
	for _, value := range hardBreakGridValues() {
		after := value.nodes(html, hardBreak)
		readIn := func(index int, editor bool) func(hardBreakGridValue) *Node {
			return func(value hardBreakGridValue) *Node { return value.readBack(bases[index], html, hardBreak, editor) }
		}
		top := hardBreakGridContainers[0]
		topWriting := hardBreakGridWriting(t, top.before, top.prefix, value, false, readIn(0, false))
		if !value.held(top.prefix) {
			indentedTop := top.before + value.written(top.prefix, pastAnyBlock, topWriting.later, false) + "\n"
			if read, err := Parse(indentedTop); err != nil || !read.Equal(value.readBack(bases[0], html, hardBreak, false)) {
				t.Errorf("%s: %q does not read as the text x, a hard break, the html node and what follows it (%v)", value, indentedTop, err)
				continue
			}
		}
		entry := hardBreakGridEntry{HTML: value.html, Ending: value.ending, FixedPoint: value.fixedPoint()}
		var editor, engines, editorEngines []string
		var heldIn []bool
		for index, container := range hardBreakGridContainers {
			name := fmt.Sprintf("%s %s", value, container.name)
			tree := hardBreakGridTree(bases[index], after)
			if err := tree.Validate(); err != nil {
				t.Fatalf("%s: the tree: %v", name, err)
			}
			writing := topWriting
			if index > 0 {
				writing = hardBreakGridWriting(t, container.before, container.prefix, value, false, readIn(index, false))
			}
			if writing.refused {
				indented++
			}
			heldHere := value.held(container.prefix)
			if heldHere {
				held++
			}
			heldIn = append(heldIn, heldHere)
			written, err := Render(tree)
			if err != nil {
				t.Errorf("%s: Render: %v", name, err)
				continue
			}
			if heldHere {
				spelling, _, _ := spelledWith(t, tree, 0)
				spelled := spelling.Tree
				if spelled == tree {
					t.Errorf("%s: no nearest spelling replaces the HTML, which no reader reads back", name)
				}
				hardBreakGridReadsBack(t, name+", as Go writes its nearest spelling,", written, asWritten(spelled))
			} else if written != writing.want {
				t.Errorf("%s: Go writes %q, want %q (Parse(%q) refuses it for a block of HTML: %t)", name, written, writing.want, writing.unindented, writing.refused)
			}
			editorWriting := hardBreakGridWriting(t, container.before, container.prefix, value, true, readIn(index, true))
			engine, editorEngine := writing.engine, editorWriting.engine
			if heldHere {
				engine, editorEngine = value.html, value.html
			} else {
				hardBreakGridReadsBack(t, name+", as Go writes it,", written, value.readBack(bases[index], html, hardBreak, false))
				if value.fixedPoint() {
					if read, err := Parse(written); err == nil {
						if again, err := Render(read); err != nil || again != written {
							t.Errorf("%s: second Go output %q (%v), first %q", name, again, err, written)
						}
					}
				}
				hardBreakGridReadsBack(t, name+", as the browser editor writes it,", editorWriting.want, value.readBack(bases[index], html, hardBreak, true))
			}
			entry.Markdown = append(entry.Markdown, written)
			editor = append(editor, editorWriting.want)
			engines, editorEngines = append(engines, engine), append(editorEngines, editorEngine)
			if editorWriting.want != writing.want {
				editorOtherwise++
			}
		}
		if !slices.Equal(editor, entry.Markdown) {
			entry.Editor = editor
		}
		entry.AsHeld = hardBreakGridHeld(heldIn)
		entry.EngineHTML = hardBreakGridHTMLs(engines, func(int) string { return value.html })
		entry.EditorEngineHTML = hardBreakGridHTMLs(editorEngines, func(index int) string { return engines[index] })
		grid.Values = append(grid.Values, entry)
	}
	t.Logf("%d rows (%d values in %d containers), %d of them indented by Go, %d written otherwise by the browser editor and %d holding a later line no text holds",
		len(grid.Values)*len(grid.Containers), len(grid.Values), len(grid.Containers), indented, editorOtherwise, held)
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

type hardBreakGridWritten struct {
	want, unindented string
	refused          bool
	later            []hardBreakGridLine
	engine           string
}

func hardBreakGridWriting(t *testing.T, before, prefix string, value hardBreakGridValue, editor bool, read func(hardBreakGridValue) *Node) hardBreakGridWritten {
	t.Helper()
	first, _, multiline := strings.Cut(value.html, "\n")
	probe := before + first
	if !multiline {
		probe = before + value.written(prefix, "", nil, editor)
	}
	_, err := Parse(probe + "\n")
	writing := hardBreakGridWritten{refused: errors.Is(err, ErrBlockHTML), engine: value.html}
	indent := ""
	if writing.refused {
		indent = pastAnyBlock
	}
	if multiline {
		writing.later = hardBreakGridLater(t, before, prefix, indent, value, editor, read)
		writing.engine = first
		for _, line := range writing.later {
			writing.engine += "\n"
			if line.form == prefix+pastAnyBlock {
				writing.engine += " "
			}
			writing.engine += line.text
		}
	}
	writing.unindented = before + value.written(prefix, "", writing.later, editor) + "\n"
	writing.want = before + value.written(prefix, indent, writing.later, editor) + "\n"
	if !editor && value.ending == beforeDelimiterRow && strings.HasSuffix(writing.want, "\\|-|\n") {
		bare := strings.TrimSuffix(writing.want, "\\|-|\n") + "|-|\n"
		if back, err := Parse(bare); err == nil && back.Equal(read(value)) {
			writing.want = bare
		}
	}
	return writing
}

func hardBreakGridLater(t *testing.T, before, prefix, indent string, value hardBreakGridValue, editor bool, read func(hardBreakGridValue) *Node) []hardBreakGridLine {
	t.Helper()
	lines := strings.Split(value.html, "\n")
	forms := []string{"", prefix, prefix + pastAnyBlock}
	if editor {
		forms = forms[1:]
	}
	later := make([]hardBreakGridLine, 0, len(lines)-1)
	held := false
	for index := 1; index < len(lines); index++ {
		text := strings.TrimLeft(lines[index], " \t")
		found := false
		for _, form := range forms {
			if held {
				break
			}
			trial := hardBreakGridValue{html: strings.Join(lines[:index+1], "\n"), ending: value.ending}
			trialLines := append(slices.Clip(later), hardBreakGridLine{form, text})
			if last := lines[len(lines)-1]; index < len(lines)-1 {
				trial.html += "\n" + last
				trialLines = append(trialLines, hardBreakGridLine{prefix + pastAnyBlock, strings.TrimLeft(last, " \t")})
			}
			markdown := before + trial.written(prefix, indent, trialLines, editor) + "\n"
			if back, err := Parse(markdown); err == nil && back.Equal(read(trial)) {
				later, found = append(later, hardBreakGridLine{form, text}), true
				break
			}
		}
		if !found {
			held = true
			later = append(later, hardBreakGridLine{prefix, lines[index]})
		}
	}
	if want := value.held(prefix); held != want {
		t.Fatalf("%s: a later line no text holds as the paragraph's behind %q: %t, want %t (%q)", value, prefix, held, want, later)
	}
	return later
}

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

func hardBreakGridEndingOf(value hardBreakGridValue, base, html, hardBreak *Node) hardBreakGridAfter {
	afterHTML := func(tree *Node) []*jsonNode {
		nodes := firstNodeOfType(tree, "paragraph").Children[3:]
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

func inlineShape(paragraph *Node) string {
	if paragraph == nil {
		return "nothing"
	}
	parts := make([]string, 0, len(paragraph.Children))
	for _, child := range paragraph.Children {
		value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
		parts = append(parts, strings.TrimSpace(child.Type+" "+child.Text+value))
	}
	return strings.Join(parts, ", ")
}

func hardBreakGridTree(base *Node, after []*Node) *Node {
	tree := cloneNode(base)
	paragraph := firstNodeOfType(tree, "paragraph")
	for _, node := range after {
		paragraph.Children = append(paragraph.Children, cloneNode(node))
	}
	return tree
}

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
