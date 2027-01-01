//go:build testhooks

package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func frozenWriteInlineText(r *renderer, node *Node, position *inlinePosition, prefix string, context escapeContext) {
	if HasMark(node, "inlineCode") {
		r.writeInlineText(node, position, prefix, context)
		return
	}

	value := node.Text
	context.scan = newForwardScan(value)
	segmentStart := 0
	lineStart, textLineStart := -1, -1
	if position.atLineStart {
		lineStart = 0
	}
	if position.atTextStart {
		textLineStart = 0
	}
	for byteOffset, char := range value {
		if len(context.cuts) > 0 && context.cuts[0].offset == byteOffset {
			context.segment++
			r.segments.cutAt(r.b.Len()+byteOffset-segmentStart, context.segment, &context)
			context.cuts = context.cuts[1:]
		}
		width := utf8.RuneLen(char)
		context.textLineStart = textLineStart
		context.afterMarker = position.afterMarker
		escape := mayNeedEscape(char) && needsInlineEscape(value, byteOffset, char, &context) || char == '<' && r.escapesOpener(node, byteOffset)
		if r.addresses != nil {
			escape = r.escapesTyped(node, byteOffset, char, value[segmentStart:byteOffset], escape)
		}
		if lineStart >= 0 && r.heldLineStart == nil {
			switch lineStartOf(value, lineStart, byteOffset, char, escape, context.paragraph) {
			case lineStartEscaped:
				escape = true
				lineStart = -1
			case lineStartHeld:
				r.holdLineStart(value[segmentStart:byteOffset], char, position, prefix, byteOffset == lineStart, context.paragraph)
				segmentStart = byteOffset
				lineStart = -1
			case lineStartAsIs:
				lineStart = -1
			}
		}
		if byteOffset == 0 && context.flankFirst || byteOffset+width == len(value) && context.flankLast {
			r.writeText(value[segmentStart:byteOffset])
			if context.pairBackslash && escapedByBackslashes(r.b.Bytes(), r.b.Len()) {
				r.writeSyntax(`\`)
			}
			r.writeSyntax(numericEntity(char))
			segmentStart = byteOffset + width
		} else if escape {
			r.writeText(value[segmentStart:byteOffset])
			r.writeSyntax(textEscape(char, context.tildeBackslash))
			segmentStart = byteOffset + width
		} else {
			switch char {
			case '\ufeff':
				if r.b.Len()+byteOffset-segmentStart == 0 {
					r.writeSyntax(leadingMarkReference)
					segmentStart = byteOffset + width
				}
			case '<':
				r.openers = append(r.openers, angleOpener{at: r.b.Len() + byteOffset - segmentStart, node: node, offset: byteOffset})
			}
		}
		lineEnd := char == '\n'
		if lineEnd {
			r.writeText(value[segmentStart:byteOffset])
			segmentStart = byteOffset
			r.endLine(true)
			lineStart, textLineStart = byteOffset+width, byteOffset+width
			position.afterLine = true
		}
		position.atLineStart = lineEnd
		position.atTextStart = lineEnd
		position.afterMarker = false
	}
	r.writeText(value[segmentStart:])
}

type namedDocument struct {
	name string
	doc  *Node
}

type writtenLayout struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
	err      string
}

func layoutsWritten(documents []namedDocument, writer func(*renderer, *Node, *inlinePosition, string, escapeContext)) []writtenLayout {
	inlineTextWriter = writer
	defer func() { inlineTextWriter = nil }()
	written := make([]writtenLayout, len(documents))
	var taken atomic.Int64
	var writers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		writers.Go(func() {
			for index := int(taken.Add(1)) - 1; index < len(documents); index = int(taken.Add(1)) - 1 {
				markdown, offsets, layout, err := RenderWithLayout(documents[index].doc)
				written[index] = writtenLayout{markdown: markdown, offsets: offsets, layout: layout, err: fmt.Sprint(err)}
			}
		})
	}
	writers.Wait()
	return written
}

func assertWrittenAsFrozen(t *testing.T, documents []namedDocument) []writtenLayout {
	t.Helper()
	wanted, written := layoutsWritten(documents, frozenWriteInlineText), layoutsWritten(documents, nil)
	differing := 0
	for index, got := range written {
		name, want := documents[index].name, wanted[index]
		switch {
		case got.err != want.err:
			t.Errorf("%s: RenderWithLayout error %s, the frozen writer's %s", name, got.err, want.err)
		case got.markdown != want.markdown:
			t.Errorf("%s: the markdown differs from the frozen writer's %s", name, firstDifference([]byte(got.markdown), []byte(want.markdown)))
		case !reflect.DeepEqual(got.offsets, want.offsets):
			t.Errorf("%s: the block offsets are %v, the frozen writer's %v", name, got.offsets, want.offsets)
		case !reflect.DeepEqual(got.layout, want.layout):
			t.Errorf("%s: the layout is %+v, the frozen writer's %+v", name, got.layout, want.layout)
		default:
			continue
		}
		if differing++; differing == 10 {
			break
		}
	}
	return written
}

//nolint:paralleltest // it replaces the process-wide inlineTextWriter.
func TestTheCorporaAreWrittenAsTheFrozenWriterWritesThem(t *testing.T) {
	documents := corpusDocuments(t)
	if len(documents) < 300 {
		t.Fatalf("the corpora hold %d documents, want at least 300", len(documents))
	}
	assertWrittenAsFrozen(t, documents)
}

func corpusDocuments(t *testing.T) []namedDocument {
	t.Helper()
	var documents []namedDocument
	add := func(name string, doc *Node) { documents = append(documents, namedDocument{name: name, doc: doc}) }
	parse := func(name, markdown string) {
		if doc, err := ParseWithBlockIDs(markdown, counterBlockIDs()); err == nil {
			add(name, doc)
		}
	}
	for name, doc := range writtenCases() {
		add(name, doc)
	}
	for _, corpus := range corpusMarkdown(t) {
		parse("corpus "+corpus.name, corpus.markdown)
	}
	for index, doc := range joinedCorpora(t, counterBlockIDs()) {
		add(fmt.Sprintf("joined corpus %d", index), doc)
	}
	for _, fixture := range loadFixtures(t) {
		doc, err := FromJSON(fixture.PMJSON)
		if err != nil {
			t.Fatalf("fixture %s: %v", fixture.Name, err)
		}
		add("fixture "+fixture.Name, doc)
	}
	for _, size := range realSizeDocuments {
		parse("real size "+size.name, realSizeMarkdown(size.bytes, size.seed))
	}
	for name, markdown := range map[string]string{"unreadable": unreadableRun, "no one spelling": noOneSpelling} {
		parse("a run: "+name, markdown)
	}
	add("generated", generatedDocument(t, 300_000))
	add("real size with anchors, NULs and line feeds", writtenRealSizeDoc(t, 150_000))
	return documents
}

func inlinePieces() []string {
	pieces := []string{
		"\ufeff", "\u00a0", "\u2028", "\u3000", "é", "ß", "漢字", "，", "𝔸", "😀", "\u0301", "\x80", "\xef", "\xef\xbb", "\xff\xfe", "\xe6\xbc", "\x80\x80\x80\x80\x80",
		"\r\n", "\n\n", "  ", "    ", "\t\t", " \n", "\n ", "\n    ", "\\\\", "\\*", "\\ ", "\\\n", "**", "***", "__", "~~", "``", "1.", "12)", "1. ", "- ", "+ ", "* ", "# ", "###### ",
		"#######", "> ", "---", "===", "***", "| a |", ":::", ":::note{a=\"b\"}", "::name", ":name{x}", "[x]", "[x] ", "[ ] ", "[]", "[a](b)", "[a]: b", "[^n]", "[^m]", "![", "](", "]:",
		"<b>", "</b>", "<!--", "-->", "<?x?>", "<https://x.test>", "<a@b.test>", "<a", "a < b", "&amp;", "&#9;", "&copy", "&;", "http:", "https://x.test/a_b*c~d", "HTTP://x.test", "www.", "www.x.test/~a~/b",
		"WWW.x.test", "a@b.test", "mailto:a@b.test", "a_b_c", "a*b*c", "a~b~c", "~a~", "*a*", "_a_",
	}
	for char := range byte(utf8.RuneSelf) {
		pieces = append(pieces, string(rune(char)))
	}
	return pieces
}

func inlinePlaces() map[string]func(text string) *Node {
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	block := func(typ string, core CoreAttrs, children ...*Node) *Node {
		return &Node{Type: typ, Attrs: Attrs{Core: core, BlockID: Some(typ)}, Children: children}
	}
	lineBreak := func(inline bool) *Node {
		return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(inline)}}}
	}
	strong, emphasis, strike, code := Mark{Type: "strong"}, Mark{Type: "emphasis"}, Mark{Type: "strike_through"}, Mark{Type: "inlineCode"}
	comment := writtenCommentMark("c1")
	definition := footnoteDefinition("n", paragraph("note"))
	inParagraph := func(inline ...*Node) *Node { return doc(block("paragraph", nil, inline...), definition) }
	return map[string]func(text string) *Node{
		"a paragraph":        func(text string) *Node { return inParagraph(typedText(text)) },
		"a commented text":   func(text string) *Node { return inParagraph(typedText(text, comment)) },
		"before strong text": func(text string) *Node { return inParagraph(typedText(text), typedText("b", strong)) },
		"behind strong text": func(text string) *Node { return inParagraph(typedText("b", strong), typedText(text)) },
		"strong text":        func(text string) *Node { return inParagraph(typedText("a"), typedText(text, strong), typedText("b")) },
		"emphasised text": func(text string) *Node {
			return inParagraph(typedText("(", strong), typedText(text, emphasis), typedText("b", strong))
		},
		"struck text": func(text string) *Node { return inParagraph(typedText(text, strike), typedText("b")) },
		"nested marks": func(text string) *Node {
			return inParagraph(typedText("a", strong), typedText(text, strong, emphasis), typedText("b", emphasis))
		},
		"beside code": func(text string) *Node {
			return inParagraph(typedText("a`b", code), typedText(text), typedText("c", code))
		},
		"a link's words": func(text string) *Node { return inParagraph(typedLink(text, "https://y.test"), typedText(text)) },
		"before a reference": func(text string) *Node {
			return inParagraph(typedText(text), block("footnote_reference", FootnoteAttrs{Label: Some("n")}))
		},
		"before an image": func(text string) *Node {
			return inParagraph(typedText(text), block("image", ImageAttrs{Src: Some("u"), Alt: Some("a"), Link: Some("v")}))
		},
		"behind a line break": func(text string) *Node { return inParagraph(typedText("a"), lineBreak(false), typedText(text)) },
		"before a line break": func(text string) *Node { return inParagraph(typedText(text), lineBreak(false), typedText("- a")) },
		"behind a soft break": func(text string) *Node { return inParagraph(typedText("a"), lineBreak(true), typedText(text)) },
		"a heading":           func(text string) *Node { return doc(block("heading", HeadingAttrs{Level: Some(2.0)}, typedText(text))) },
		"a heading with marks": func(text string) *Node {
			return doc(block("heading", HeadingAttrs{Level: Some(3.0)}, typedText("a"), typedText(text, strong), typedText(text)))
		},
		"a heading of lines": func(text string) *Node {
			return doc(block("heading", HeadingAttrs{Level: Some(1.0)}, typedText("a"), lineBreak(false), typedText(text)))
		},
		"a table cell": func(text string) *Node {
			return doc(writtenTable(typedText(text), typedText("b", strong), typedText(text)), definition)
		},
		"a list item": func(text string) *Node {
			return doc(bulletList(false, block("list_item", ListItemAttrs{Spread: Some(false)}, block("paragraph", nil, typedText(text)))), definition)
		},
		"a quote": func(text string) *Node {
			return doc(block("blockquote", nil, block("paragraph", nil, typedText(text)), block("paragraph", nil, typedText("a"), lineBreak(false), typedText(text))))
		},
		"a callout": func(text string) *Node {
			return doc(&Node{Type: "callout", Attrs: Attrs{BlockID: Some("c"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{block("paragraph", nil, typedText(text))}})
		},
		"a definition": func(text string) *Node {
			return doc(paragraph("x"), footnoteDefinition("n", block("paragraph", nil, typedText(text))))
		},
	}
}

//nolint:paralleltest // it replaces the process-wide inlineTextWriter.
func TestEachPieceInEachPlaceIsWrittenAsTheFrozenWriterWritesIt(t *testing.T) {
	documents := pieceDocuments()
	escaped := 0
	for _, written := range assertWrittenAsFrozen(t, documents) {
		if strings.Contains(written.markdown, `\`) || strings.Contains(written.markdown, "&#") {
			escaped++
		}
	}
	if len(documents) < 30_000 || escaped < len(documents)/4 {
		t.Fatalf("%d texts hold %d with an escape, want at least 30,000 and a quarter of them", len(documents), escaped)
	}
}

func pieceDocuments() []namedDocument {
	rows := map[string]func(piece string) string{
		"alone":     func(piece string) string { return piece },
		"opening":   func(piece string) string { return piece + "plain words" },
		"inside":    func(piece string) string { return "naïve words" + piece + "then more" },
		"closing":   func(piece string) string { return "plain words, café" + piece },
		"apart":     func(piece string) string { return "1 word " + piece + " word" },
		"twice":     func(piece string) string { return "a" + piece + "b " + piece + " c" + piece },
		"next line": func(piece string) string { return "a line\n" + piece + "plain words" },
	}
	var documents []namedDocument
	long := strings.Repeat("plain words, naïve café ", 2_000)
	for place, holding := range inlinePlaces() {
		for row, text := range rows {
			for _, piece := range inlinePieces() {
				documents = append(documents, namedDocument{name: fmt.Sprintf("%q %s in %s", piece, row, place), doc: holding(text(piece))})
			}
		}
		for _, piece := range []string{"", "*", "\n# ", "\x00", "\xff"} {
			documents = append(documents, namedDocument{name: fmt.Sprintf("long texts around %q in %s", piece, place), doc: holding(long + piece + long)})
		}
	}
	return documents
}

//nolint:paralleltest // it replaces the process-wide inlineTextWriter.
func TestDrawnRunsAreWrittenAsTheFrozenWriterWritesThem(t *testing.T) {
	respelled := 0
	for _, written := range assertWrittenAsFrozen(t, drawnDocuments(40_000, 77)) {
		if strings.Contains(written.markdown, "&#") {
			respelled++
		}
	}
	if respelled < 5_000 {
		t.Fatalf("the draws hold %d runs with a numeric reference, want at least 5,000", respelled)
	}
}

func drawnDocuments(count int, seed uint64) []namedDocument {
	random := rand.New(rand.NewPCG(7430, seed))
	pieces, places := inlinePieces(), inlinePlaces()
	var holdings []func(string) *Node
	for _, name := range []string{"a paragraph", "a heading", "a table cell", "a list item", "a quote"} {
		holdings = append(holdings, places[name])
	}
	marks := []Mark{
		{Type: "strong"}, {Type: "emphasis"}, {Type: "strike_through"}, {Type: "inlineCode"}, writtenCommentMark("c1"),
		{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://y.test"), Title: Null[string]()}}},
	}
	draw := func() string {
		var text strings.Builder
		for range 1 + random.IntN(5) {
			if random.IntN(3) > 0 {
				text.WriteString([]string{"a", "word", " ", "two words ", " é", ", ", "1"}[random.IntN(7)])
			}
			if random.IntN(3) > 0 {
				text.WriteString(pieces[random.IntN(len(pieces))])
			}
		}
		return text.String()
	}
	documents := make([]namedDocument, count)
	for index := range documents {
		inline := make([]*Node, 1+random.IntN(5))
		for at := range inline {
			inline[at] = typedText(draw())
			for _, mark := range marks {
				if random.IntN(6) == 0 {
					inline[at].Marks = append(inline[at].Marks, mark)
				}
			}
		}
		doc := holdings[random.IntN(len(holdings))]("text")
		Walk(doc, func(node *Node) bool {
			if len(node.Children) > 0 && node.Children[0].Type == "text" && node.Children[0].Text == "text" {
				node.Children = inline
				return false
			}
			return true
		})
		documents[index] = namedDocument{name: fmt.Sprintf("drawn run %d", index), doc: doc}
	}
	return documents
}
