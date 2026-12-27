package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var seededGoldensDir = filepath.Join("testdata", "basebytes")

var seededGroups = []string{"fixed", "title", "code", "html", "language", "frontmatter"}

const (
	seededSeed     = 1
	seededVariants = 8
)

type seededSource struct{ state uint64 }

func (s *seededSource) intn(n int) int {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

func seededPick[T any](s *seededSource, choices []T) T { return choices[s.intn(len(choices))] }

var seededLines = []string{
	"a", "b c", "", " ", "  b", "    code", "\tb",
	"# b", "## c", "===", "---", "***", "- b", "+ b", "* b", "*", "-", "1.", "1. b", "10. b", "2) b", "> d",
	"~~~", "~~~ b", "```", "``", "`",
	"<span>", "<x>", "<div>", "</div>", "<!--", "-->", "<pre>", "<?", "<!x", "<![CDATA[",
	"| a | b |", "|-|", "|-|-|", "-|-", "|-|-|-|",
	":::", ":::x", "[^n]: b", "[x]: u",
	"a\\", "&", "&amp;", "a*", "*b", "**", "_", "~~", "\"", "'", ")",
}

var seededLineBreaks = []string{"\n", "\n", "\n", "\r\n", "\r"}

var seededHTMLValues = []string{
	"<b>", "</b>", "<span>", "<x>", `<a id="x">`, "<br/>", "<div>", "<!-- c -->", "<?p?>", "<!x>", "<![CDATA[x]]>",
	"~~~", "#\n", "   # b\r", "***\n  ", "<\ufeffa", "<span\rtitle=\"x\">", "x", "<",
}

var seededLanguages = []string{"a", "c++", "a b", "a\tb", "~note", "~~a`b", "a\n`", "a\\b", "a&b", "&amp;", "a\nb", "a\rb", "`", " a", "a "}

var seededCodeTexts = []string{"x", "~~~", "```", "~~~~~~~~~~", "````", "a\n~~~\nb", "x\n```"}

var seededFrontmatterTexts = []string{"x", "---\na: 1\n---", "---\n---\n- one\n---", "---\na\rb\n---", "---\r\na: 1\r\n---", "\ufeffx", "---\na\nb\n---"}

var seededLongLine = strings.Repeat("a", 1024) + " | b |"

var seededBefore = []string{"see ", "~~~ see ", "# ", "- ", "10. ", "~~~ ", "a | b ", "===", "a*", "**", "x ", "!", "a\n", "<x>\n", seededLongLine}

var seededAfter = []string{" y", "*b", " #", "# b", "- b", "===", "|-|-|", "~~~", "\n===", "\n- b", "\n|-|-|", "\n# b", "\n~~~", "\n10. b", seededLongLine}

type seededContext struct {
	name                   string
	opens, closes, oneLine bool
	blocks                 func(inline []*Node) []*Node
}

func seededParagraphBlocks(inline []*Node) []*Node { return []*Node{seededParagraph(inline...)} }

var seededContexts = []seededContext{
	{name: "paragraph start", opens: true, blocks: seededParagraphBlocks},
	{name: "paragraph middle", blocks: seededParagraphBlocks},
	{name: "paragraph end", closes: true, blocks: seededParagraphBlocks},
	{name: "after a hard break", opens: true, blocks: func(inline []*Node) []*Node {
		return []*Node{seededParagraph(append([]*Node{seededText("a"), seededHardBreak()}, inline...)...)}
	}},
	{name: "quote", blocks: func(inline []*Node) []*Node { return []*Node{seededQuote(seededParagraph(inline...))} }},
	{name: "list item", blocks: func(inline []*Node) []*Node {
		return []*Node{seededBulletList(seededItem(seededParagraph(inline...)))}
	}},
	{name: "list item after an empty one", blocks: func(inline []*Node) []*Node {
		return []*Node{seededBulletList(seededItem(seededParagraph()), seededItem(seededParagraph(inline...)))}
	}},
	{name: "ordered item 10.", blocks: func(inline []*Node) []*Node {
		return []*Node{seededOrderedList(10, seededItem(seededParagraph(inline...)))}
	}},
	{name: "footnote definition", blocks: func(inline []*Node) []*Node { return seededFootnote(seededParagraph(inline...)) }},
	{name: "typed block", blocks: func(inline []*Node) []*Node { return []*Node{seededCallout(seededParagraph(inline...))} }},
	{name: "level-one heading", blocks: func(inline []*Node) []*Node { return []*Node{seededHeading(1, inline...)} }},
	{name: "level-one heading with a hard break", blocks: func(inline []*Node) []*Node {
		return []*Node{seededHeading(1, append([]*Node{seededText("h"), seededHardBreak()}, inline...)...)}
	}},
	{name: "level-two heading", blocks: func(inline []*Node) []*Node { return []*Node{seededHeading(2, inline...)} }},
	{name: "level-two heading with a hard break", blocks: func(inline []*Node) []*Node {
		return []*Node{seededHeading(2, append([]*Node{seededText("h"), seededHardBreak()}, inline...)...)}
	}},
	{name: "table cell", oneLine: true, blocks: func(inline []*Node) []*Node { return []*Node{seededTable(inline...)} }},
}

var seededInlineWriters = []struct {
	group, name string
	node        func(g *seededGenerator) *Node
}{
	{"title", "link title", func(g *seededGenerator) *Node { return seededLink("x", g.text()) }},
	{"title", "image title", func(g *seededGenerator) *Node { return seededImage(g.text()) }},
	{"title", "linked image link title", func(g *seededGenerator) *Node {
		return seededLinkedImage(seededPick(&g.source, []any{nil, "t"}), "https://u.test", g.text())
	}},
	{"code", "code span", func(g *seededGenerator) *Node { return seededCodeSpan(g.text()) }},
	{"html", "html value", func(g *seededGenerator) *Node { return seededHTML(g.htmlValue()) }},
}

type seededTree struct {
	group, name string
	tree        *Node
}

type seededGenerator struct {
	t      testing.TB
	source seededSource
	trees  []seededTree
}

func seededTrees(t testing.TB) []seededTree {
	t.Helper()
	g := &seededGenerator{t: t, source: seededSource{state: seededSeed}}
	g.fixed()
	for _, writer := range seededInlineWriters {
		for _, context := range seededContexts {
			for variant := range seededVariants {
				blocks := context.blocks(g.around(context, writer.node(g)))
				g.add(writer.group, fmt.Sprintf("%s/%s/%d", writer.name, context.name, variant), g.later(blocks)...)
			}
		}
	}
	for _, context := range seededContexts {
		for variant := range seededVariants {
			code := seededCodeBlock(g.language(), seededPick(&g.source, seededCodeTexts))
			marker := seededText("X")
			blocks := seededPlaceBlock(context.blocks([]*Node{marker}), marker, code, context.opens, g.around(context))
			g.add("language", fmt.Sprintf("language/%s/%d", context.name, variant), g.later(blocks)...)
		}
	}
	for _, context := range seededContexts {
		for variant := range seededVariants {
			front := seededFrontmatter(g.frontmatterText())
			blocks := append([]*Node{front}, context.blocks(g.around(context))...)
			g.add("frontmatter", fmt.Sprintf("front matter/%s/%d", context.name, variant), blocks...)
		}
	}
	return g.trees
}

func (g *seededGenerator) fixed() {
	see := func(node *Node) *Node { return seededParagraph(seededText("see "), node) }
	link := func(title string) *Node { return seededLink("x", title) }
	text, code, html := seededText, seededCodeSpan, seededHTML
	add := func(name string, blocks ...*Node) { g.add("fixed", "fixed/"+name, blocks...) }

	add("a title a\\n~~~\\n# b", see(link("a\n~~~\n# b")))
	add("a title a\\n~~~\\n# b in a quote", seededQuote(see(link("a\n~~~\n# b"))))
	add("a title a\\n\\nb", see(link("a\n\nb")))
	add("a title a\\n<span>\\n+ b", see(link("a\n<span>\n+ b")))
	add("a title a\\n<x>\\n# b", see(link("a\n<x>\n# b")))
	add("text ~~~ see before a title a\\n# b", seededParagraph(text("~~~ see "), link("a\n# b")))
	add("a 1,030-byte line holding pipes before a title holding a delimiter row", seededParagraph(text(seededLongLine), link("a\n|-|-|-|\nc")))
	add("a linked image's link title with no link", seededParagraph(seededLinkedImage(nil, "", "t")))
	add("a code span a\\n~~~\\n# b\\nc", seededParagraph(code("a\n~~~\n# b\nc")))
	add("text # and a code span a\\n===\\nb", seededParagraph(text("# "), code("a\n===\nb")))
	add("a code span a\\n<x>\\n## c", see(code("a\n<x>\n## c")))
	add("a code span &\\n``", seededParagraph(code("&\n``")))
	add("a code span \\n``\\nb", seededParagraph(code("\n``\nb")))
	add("a code span &\\n`` after a hard break", seededParagraph(text("a"), seededHardBreak(), code("&\n``")))
	add("a code span \\n``\\nb after a hard break", seededParagraph(text("a"), seededHardBreak(), code("\n``\nb")))
	add("a code span \\r\\na ", seededParagraph(code("\r\na ")))
	add("a code span a\\rb in a level-one heading", seededHeading(1, code("a\rb")))
	add("a 1,030-byte line holding pipes before a code span holding a delimiter row", seededParagraph(text(seededLongLine), code("a\n|-|-|-|\nc")))
	for _, before := range []string{"*", "1.", "10. b", "<x>"} {
		for _, opens := range []string{"===", "- b", "# b", "~~~"} {
			lines := "a\n" + before + "\n" + opens
			add(fmt.Sprintf("a title %q", lines), see(link(lines)))
			add(fmt.Sprintf("a code span %q", lines), see(code(lines)))
		}
	}
	add("an HTML value holding a ::: line in a typed block", seededCallout(seededParagraph(text("x "), html("<a title=\"\n:::\n\">"), text(" y"))))
	add("an HTML value whose later line is indented", seededParagraph(text("x "), html("<span\n  title=\"x\">"), text(" y")))
	add("an HTML value opening with a U+FEFF after its <", seededParagraph(html("<\ufeffa")))
	add("an HTML value ~~~ after x ", seededParagraph(text("x "), html("~~~")))
	add("an HTML value #\\n after ! and x ", seededParagraph(text("!"), text("x "), html("#\n")))
	add("an HTML value    # b\\r after x  and x ", seededParagraph(text("x "), text("x "), html("   # b\r")))
	add("an HTML value ***\\n   in a level-one heading after a hard break", seededHeading(1, text("a"), seededHardBreak(), text("x "), html("***\n  ")))
	add("an HTML value <pre> before two paragraphs", seededParagraph(html("<pre>")), seededParagraph(text("b")), seededParagraph(text("c")))
	add("a one-byte HTML value x between a* and *b", seededParagraph(text("a*"), html("x"), text("*b")))
	add("a one-byte HTML value < between a* and *b", seededParagraph(text("a*"), html("<"), text("*b")))
	add("a language a\\n` over ~~~", seededCodeBlock("a\n`", "~~~"))
	add("a language a\\n` over ten tildes", seededCodeBlock("a\n`", strings.Repeat("~", 10)))
	add("front matter a\\rb", seededFrontmatter("---\na\rb\n---"), seededParagraph(text("after")))
	add("front matter opening with a U+FEFF", seededFrontmatter("\ufeffx"))
	add("front matter that is not the first block", seededParagraph(text("x")), seededFrontmatter("---\na: 1\n---"))
}

func (g *seededGenerator) add(group, name string, blocks ...*Node) {
	g.t.Helper()
	tree := &Node{Type: "doc", Children: blocks}
	minted := 0
	ensureBlockIDs(tree, func() string {
		minted++
		return fmt.Sprintf("b%d", minted)
	})
	written, err := tree.JSON()
	if err != nil {
		g.t.Fatalf("seeded tree %s: %v", name, err)
	}
	read, err := FromJSON(written)
	if err != nil {
		g.t.Fatalf("seeded tree %s: %v", name, err)
	}
	g.trees = append(g.trees, seededTree{group: group, name: name, tree: read})
}

func (g *seededGenerator) text() string {
	var text strings.Builder
	for line := range 1 + g.source.intn(4) {
		if line > 0 {
			text.WriteString(seededPick(&g.source, seededLineBreaks))
		}
		text.WriteString(seededPick(&g.source, seededLines))
	}
	if text.Len() == 0 {
		return "a"
	}
	return text.String()
}

func (g *seededGenerator) htmlValue() string {
	switch g.source.intn(5) {
	case 0:
		return seededPick(&g.source, seededHTMLValues)
	case 1:
		return `<span title="` + g.text() + `">`
	case 2:
		return "<!--" + g.text() + "-->"
	case 3:
		return "<" + g.text()
	}
	return g.text()
}

func (g *seededGenerator) language() string {
	if g.source.intn(2) == 0 {
		return seededPick(&g.source, seededLanguages)
	}
	return g.text()
}

func (g *seededGenerator) frontmatterText() string {
	switch g.source.intn(3) {
	case 0:
		return seededPick(&g.source, seededFrontmatterTexts)
	case 1:
		return "---\n" + g.text() + "\n---"
	}
	return g.text()
}

func (g *seededGenerator) around(context seededContext, nodes ...*Node) []*Node {
	text := func(choices []string) *Node {
		drawn := seededPick(&g.source, choices)
		if context.oneLine {
			drawn = strings.ReplaceAll(drawn, "\n", " ")
		}
		return seededText(drawn)
	}
	var inline []*Node
	if !context.opens && g.source.intn(4) > 0 {
		if g.source.intn(8) == 0 {
			inline = append(inline, seededHTML(seededPick(&g.source, []string{"<span>", "<x>"})))
		} else {
			inline = append(inline, text(seededBefore))
		}
	}
	inline = append(inline, nodes...)
	if !context.closes && g.source.intn(4) > 0 {
		inline = append(inline, text(seededAfter))
	}
	if len(inline) == 0 {
		return []*Node{seededText("a")}
	}
	if last := inline[len(inline)-1]; len(nodes) == 0 {
		last.Text = strings.TrimSuffix(last.Text, "\n")
	}
	return inline
}

func (g *seededGenerator) later(blocks []*Node) []*Node {
	if g.source.intn(3) == 0 {
		return append(blocks, seededParagraph(seededText("after")))
	}
	return blocks
}

func seededPlaceBlock(blocks []*Node, marker, block *Node, before bool, inline []*Node) []*Node {
	doc := &Node{Type: "doc", Children: blocks}
	var path []*Node
	var find func(node *Node) bool
	find = func(node *Node) bool {
		path = append(path, node)
		if node == marker {
			return true
		}
		for _, child := range node.Children {
			if find(child) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if !find(doc) {
		panic("seededPlaceBlock: no marker")
	}
	textblock := path[len(path)-2]
	at := slices.Index(textblock.Children, marker)
	textblock.Children = slices.Concat(textblock.Children[:at], inline, textblock.Children[at+1:])
	for depth := len(path) - 2; depth > 0; depth-- {
		switch container := path[depth-1]; container.Type {
		case "doc", "blockquote", "list_item", "footnote_definition", "callout":
			at := slices.Index(container.Children, path[depth])
			if !before {
				at++
			}
			container.Children = slices.Insert(container.Children, at, block)
			if container.Type == "list_item" {
				container.Attrs = seededItemAttrs(true)
			}
			return doc.Children
		}
	}
	panic("seededPlaceBlock: no container")
}

func seededText(text string) *Node { return &Node{Type: "text", Text: text} }

func seededParagraph(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }

func seededHeading(level int, children ...*Node) *Node {
	return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}, Children: children}
}

func seededHardBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

func seededQuote(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }

func seededItem(children ...*Node) *Node {
	return &Node{Type: "list_item", Attrs: seededItemAttrs(false), Children: children}
}

func seededItemAttrs(spread bool) Attrs {
	return Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(spread)}}
}

func seededBulletList(items ...*Node) *Node {
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: items}
}

func seededOrderedList(order int, items ...*Node) *Node {
	return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(order)), Spread: Some(false)}}, Children: items}
}

func seededFootnote(children ...*Node) []*Node {
	label := Attrs{Core: FootnoteAttrs{Label: Some("n")}}
	return []*Node{
		seededParagraph(seededText("x"), &Node{Type: "footnote_reference", Attrs: label}),
		{Type: "footnote_definition", Attrs: label, Children: children},
	}
}

func seededCallout(children ...*Node) *Node {
	return &Node{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note", "title": "T"}}, Children: children}
}

func seededTable(inline ...*Node) *Node {
	cell := Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(1.0), Colwidth: Null[[]float64](), Rowspan: Some(1.0)}}
	return &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{{Type: "table_header", Attrs: cell, Children: []*Node{seededParagraph(seededText("h"))}}}},
		{Type: "table_row", Children: []*Node{{Type: "table_cell", Attrs: cell, Children: []*Node{seededParagraph(inline...)}}}},
	}}
}

func seededLink(text, title string) *Node {
	return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://u.test"), Title: Some(title)}}}}}
}

func seededImage(title string) *Node {
	return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Some(title)}}}
}

func seededLinkedImage(title, link, linkTitle any) *Node {
	return &Node{Type: "image", Attrs: decodeNodeAttrs("image", map[string]any{"src": "i.png", "alt": "x", "title": title, "link": link, "linkTitle": linkTitle}, false, false)}
}

func seededCodeSpan(text string) *Node {
	return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "inlineCode"}}}
}

func seededHTML(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

func seededCodeBlock(language, text string) *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{seededText(text)}}
}

func seededFrontmatter(text string) *Node {
	return &Node{Type: "frontmatter", Children: []*Node{seededText(text)}}
}

type seededGolden struct {
	Name     string          `json:"name"`
	Tree     json.RawMessage `json:"tree"`
	Markdown string          `json:"markdown"`
	Offsets  json.RawMessage `json:"offsets"`
}

func seededJSON(t testing.TB, value any) []byte {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func readSeededGoldens(t testing.TB) []seededGolden {
	t.Helper()
	var goldens []seededGolden
	for _, group := range seededGroups {
		path := filepath.Join(seededGoldensDir, group+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var entries []seededGolden
		if err := json.Unmarshal(raw, &entries); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		goldens = append(goldens, entries...)
	}
	return goldens
}

// TestWriteBaseBytesGoldens holds the golden files of testdata/basebytes to the seeded trees: each
// golden holds its tree's name and tree, in order. With -update it writes them, each tree with
// RenderWithBlockOffsets' bytes and block offsets, and it is run so only at commit 3161ca6b, where
// RenderWithBlockOffsets writes each of the five writers as the release before stores it: those are
// the bytes BaseBytesWithOffsets is held to (TestBaseBytesWithOffsetsIsTheReleaseBeforesRender),
// which a build that spells the writers renders otherwise.
//
//	git archive 3161ca6b39c597ae48e841dc467542d1db2eb368 packages/envoy | tar -x -C <dir>
//	cp spell_generator_trees_test.go <dir>/packages/envoy/internal/dispatch/pmdoc/
//	go test ./internal/dispatch/pmdoc -run '^TestWriteBaseBytesGoldens$' -update # in <dir>/packages/envoy
//	cp -r <dir>/packages/envoy/internal/dispatch/pmdoc/testdata/basebytes testdata/
func TestWriteBaseBytesGoldens(t *testing.T) {
	t.Parallel()
	trees := seededTrees(t)
	if *updateGoldens {
		if err := os.MkdirAll(seededGoldensDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, group := range seededGroups {
			var out bytes.Buffer
			out.WriteString("[\n")
			for _, tree := range trees {
				if tree.group != group {
					continue
				}
				markdown, offsets, err := RenderWithBlockOffsets(tree.tree)
				if err != nil {
					t.Fatalf("%s: RenderWithBlockOffsets: %v", tree.name, err)
				}
				if out.Len() > len("[\n") {
					out.WriteString(",\n")
				}
				out.Write(seededJSON(t, seededGolden{Name: tree.name, Tree: seededJSON(t, tree.tree.toJSON()), Markdown: markdown, Offsets: seededJSON(t, offsets)}))
			}
			out.WriteString("\n]\n")
			path := filepath.Join(seededGoldensDir, group+".json")
			if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
		return
	}
	goldens := readSeededGoldens(t)
	if len(goldens) != len(trees) {
		t.Fatalf("testdata/basebytes holds %d trees, the generator makes %d: write the goldens again at commit 3161ca6b", len(goldens), len(trees))
	}
	for index, golden := range goldens {
		tree := trees[index]
		read, err := FromJSON(golden.Tree)
		if golden.Name != tree.name || err != nil || !read.EqualWithBlockIDs(tree.tree) {
			t.Fatalf("golden %d is %s (%v), the generator's tree %s: write the goldens again at commit 3161ca6b", index, golden.Name, err, tree.name)
		}
	}
}
