package pmdoc

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"
)

func oracleAsWritten(doc *Node) *Node {
	out := StripAnchorMarks(doc)
	oracleMergeWrittenAlike(out)
	oracleWriteLineBreaksIn(out)
	oracleWriteNulsAsReplacement(out)
	return out
}

func oracleMergeWrittenAlike(node *Node) {
	kept := node.Children[:0]
	for _, child := range node.Children {
		if last := len(kept) - 1; last >= 0 && kept[last].Type == "text" && child.Type == "text" && sameWrittenMarks(kept[last].Marks, child.Marks) {
			kept[last].Text += child.Text
			continue
		}
		oracleMergeWrittenAlike(child)
		kept = append(kept, child)
	}
	node.Children = kept
}

func oracleWriteNulsAsReplacement(node *Node) {
	node.Text = nulAsReplacement(node.Text)
	node.Attrs, _ = node.Attrs.mapStrings(node.Type, false, nulAsReplacement)
	for i := range node.Marks {
		mark := &node.Marks[i]
		mark.Attrs, _ = mark.Attrs.mapStrings(mark.Type, false, nulAsReplacement)
	}
	for _, child := range node.Children {
		oracleWriteNulsAsReplacement(child)
	}
}

func oracleWriteLineBreaksIn(node *Node) {
	switch node.Type {
	case "paragraph", "heading":
		node.Children = oracleWrittenLineBreaks(node.Children)
	case "code_block":
	default:
		for _, child := range node.Children {
			oracleWriteLineBreaksIn(child)
		}
	}
}

func oracleWrittenLineBreaks(nodes []*Node) []*Node {
	out := make([]*Node, 0, len(nodes))
	appendText := func(text string, marks []Mark) {
		if text == "" {
			return
		}
		if last := len(out) - 1; last >= 0 && out[last].Type == "text" && marksEqual(out[last].Marks, marks) {
			out[last] = &Node{Type: "text", Text: out[last].Text + text, Marks: marks}
			return
		}
		out = append(out, &Node{Type: "text", Text: text, Marks: marks})
	}
	onlyWhitespaceAfter := make([]bool, len(nodes))
	whitespace := true
	for index := len(nodes) - 1; index >= 0; index-- {
		onlyWhitespaceAfter[index] = whitespace
		node := nodes[index]
		whitespace = whitespace && node.Type == "text" && strings.TrimSpace(node.Text) == ""
	}
	for index, node := range nodes {
		switch {
		case node.Type == "hardbreak" && attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value():
			appendText(" ", nil)
		case node.Type == "text" && !HasMark(node, "inlineCode") && strings.Contains(node.Text, "\n"):
			value := node.Text
			lastNonWhitespace := len(strings.TrimRightFunc(value, unicode.IsSpace))
			lineStart := 0
			for {
				lineEnd := strings.IndexByte(value[lineStart:], '\n')
				if lineEnd < 0 {
					appendText(value[lineStart:], node.Marks)
					break
				}
				lineEnd += lineStart
				appendText(value[lineStart:lineEnd], node.Marks)
				if lastNonWhitespace <= lineEnd+1 && onlyWhitespaceAfter[index] {
					appendText("\n", node.Marks)
				} else {
					out = append(out, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
				}
				lineStart = lineEnd + 1
			}
		case node.Type == "text":
			appendText(node.Text, node.Marks)
		default:
			out = append(out, node)
		}
	}
	return out
}

func writtenCommentMark(id string) Mark {
	return Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}}
}

func writtenAskMark(id string) Mark {
	return Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}}
}

func writtenCases() map[string]*Node {
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	link := func(href string) Mark { return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href)}}} }
	strong, emphasis, code := Mark{Type: "strong"}, Mark{Type: "emphasis"}, Mark{Type: "inlineCode"}
	comment, ask := writtenCommentMark("c1"), writtenAskMark("a1")
	inlineBreak := func() *Node {
		return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	}
	item := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Spread: Some(false)}}, Children: children}
	}
	list := func(items ...*Node) *Node {
		return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: items}
	}
	callout := func(id string, children ...*Node) *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some(id), Block: BlockValues{"kind": "note", "title": ""}}, Children: children}
	}
	nested := func() *Node {
		inner := list(
			item(paragraph(text("first "), text("it", comment), text("em")), callout("inner", paragraph(text("a\nb"), inlineBreak(), text("c")))),
			item(paragraph(text("second")), &Node{Type: "blockquote", Children: []*Node{paragraph(text("q"), text("uote", ask))}}),
		)
		return &Node{Type: "blockquote", Children: []*Node{
			paragraph(text("outer")),
			list(item(paragraph(text("top")), inner)),
			callout("outer", paragraph(text("in "), text("callout", comment)), list(item(paragraph(text("x\x00"), text("y", comment))))),
		}}
	}
	return map[string]*Node{
		"plain":                  doc(paragraph(text("plain text")), &Node{Type: "code_block", Children: []*Node{text("x := 1")}}),
		"plain with attributes":  doc(&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("p1")}, Children: []*Node{text("link", link("https://example.com/"))}}),
		"anchor-only marks":      doc(paragraph(text("all of it", comment)), paragraph(text("a", ask, comment), text("b", comment))),
		"an anchor in a word":    doc(paragraph(text("Use snake_"), text("ca", comment), text("se here."))),
		"an anchor under strong": doc(paragraph(text("bo", strong), text("ld", strong, comment), text(" end"))),
		"equal runs":             doc(paragraph(text("a", strong), text("b", strong), text("c"), text("d"))),
		"empty text":             doc(paragraph(text("a", strong), text("", emphasis), text("b", strong)), paragraph(text(""))),
		"text with attributes":   doc(paragraph(&Node{Type: "text", Text: "x", Attrs: Attrs{carried: carriedAttrs{"note": "y"}}}, text("z"))),
		"empty attributes":       doc(paragraph(&Node{Type: "text", Text: "x", Attrs: Attrs{carried: carriedAttrs{}}, Marks: []Mark{}}), &Node{Type: "hr", Attrs: Attrs{carried: carriedAttrs{}}}),
		"runs differing in a marker": doc(paragraph(text("a", Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("_")}}}), text("b", Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}),
			text("c", strong), text(" "), text("d", Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("_")}}}), text("e", emphasis))),
		"hard breaks": doc(paragraph(text("a"), inlineBreak(), text("b"),
			&Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, text("c"), &Node{Type: "hardbreak"}, text("d"))),
		"line feed before text":       doc(paragraph(text("one\ntwo"), text(" three", strong))),
		"line feed before whitespace": doc(paragraph(text("one\n  ")), paragraph(text("one\n"), text("  "))),
		"line feeds at the end":       doc(paragraph(text("one\ntwo\n\n\n", strong), text("\n\n"))),
		"breaks around an image": doc(paragraph(text("a"), inlineBreak(), inlineBreak(), text("b"), &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u")}}},
			text("c"), inlineBreak(), text("d", strong), inlineBreak(), inlineBreak())),
		"line feed in a heading":   doc(&Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text("a\nb"), text("c", comment)}}),
		"line feed in inline code": doc(paragraph(text("a\nb", code), text("c"))),
		"nul in text":              doc(paragraph(text("a\x00b"), text("c\x00", strong))),
		"nul in a node attribute": doc(paragraph(&Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/a\x00b"), Alt: Some("a\x00b"), Title: Some("t")}}}),
			&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("g\x00o")}}, Children: []*Node{text("a\x00b")}}),
		"nul in an href":          doc(paragraph(text("label", link("https://example.com/a\x00b"), strong))),
		"nul in a typed id":       doc(callout("c\x00d", paragraph(text("inside")))),
		"nul in a typed title":    doc(&Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "t\x00t"}}, Children: []*Node{paragraph(text("inside"))}}),
		"nul and replacement":     doc(paragraph(text("a", link("u\x00")), text("b", link("u\uFFFD")), text("c", link("u\uFFFD")), text("d", link("u\x00")))),
		"nul hrefs alike":         doc(paragraph(text("a", link("u\x00")), text("b", link("u\x00"), comment))),
		"split code block":        doc(&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("go")}}, Children: []*Node{text("x :"), text("= 1", comment), text("\ny\n")}}),
		"split frontmatter":       doc(&Node{Type: "frontmatter", Children: []*Node{text("a: "), text("b")}}, paragraph(text("x"))),
		"split table cell":        doc(writtenTable(text("he"), text("ad", comment))),
		"untouched beside one":    doc(paragraph(text("kept")), list(item(paragraph(text("kept")))), paragraph(text("ch"), text("anged", comment))),
		"nested":                  doc(nested()),
		"deeply nested nul":       doc(&Node{Type: "blockquote", Children: []*Node{list(item(paragraph(text("x")), callout("id", paragraph(text("a\x00"), text("b", ask)))))}}),
		"only an empty paragraph": doc(paragraph()),
	}
}

func writtenTable(header ...*Node) *Node {
	cell := func(kind string, children ...*Node) *Node {
		return &Node{Type: kind, Attrs: tableCellAttrs(Null[string]()), Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	return &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{cell("table_header", header...)}},
		{Type: "table_row", Children: []*Node{cell("table_cell", &Node{Type: "text", Text: "body"})}},
	}}
}

func writtenCorpus(t *testing.T, size int) string {
	t.Helper()
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	var corpus strings.Builder
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		corpus.Write(markdown)
		corpus.WriteString("\n\n")
	}
	once := corpus.String()
	return strings.Repeat(once, (size+len(once)-1)/len(once))
}

var writtenRealSize = struct {
	sync.Mutex
	docs map[int]*Node
}{docs: map[int]*Node{}}

func writtenRealSizeDoc(t *testing.T, size int) *Node {
	t.Helper()
	writtenRealSize.Lock()
	defer writtenRealSize.Unlock()
	if doc, ok := writtenRealSize.docs[size]; ok {
		return doc
	}
	doc, err := parseRenderingWithBlockIDs(writtenCorpus(t, size), counterBlockIDs())
	if err != nil {
		t.Fatalf("parse the corpus repeated to %d bytes: %v", size, err)
	}
	addWrittenBranches(doc)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the corpus repeated to %d bytes with anchors: %v", size, err)
	}
	writtenRealSize.docs[size] = doc
	return doc
}

func addWrittenBranches(doc *Node) {
	count := 0
	middle := func(value string, part int) int {
		at := len(value) * part / 3
		for at < len(value) && !utf8.RuneStart(value[at]) {
			at++
		}
		return at
	}
	anchored := func(marks []Mark, anchor Mark) []Mark {
		out := append(slices.Clone(marks), anchor)
		sortMarks(out)
		return out
	}
	var visit func(node *Node)
	visit = func(node *Node) {
		textblock := node.Type == "paragraph" || node.Type == "heading"
		if !textblock && node.Type != "code_block" {
			for _, child := range node.Children {
				visit(child)
			}
			return
		}
		children := make([]*Node, 0, len(node.Children))
		for _, child := range node.Children {
			if child.Type != "text" || len(child.Text) < 6 {
				children = append(children, child)
				continue
			}
			count++
			value := child.Text
			if textblock && count%7 == 0 {
				at := middle(value, 1)
				value = value[:at] + "\n" + value[at:]
			}
			if textblock && count%11 == 0 {
				value += "\n "
			}
			if count%17 == 0 {
				at := middle(value, 2)
				value = value[:at] + "\x00" + value[at:]
			}
			anchor := writtenCommentMark(fmt.Sprintf("c%d", count))
			if textblock && count%2 == 0 {
				anchor = writtenAskMark(fmt.Sprintf("a%d", count))
			}
			first, second := middle(value, 1), middle(value, 2)
			switch {
			case count%5 == 0 && 0 < first && first < second && second < len(value):
				children = append(children,
					&Node{Type: "text", Text: value[:first], Marks: child.Marks},
					&Node{Type: "text", Text: value[first:second], Marks: anchored(child.Marks, anchor)},
					&Node{Type: "text", Text: value[second:], Marks: child.Marks})
			case count%3 == 0 && 0 < first && first < len(value):
				children = append(children,
					&Node{Type: "text", Text: value[:first], Marks: child.Marks},
					&Node{Type: "text", Text: value[first:], Marks: anchored(child.Marks, anchor)})
			default:
				children = append(children, &Node{Type: "text", Text: value, Marks: child.Marks})
			}
			if textblock && count%9 == 0 {
				children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}, &Node{Type: "text", Text: "after"})
			}
			if textblock && count%13 == 0 {
				children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, &Node{Type: "text", Text: "next"})
			}
		}
		node.Children = children
	}
	visit(doc)
}

func writtenJSON(t *testing.T, name string, tree *Node) []byte {
	t.Helper()
	encoded, err := tree.JSON()
	if err != nil {
		t.Fatalf("%s: JSON: %v", name, err)
	}
	return encoded
}

func firstDifference(got, want []byte) string {
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	from := max(at-80, 0)
	return fmt.Sprintf("at byte %d:\n got  %q\n want %q", at, got[from:min(at+80, len(got))], want[from:min(at+80, len(want))])
}

func assertWrittenAsOracle(t *testing.T, name string, doc *Node) {
	t.Helper()
	want := oracleAsWritten(doc)
	got := asWritten(doc)
	if gotJSON, wantJSON := writtenJSON(t, name+" asWritten", got), writtenJSON(t, name+" oracle", want); !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s: asWritten differs from the old pipeline %s", name, firstDifference(gotJSON, wantJSON))
	}
	gotMarkdown, gotOffsets, gotErr := RenderWithBlockOffsets(doc)
	wantMarkdown, wantOffsets, wantErr := RenderWithBlockOffsets(want)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("%s: RenderWithBlockOffsets error %v, the old pipeline's %v", name, gotErr, wantErr)
	}
	if gotMarkdown != wantMarkdown {
		t.Fatalf("%s: RenderWithBlockOffsets markdown differs %s", name, firstDifference([]byte(gotMarkdown), []byte(wantMarkdown)))
	}
	if !reflect.DeepEqual(gotOffsets, wantOffsets) {
		t.Fatalf("%s: RenderWithBlockOffsets offsets differ:\n got  %v\n want %v", name, gotOffsets, wantOffsets)
	}
}

func TestAsWrittenIsTheOldPipelineOnEveryBranch(t *testing.T) {
	t.Parallel()
	for name, doc := range writtenCases() {
		t.Run(name, func(t *testing.T) {
			assertWrittenAsOracle(t, name, doc)
		})
	}
}

func TestAsWrittenIsTheOldPipelineOnRealSizeDocuments(t *testing.T) {
	t.Parallel()
	for _, size := range []int{150_000, 660_000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			doc := writtenRealSizeDoc(t, size)
			if _, _, err := RenderWithBlockOffsets(doc); err != nil {
				t.Fatalf("the corpus repeated to %d bytes does not render: %v", size, err)
			}
			assertWrittenAsOracle(t, fmt.Sprintf("corpus to %d bytes", size), doc)
		})
	}
}

func TestAsWrittenSharesWhatItWritesAsItIs(t *testing.T) {
	cases := writtenCases()
	for _, name := range []string{"plain", "plain with attributes"} {
		t.Run(name, func(t *testing.T) {
			plain := cases[name]
			if got := asWritten(plain); got != plain {
				t.Fatal("asWritten copied a document it writes as it is")
			}
			if allocations := testing.AllocsPerRun(10, func() { asWritten(plain) }); allocations != 0 {
				t.Fatalf("asWritten allocated %v times for a document it writes as it is", allocations)
			}
		})
	}
	beside := cases["untouched beside one"]
	got := asWritten(beside)
	if got == beside || got.Children[0] != beside.Children[0] || got.Children[1] != beside.Children[1] || got.Children[2] == beside.Children[2] {
		t.Fatal("asWritten did not share exactly the blocks it writes as they are")
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestAsWrittenJoinsABlocksTextOnce(t *testing.T) {
	const pieces = 1 << 13
	lineFeeds := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat("a", pieces) + strings.Repeat("\n", pieces)}}}
	inlineBreaks := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a"}}}
	for range pieces {
		inlineBreaks.Children = append(inlineBreaks.Children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}})
	}
	for name, paragraph := range map[string]*Node{"line feeds at the end": lineFeeds, "inline breaks": inlineBreaks} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		asWritten(&Node{Type: "doc", Children: []*Node{paragraph}})
		runtime.ReadMemStats(&after)
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > pieces<<8 {
			t.Errorf("%s: the written form of %d pieces takes %d bytes, want at most %d", name, pieces, allocated, pieces<<8)
		}
	}
}

func TestRenderAndReadBackLeaveTheirInputUntouched(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, name string, tree *Node, eachStep bool) {
		t.Helper()
		before := writtenJSON(t, name, tree)
		variant := cloneNode(tree)
		variant.Children = append(variant.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a variant"}}})
		variantBefore := writtenJSON(t, name+" variant", variant)
		untouched := func(step string) {
			t.Helper()
			if after := writtenJSON(t, name, tree); !bytes.Equal(after, before) {
				t.Fatalf("%s: %s wrote its input %s", name, step, firstDifference(after, before))
			}
			if after := writtenJSON(t, name+" variant", variant); !bytes.Equal(after, variantBefore) {
				t.Fatalf("%s: %s wrote the variant %s", name, step, firstDifference(after, variantBefore))
			}
		}
		for _, step := range []struct {
			name string
			run  func()
		}{
			{"asWritten", func() { asWritten(tree) }},
			{"Render", func() { _, _ = Render(tree) }},
			{"RenderWithBlockOffsets", func() { _, _, _ = RenderWithBlockOffsets(tree) }},
			{"ReadBack", func() { _, _ = ReadBack(tree) }},
			{"NewMisread", func() { _, _ = NewMisread(tree, variant) }},
			{"NewMisread of the variant", func() { _, _ = NewMisread(variant, tree) }},
			{"RefuseMisreadDocument", func() { _ = RefuseMisreadDocument(tree) }},
		} {
			step.run()
			if eachStep {
				untouched(step.name)
			}
		}
		if !eachStep {
			untouched("one of asWritten, Render, RenderWithBlockOffsets, ReadBack, NewMisread and RefuseMisreadDocument")
		}
	}
	for name, doc := range writtenCases() {
		t.Run(name, func(t *testing.T) { check(t, name, doc, true) })
	}
	for _, size := range []int{150_000, 660_000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			check(t, fmt.Sprintf("corpus to %d bytes", size), writtenRealSizeDoc(t, size), size < 660_000)
		})
	}
}

func TestWrittenMarksDoesNotAliasABareURLsMarks(t *testing.T) {
	t.Parallel()
	const url = "https://example.com"
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url)}}}
	for _, marks := range [][]Mark{{link, {Type: "strong"}}, {link}} {
		node := &Node{Type: "text", Text: url, Marks: marks}
		want := slices.Clone(node.Marks)
		written := writtenMarks(node, false, false)
		if !reflect.DeepEqual(written, want[1:]) {
			t.Fatalf("writtenMarks = %v, want the bare URL's link left out: %v", written, want[1:])
		}
		written = append(written, Mark{Type: "emphasis"})
		if !reflect.DeepEqual(node.Marks, want) {
			t.Fatalf("with a mark appended to what writtenMarks returned, %v, the node's marks are %v, want %v", written, node.Marks, want)
		}
	}
}

func TestTheBufferIsSizedByTheTextAndTheHTML(t *testing.T) {
	t.Parallel()
	address := "https://x.test/" + strings.Repeat("a", 262_144-len("https://x.test/"))
	inner := typedLink("", address+"b").Marks
	code := Mark{Type: "inlineCode"}
	var oneLink, twoLinks []*Node
	for range 4_096 {
		oneLink = append(oneLink, typedLink("x", address), typedLink("y", address, code))
		twoLinks = append(twoLinks, typedLink("x", address, inner...))
	}
	for _, row := range []struct {
		name        string
		inline      []*Node
		least, most int
	}{
		{"one link with a long address around texts and code", oneLink, 8_192, 2 * 8_192},
		{"two links with long addresses on each text", twoLinks, 4_096, 2 * 4_096},
		{"an html node between texts", []*Node{typedText("a"), {Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!--" + strings.Repeat("a", 8_184) + "-->")}}}, typedText("b")}, 8_193, 2 * 8_193},
		{"more text than a document may hold", []*Node{typedText(strings.Repeat("a", 2*MaxDocumentBytes))}, MaxDocumentBytes, MaxDocumentBytes},
	} {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.inline}}}
		if size := bufferSize(doc); size < row.least || size > row.most {
			t.Errorf("%s: bufferSize = %d, want %d to %d", row.name, size, row.least, row.most)
		}
	}
}
