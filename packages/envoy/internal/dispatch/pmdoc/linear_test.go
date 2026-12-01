package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The larger sizes of the rows of this file (growsLinearly), each growthStep times the smaller for a
// counted row and growthScale² times for a timed one. A count moves with no load, so a counted
// row's size need only be large enough that work for each pair of units outweighs the rest at its
// smaller size, and it is kept under the wrap of a 32-bit coverage counter (countedFullMax). A
// timed row keeps the sizes its CPU time was held at before: a walk that is one scan of the
// standard library reads a byte many times faster than the parse around it, so it outweighs the
// parse only at a larger size.
const (
	// parseFullTarget is a counted parse's.
	parseFullTarget = countedFullMax
	// renderFullTarget is a counted render's.
	renderFullTarget = countedFullMax
	// timedParseTarget is a timed parse's: a mebibyte, the write-path limit (MaxDocumentBytes) the
	// parse reads back, since a caller's write of this much is refused for the elements it makes.
	timedParseTarget = 1 << 20
	// timedRenderTarget is a timed render's, smaller: rendering is not bound by MaxDocumentBytes.
	timedRenderTarget = 512 << 10
	// updateSeedTarget is TestUpdateIsLinearInTheBlockCount's seed of one-word paragraphs.
	updateSeedTarget = countedFullMax
	// updateShapeTarget is its other shapes'.
	updateShapeTarget = countedFullMax
)

// countedFullMax is the most bytes a counted row's call reads with nothing but its counts to hold
// it. A coverage counter is 32 bits wide (heavy_bodies_test.go's header), so a block run 2^32
// times or more reads as the remainder, which a growth bound may pass: a walk over every ordered
// pair of 65,536 bytes runs one block exactly 2^32 times and reads 0. Under 60 KiB such a walk runs
// it at most 61,440² times, under 2^32. A row counted at a larger size is held from a wrap by its
// CPU time too (countedWrapCPU).
const countedFullMax = 60 << 10

// alternatingBlocks are the two documents TestUpdateIsLinearInTheBlockCount replaces every other
// block of, growthStep times apart.
var alternatingBlocks = [2]int{512, 4_096}

// linearRow is one shape whose work must grow in proportion to its size (growsLinearly): its name,
// the larger size it is held at, the call no counter sees that its fault would repeat, if any, and
// its input. input builds the input of one size, which is not the code under test, and returns the
// call, which answers what it made, or an error that fails the row. A refusal the row expects is an
// answer, not an error.
//
// A row's work is counted (countedWork) unless its fault would repeat a call into code no counter
// is built into: a scan of the standard library (a bytes.IndexByte over the rest of a line is one
// statement), a regular expression, or goldmark's extension package (countedLeftOut). uncounted
// names that call, and such a row is held by its CPU time instead (timeGrowsLinearly), as
// heavy_bodies_test.go holds by CPU time what its counts do not see.
type linearRow struct {
	name      string
	full      int
	uncounted string
	input     func(size int) (call func() (string, error))
}

// Parse and Render do work linear in the text on the shapes that once cost them quadratic time:
// the work of each grows no faster than its size allows (growsLinearly) up to its full size
// (parseFullTarget/renderFullTarget, above).
//
// A write of a mebibyte of these is refused for the elements it makes (MaxDocumentElements), so
// the parse here is a read-back's, which counts none and reads all of it.
func TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, delimiterRows())
}

// delimiterRows are TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText's rows.
func delimiterRows() []linearRow {
	var rows []linearRow
	for _, shape := range []string{"a_", "a_b*", "a~b_"} {
		rows = append(rows, linearRow{fmt.Sprintf("parsing %q", shape), parseFullTarget / len(shape) * len(shape), "", func(size int) func() (string, error) {
			text := strings.Repeat(shape, size/len(shape))
			return func() (string, error) { return parsed(ParseRendering(text)) }
		}})
	}
	// A block shape: a list item whose typed block holds one list item per blank line. Reading a
	// blank line inside such a block as the item's walked the whole block once for each of them,
	// and the list again for each node of it, which is quadratic in a block of blank lines; the
	// reading is taken once over the document now (readSpreads). A write is
	// what reads it, so this one is counted through ParseForWrite. The unit is one item and 200
	// blank lines, so the items and the lines grow together and a mebibyte of them stays under
	// MaxDocumentElements: the write is accepted at every size here, and any refusal - of the
	// elements above all, which would stop the read before the cost - fails the case rather than
	// passing it.
	{
		open, closer := "- a\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n", "  :::\n"
		repeat := "  - p\n" + strings.Repeat("\n", 200)
		rows = append(rows, linearRow{"a typed block of spaced items in a list item", parseFullTarget / len(repeat) * len(repeat), "", func(size int) func() (string, error) {
			text := open + strings.Repeat(repeat, size/len(repeat)) + closer
			return func() (string, error) { return parsed(ParseForWrite(text, nil)) }
		}})
	}
	// A block shape of bare exits: a quoted typed block whose last line holds the quote's marker
	// alone, then the blank lines that make the cost show. Each such block ends where its content
	// did, which puts its exits into the stream before the events of the lines already read;
	// writing them in one by one moved the stream and walked every line's marks per block, so the
	// cost was the blocks times the lines, and the inserts are collected and written once now
	// (insertEvents, writeInserts). The unit is one block and 200 blank lines, so the blocks and
	// the lines grow together and a mebibyte of them stays under MaxDocumentElements: the write is
	// accepted at every size here, and any refusal - of the elements above all, which would stop
	// the read before the cost - fails the case rather than passing it. Moving the stream is a copy
	// no counter sees, so the count holds the walk of the marks alone: with insertEvents walking
	// every line's first mark, half of that walk, the count grew 26.9 times at 128 KiB, just past
	// the bound, and 35.2 times at four times parseFullTarget, 239 KiB, where the row is counted.
	// That is past countedFullMax, so the row's CPU time holds it from a counter's wrap.
	{
		repeat := "> :::callout{#c%d kind=\"note\" title=\"T\"}\n>\nb\n" + strings.Repeat("\n", 200)
		unit := len(fmt.Sprintf(repeat, 1000))
		rows = append(rows, linearRow{"quoted typed blocks ending on a bare line", 4 * parseFullTarget / unit * unit, "", func(size int) func() (string, error) {
			var text strings.Builder
			for index := range size / unit {
				fmt.Fprintf(&text, repeat, index)
			}
			body := text.String()
			return func() (string, error) { return parsed(ParseForWrite(body, nil)) }
		}})
	}
	// Two-part shapes: an opener half repeated, then a closer half repeated, so each closer looks
	// back past every run before it. goldmark's ProcessDelimiters walks a closer back over every
	// earlier run of either character, so `~~a ` then `a* ` and `*a ` then `a~ ` took 3.8-4.2 s at
	// 112 KB, and pairing `~` runs by length makes `~~a ` then `a~ ` and `~a ` then `a~~ ` the same
	// walk (dispatch://INFRA-534). The rule of three keeps every `*` of `a*a`, which can both open
	// and close, from every `**` before it, so a walk passed each of them: `**a ` then `a*a` took
	// 100 s at 437 KiB. Each is read as a rendering is and as a caller's write is; a write may be
	// refused for the elements it makes, and a shape nesting past maxInlineNesting for that, each
	// counted all the same.
	for _, shape := range []struct{ before, open, close, after string }{
		{"", "~~a ", "a~ ", ""},
		{"", "~a ", "a~~ ", ""},
		{"", "~~a ", "a* ", ""},
		{"", "*a ", "a~ ", ""},
		{"~a [", "~~a ", "a~ ", "](u)"},
		{"", "*~a", "~*", ""},
		{"", "**a ", "a*a", ""},
		{"", "a**a*a ", "a*a**a", ""},
	} {
		pair := len(shape.open) + len(shape.close)
		name := fmt.Sprintf("%s%s…%s…%s", shape.before, shape.open, shape.close, shape.after)
		for _, reader := range []struct {
			name  string
			parse func(string) (*Node, error)
		}{{"ParseRendering", ParseRendering}, {"Parse", Parse}} {
			rows = append(rows, linearRow{reader.name + " of " + name, parseFullTarget / pair * pair, "", func(size int) func() (string, error) {
				repeats := size / pair
				text := shape.before + strings.Repeat(shape.open, repeats) + strings.Repeat(shape.close, repeats) + shape.after
				return func() (string, error) {
					tree, err := reader.parse(text)
					if err != nil && refusedForItsMarks(err) {
						return "refused for its marks: " + err.Error(), nil
					}
					return parsed(tree, err)
				}
			}})
		}
	}
	for _, shape := range []struct{ text, uncounted string }{
		{"[a", rendererCloserScan}, {"a_b&", rendererCloserScan}, {"<a", rendererCloserScan}, {"[^a", rendererCloserScan},
	} {
		rows = append(rows, linearRow{fmt.Sprintf("rendering %q", shape.text), timedRenderTarget / len(shape.text) * len(shape.text), shape.uncounted, func(size int) func() (string, error) {
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat(shape.text, size/len(shape.text))}}}}}
			return func() (string, error) { return rendered(Render(tree)) }
		}})
	}
	return rows
}

// rendererCloserScan is the walk the renderer repeated from each opener of the text before
// LEGION-465: one strings.IndexByte over the rest of the text for the `]` or `>` that closes it,
// which its record of the closer it last found (forwardScan) now answers, and for the `;` that
// ends a character reference, whose name it now reads only as far as a name reaches. With that
// record answering none, each of `[a`, `<a` and `[^a` grew past growthBound at its first step.
const rendererCloserScan = "the renderer's strings.IndexByte for the closer over the rest of the text"

// refusedForItsMarks reports whether err refuses markdown for the inline marks it makes: more
// elements than a write may make, or marks nested past maxInlineNesting.
func refusedForItsMarks(err error) bool {
	nesting := nestingError{}
	return errors.Is(err, ErrTooManyElements) || errors.As(err, &nesting) && nesting.inline
}

// The shapes a sweep found after the ones above, each quadratic before LEGION-465 finished: a
// text of one delimiter character, whose every character was escaped by a scan of its whole run;
// many `[^` before one `]`, whose every label was case-folded to look it up among the footnote
// labels; a text of many line feeds, whose every line joined the rest of the text to ask whether
// only whitespace followed; and a run of `~` in a paragraph, which goldmark's strikethrough parser
// scanned again from every `~` in it. Before the fix 128 KiB of each text took 18-115 s to render
// and 32 KiB of `[^a` 7.7 s. Each shape's work grows no faster than its size allows
// (growsLinearly); the `[^a` labels' by their CPU time, since the renderer's scan for a label's
// `]` is one call (rendererCloserScan).
func TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, runRows())
}

// runRows are TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds's rows.
func runRows() []linearRow {
	paragraph := func(text string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
	}
	doc := func(blocks ...*Node) *Node {
		return &Node{Type: "doc", Children: blocks}
	}
	definition := func(label string) *Node {
		return &Node{Type: "footnote_definition", Attrs: Attrs{"label": label}, Children: []*Node{paragraph("x")}}
	}
	labels := func(size int) string {
		label := strings.Repeat("[^a", (size-1)/3) + "]"
		return label + strings.Repeat("x", size-len(label))
	}
	var rows []linearRow
	for _, test := range []struct {
		name      string
		uncounted string
		doc       func(int) *Node
	}{
		{"a run of *", "", func(size int) *Node { return doc(paragraph(strings.Repeat("*", size))) }},
		{"a run of _", "", func(size int) *Node { return doc(paragraph(strings.Repeat("_", size))) }},
		{"a run of ~", "", func(size int) *Node { return doc(paragraph(strings.Repeat("~", size))) }},
		{"[^a before one ] with no footnote", rendererCloserScan, func(size int) *Node { return doc(paragraph(labels(size))) }},
		{"[^a before one ] with a short label defined", rendererCloserScan, func(size int) *Node {
			return doc(paragraph(labels(size)), definition("a"))
		}},
		{"[^a before one ] with a long label defined", rendererCloserScan, func(size int) *Node {
			return doc(paragraph(labels(size)), definition(strings.Repeat("b", 1000)))
		}},
		{"line feeds", "", func(size int) *Node { return doc(paragraph(strings.Repeat("a\n", size/2))) }},
	} {
		full := renderFullTarget
		if test.uncounted != "" {
			full = timedRenderTarget
		}
		rows = append(rows, linearRow{"rendering " + test.name, full, test.uncounted, func(size int) func() (string, error) {
			document := test.doc(size)
			return func() (string, error) { return rendered(Render(document)) }
		}})
	}
	// A run after an escaped `~` may open or close, so its run is scanned rather than refused. A
	// write of a mebibyte of escapes is refused for the elements they make, so `a\~~` repeated is
	// read as a rendering is, which counts none and reads all of it.
	for _, test := range []struct {
		name     string
		markdown func(int) string
		parse    func(string) (*Node, error)
	}{
		{"a run of ~", func(size int) string { return "a" + strings.Repeat("~", size-1) }, Parse},
		{"\\~ and a run of ~", func(size int) string { return "\\~" + strings.Repeat("~", size-2) }, Parse},
		{"a\\~~ repeated", func(size int) string { return strings.Repeat("a\\~~", size/4) }, ParseRendering},
	} {
		rows = append(rows, linearRow{"parsing " + test.name, parseFullTarget, "", func(size int) func() (string, error) {
			markdown := test.markdown(size)
			return func() (string, error) { return parsed(test.parse(markdown)) }
		}})
	}
	return rows
}

// A table whose every row holds an escaped pipe in a code span parses in work linear in its size.
// goldmark's table transformer checked every code span's text against every escaped pipe in the
// document: on one machine at a load of about 300, 16 KiB of such rows parsed in 35 ms and 256 KiB
// in 6.8 s, and 1 MiB took 2 min 9 s. unescapeTablePipes, which replaced it, parsed 16 KiB in 19
// ms, 256 KiB in 0.6-0.8 s and 1 MiB in 2.0-2.4 s there. That walk is goldmark's, of its extension
// package (countedLeftOut), which no counter is built into, so the parse is held by its CPU time
// (timeGrowsLinearly). A caller's write of a table that size passes the element limit and is
// refused, so it is read as a rendering is, whose parse no element limit stops.
func TestParseIsLinearInATableOfEscapedPipes(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, tablePipeRows())
}

// tablePipeRows is TestParseIsLinearInATableOfEscapedPipes's row.
func tablePipeRows() []linearRow {
	const header, row = "| a |\n| --- |\n", "`\\|`\n"
	return []linearRow{{"parsing a table of `\\|` cells", timedParseTarget, "goldmark's table transformer, of its extension package, which checked every code span against every escaped pipe", func(size int) func() (string, error) {
		markdown := header + strings.Repeat(row, (size-len(header))/len(row))
		return func() (string, error) { return parsed(ParseRendering(markdown)) }
	}}}
}

// A document of many footnote references and many definitions parses in work linear in its size:
// one paragraph that refers to each definition, many paragraphs that each refer to a definition of
// their own, and references that match their definitions only up to case. goldmark's footnote
// reference parser walked its whole list of definitions for each reference: on one machine at a
// load of about 800, one paragraph of 16,000 references parsed in 1.1 s, 16 times the 65 ms of
// 4,000. footnoteReferenceParser finds each definition in a map built once for each parse. The
// walk it replaced is goldmark's, of its extension package (countedLeftOut), which no counter is
// built into, so each parse is held by its CPU time (timeGrowsLinearly).
func TestParseIsLinearInFootnoteReferences(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, footnoteRows())
}

// footnoteRows are TestParseIsLinearInFootnoteReferences's rows.
func footnoteRows() []linearRow {
	references := func(size int, each func(index int) (reference, definition string)) string {
		var markdown, definitions strings.Builder
		for index := 1; markdown.Len()+definitions.Len() < size; index++ {
			reference, definition := each(index)
			markdown.WriteString(reference)
			definitions.WriteString(definition)
		}
		return markdown.String() + "\n\n" + definitions.String()
	}
	var rows []linearRow
	for _, shape := range []struct {
		name string
		each func(index int) (reference, definition string)
	}{
		{"one paragraph that refers to each definition", func(index int) (string, string) {
			return fmt.Sprintf("x[^%d]", index), fmt.Sprintf("[^%d]: Note %[1]d.\n\n", index)
		}},
		{"many paragraphs that each refer to their own definition", func(index int) (string, string) {
			return fmt.Sprintf("Text %d[^%[1]d].\n\n", index), fmt.Sprintf("[^%d]: Note %[1]d.\n\n", index)
		}},
		{"references that match their definitions up to case", func(index int) (string, string) {
			return fmt.Sprintf("x[^N%d]", index), fmt.Sprintf("[^n%d]: Note %[1]d.\n\n", index)
		}},
	} {
		rows = append(rows, linearRow{"parsing " + shape.name, timedParseTarget, goldmarkFootnoteReferences, func(size int) func() (string, error) {
			markdown := references(size, shape.each)
			return func() (string, error) { return parsed(ParseRendering(markdown)) }
		}})
	}
	return rows
}

// goldmarkFootnoteReferences is the walk TestParseIsLinearInFootnoteReferences's rows were written
// against.
const goldmarkFootnoteReferences = "goldmark's footnote reference parser, of its extension package, which walked every definition for each reference"

// A bare URL or email is read and written in work linear in its line. A line can hold an address
// opening at every place the browser editor's engine starts one - after whitespace, any
// punctuation, an escape, a character reference or a letter outside ASCII, in the markdown its
// tokenizer reads and in the decoded text its transform reads - that the engine refuses only at
// its domain, its `@` or its previous character, so nothing a refused read scans may be scanned
// again from the next place. Each shape is one paragraph of one text node, which no element limit
// stops, read as a rendering is and written from that tree.
//
// A text `<` before each address that opens a comment, a processing instruction, a declaration, a
// CDATA section or a tag the run's markdown closes only at its end is asked whether that markdown
// reads as raw HTML there (rawHTMLScan), which reads to the closer at the run's end, and past the
// next `<` in a quoted attribute value. Each such `<` is then escaped, so the readers, which search
// from each `<` they read as one for its closer, read none of them.
//
// A paragraph that reads back in no spelling is written in every spelling runSpellings lists for
// it, and unreadableRun calls for every family of them. The plain text after it is in each writing,
// and each distinct writing is read back once (TestRenderReadsEachWritingBackUnderAReaderOnce). It
// is counted up to renderFullTarget, as TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText
// counts a render.
func TestBareURLShapesParseAndRenderLinearly(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, bareURLRows())
}

// bareURLRows are TestBareURLShapesParseAndRenderLinearly's rows.
func bareURLRows() []linearRow {
	var rows []linearRow
	for _, shape := range []string{
		"_www.a", "-www.x_", `(https://-a.b\`, ".www.a&", ".www", "www.", `www\.`, `www\.a `, "HTTP://a ", ` "'https://-a.b`, `(""www.a_`, ` ".www.a`,
		";https://-a.b", "x;www.a_", `\*https://-a`, "&amp;https://-a.", "éhttps://-a.", `http\://-a.`, `www\.a_`, `x"www.a_`, ";;", `\*`, ";a_a@", "é+a@b-", `www\.a@`,
	} {
		rows = append(rows, readsAndWritesLinearly("", shape, "", parseFullTarget, ""))
	}
	for _, shape := range []struct{ opener, closer string }{
		{"&lt;!-- a@b.cc ", "-->"}, {"&lt;?x;https://a.bc/ ", "?>"}, {"&lt;!X a@b.cc ", ">"}, {"&lt;![CDATA[ a@b.cc ", "]]>"},
		{`&lt;a b="x;a@b.cc `, `">`}, {`&lt;a b='&lt;a c="x;a@b.cc `, `'>`},
	} {
		rows = append(rows, readsAndWritesLinearly("", shape.opener, shape.closer, timedParseTarget, writerHTMLScan))
	}
	return append(rows, readsAndWritesLinearly(unreadableRun, "lorem ipsum ", "", renderFullTarget, ""))
}

// writerHTMLScan is what the writer would repeat from each text `<` of a run that opens raw HTML,
// were its record of its own asks (rawHTMLScan.ends) to answer none: goldmark's parseUntil, one
// bytes.Index for the closer over the rest of the run, or openTagPattern, a regular expression,
// read past each `<` inside a quoted attribute value. The rows of the bare addresses are counted:
// their reads are loops of linkify.go and autolink_transform.go, and with the line's domain read
// again from each trigger (literalDomains) the row of `_www.a` executed 52.8 times the statements
// at 128 KiB that it executed at 16 KiB.
const writerHTMLScan = "the writer's rawHTMLScan: goldmark's parseUntil, a bytes.Index over the rest of the run, or openTagPattern, a regular expression"

// A paragraph of declarations no `>` closes is read and written in work linear in its size. A
// declaration opens at `<!` and any ASCII letter (opensDeclaration) and ends at the first `>`
// after it, over as many lines of its block as that takes, so an opener with no `>` after it
// walked to the block's end and kept nothing: every later opener in the paragraph walked the same
// bytes again. A mebibyte of `p ` and `<!a` repeated took 9.97 s to Parse and 19.38 s to
// ParseForWrite, and `<!A` 19.24 s and 37.02 s, since goldmark's own raw HTML parser, which opens
// a declaration after an uppercase letter, walked each of them again after this package's parser
// gave up; `x <!a` on each line, where a walk crosses every later line of the paragraph, grew
// about fourfold per doubling, 6.88 s at 64 KiB and 27.60 s at 128 KiB. The block's record of the
// offset from which it holds no `>` (unclosedRawHTML) now answers every later opener without a
// walk, and the one parser that reads every kind of inline raw HTML (inlineRawHTMLParser, which
// wraps goldmark's own) walks a declaration once rather than twice: the same reads take 0.21 s,
// 0.67 s, 0.20 s, 0.51 s, 0.05 s and 0.13 s.
//
// So is a paragraph of the three other kinds of inline raw HTML that end at a closer of their own
// - a comment at `-->`, a processing instruction at `?>`, a CDATA section at `]]>` - whose walk
// is goldmark's, inside the wrapped parser, and which goldmark has walked from every opener to
// the block's end since it had a raw HTML parser. Before the record a mebibyte of `p ` and
// `<!--` repeated took 24.97 s to Parse and 50.17 s to ParseForWrite, `<?` 46.31 s and 93.65 s,
// and `<![CDATA[`, whose parse the element limit refuses past, 1.61 s and 1.66 s. The record
// holds one offset per kind, and the wrapper records for those three what the wrapped parser's
// own walk answered, so the same reads take 0.23 s and 0.55 s, 0.22 s and 0.62 s, and 0.15 s
// and 0.11 s.
//
// Each shape is one paragraph, read as a rendering is and written from that tree, at the size
// TestBareURLShapesParseAndRenderLinearly reads its own shapes at. All but the CDATA sections are
// one text node, which no element limit stops; each `[` of those is a link opener of its own, so
// a caller's write of a mebibyte of them is refused for the elements they make, which the
// read-back counts none of.
func TestUnclosedRawHTMLShapesParseAndRenderLinearly(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, unclosedRawHTMLRows())
}

// unclosedRawHTMLRows are TestUnclosedRawHTMLShapesParseAndRenderLinearly's rows.
func unclosedRawHTMLRows() []linearRow {
	var rows []linearRow
	for _, form := range []struct{ head, shape, uncounted string }{
		{"p ", "<!a", declarationScan}, {"p ", "<!A", declarationScan}, {"", "x <!a\n", ""},
		{"p ", "<!--", closerScan}, {"p ", "<?", closerScan}, {"p ", "<![CDATA[", closerScan},
	} {
		full := parseFullTarget
		if form.uncounted != "" {
			full = timedParseTarget
		}
		rows = append(rows, readsAndWritesLinearly(form.head, form.shape, "", full, form.uncounted))
	}
	return rows
}

// A cut fragment of many `<!--` that no `-->` closes is balanced (balanceCutMarkdown), and its tags
// read (headlineTags), in time linear in its length. A comment runs to the first `-->` past its
// `<!--`, and the reader searches for that `-->` once over any byte: where a search finds none, a
// search from a later `<!--` reads nothing (headlineTagReader). Each `<!--` below opens no tag, and
// each `*` pairs with the next, so the text holds no tag and the balancer keeps every byte of it.
// The search is one call into the standard library, which no counter sees, so the rows are held by
// their CPU time (linearRow.uncounted).
func TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, unclosedCommentCutRows())
}

// commentCloserScan is the call the rows of unclosedCommentCutRows would repeat from each `<!--`
// were a failed search for a comment's end not remembered (headlineTagReader).
const commentCloserScan = "headlineTagReader's strings.Index for the `-->` that ends a comment, over the rest of the text"

// unclosedCommentCutRows are TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments's
// rows.
func unclosedCommentCutRows() []linearRow {
	const shape = "<!--*"
	var rows []linearRow
	for _, reader := range []struct {
		name string
		read func(text string) bool
	}{
		{"balanceCutMarkdown", func(text string) bool { balanced, _ := balanceCutMarkdown(text); return balanced == text }},
		{"headlineTags", func(text string) bool { return len(headlineTags(text)) == 0 }},
	} {
		rows = append(rows, linearRow{fmt.Sprintf("%s of %q", reader.name, shape), timedParseTarget, commentCloserScan, func(size int) func() (string, error) {
			// An even count of them, so that every `*` has another to pair with.
			text := strings.Repeat(shape, size/len(shape)/2*2)
			return func() (string, error) {
				if !reader.read(text) {
					return "", fmt.Errorf("%s of %d bytes of %q read a tag or took a byte out", reader.name, size, shape)
				}
				return "no tag, every byte kept", nil
			}
		}})
	}
	return rows
}

// A search hit's snippet is answered in work linear in its source, up to the most characters a
// source holds (searchSnippetWindow), on the shapes of searchSnippetCostRows: a source of many
// lines whose cut draws code, and a cut of many code spans the balancer takes leftovers from
// between. SearchSnippet reads a hit three times at most, each read one display parse of a text no
// longer than the source (TestASearchSnippetReadsAHitThreeTimesAtMost), and the rest of its work
// is walks of the source, so its work grows with the source alone. The rows are counted
// (countedWork): the display parse is goldmark's, which the counted build counts, and the calls
// into the standard library and its regular expressions are made once a hit, not once a line.
// Each row is held at its shape's size (searchSnippetCostRow.full).
func TestSearchSnippetIsLinearInItsSource(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, searchSnippetRows())
}

// searchSnippetWindow is the most characters of a body a search hit's source holds: api/search.go
// hands ts_headline the 4000 characters around the query's first term, and SearchSnippet is given
// the text ts_headline read.
const searchSnippetWindow = 4_000

// searchSnippetRows are TestSearchSnippetIsLinearInItsSource's rows, one for each shape of
// searchSnippetCostRows, its size a count of the source's characters.
func searchSnippetRows() []linearRow {
	var rows []linearRow
	for _, shape := range searchSnippetCostRows() {
		rows = append(rows, linearRow{"SearchSnippet of " + shape.name, shape.full, "", func(size int) func() (string, error) {
			headline, source := shape.build(size)
			return func() (string, error) {
				snippet := SearchSnippet(headline, source, snippetStart, snippetStop)
				if !strings.Contains(snippet, snippetStart+"zqai"+snippetStop) {
					return "", fmt.Errorf("the snippet %q of a source of %d characters marks no zqai", snippet, size)
				}
				return fmt.Sprintf("a snippet of %d bytes", len(snippet)), nil
			}
		}})
	}
	return rows
}

// searchSnippetCostRow is a shape of a search hit: its name, the display reads SearchSnippet makes
// of it, the size its row of TestSearchSnippetIsLinearInItsSource is held at, and the hit with a
// source of size characters, its headline the window ts_headline answers for zqai there with
// headlineOptions.
type searchSnippetCostRow struct {
	name  string
	reads int
	full  int
	build func(size int) (headline, source string)
}

// searchSnippetCostRows are hits whose cut draws code. In the first a comment runs over blank-line
// paragraphs to the line of the match, so the source is one block of HTML that draws no code, the
// cut draws the code span `y`, and the run of blocks that holds the cut is the whole source. In the
// next three a block of HTML ends in a line that text.CodeRanges reads as a fence's opening line,
// so it reads the cut as prose, where the display read opens a fenced code block under the block of
// HTML and holds the cut's code span in it: 1,491 characters of a source of 3,941 stand above the
// match, in lines of `c`, `€` or `😀`, and the rest below it, in lines of `m`, `€` or `😀`. In the
// last the cut is one token of code spans with a `_` after each, which opens nothing the cut
// closes, so the balancer takes every `_` out and the answer draws every code span: each byte it
// draws as code is checked against the ranges the balancer took out, which grow with the spans,
// so a check that read every range taken out for each span it read would read pairs of them
// (drawsCodeOutside). Each is read twice, the answer and the source. Each is held at the window,
// but the last at four windows: such pairs are a few statements each, about two thirds of the work
// at one window, where that check grew the work 20.1 times for 8 times the characters, under the
// bound of growsLinearly, and 33.8 times at four windows, past it.
func searchSnippetCostRows() []searchSnippetCostRow {
	const words = " end one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
		"fifteen sixteen seventeen eighteen nineteen twenty"
	rows := []searchSnippetCostRow{{
		name:  "a comment over blank-line paragraphs",
		reads: 2,
		full:  searchSnippetWindow,
		build: func(size int) (string, string) {
			head, tail := "<!-- note\n", "--> zqai `y`"+words
			return snippetStart + "zqai" + snippetStop + " `y`" + words,
				head + strings.Repeat("w\n\n", (size-len(head)-len(tail))/3) + tail
		},
	}}
	var match strings.Builder
	match.WriteString("`y-z` zqai")
	for index := range 21 {
		fmt.Fprintf(&match, " w%d", index)
	}
	for _, lines := range [][2]string{{"c", "m"}, {"€", "€"}, {"😀", "😀"}} {
		rows = append(rows, searchSnippetCostRow{
			name:  fmt.Sprintf("a fenced code block under a block of HTML, in lines of %q", lines[0]),
			reads: 2,
			full:  searchSnippetWindow,
			build: func(size int) (string, string) {
				head, line, tail := "<!-- a note\n\n```--> closes it\n\n```\n\n", match.String()+"\n\n", "\n```"
				// Each line above is three characters and each below two, split as the 1,455 and
				// 2,360 characters of the source of 3,941.
				room := size - len(head) - len(line) - len(tail)
				above := room * 1_455 / 3_815 / 3
				below := (room - 3*above) / 2
				source := head + strings.Repeat(lines[0]+"\n\n", above) + line + strings.Repeat(lines[1]+"\n", below) + tail
				return strings.Replace(match.String(), "zqai", snippetStart+"zqai"+snippetStop, 1), source
			},
		})
	}
	var before strings.Builder
	before.WriteString("Before")
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&before, " w%d", index)
	}
	rows = append(rows, searchSnippetCostRow{
		name:  "a token of code spans with a leftover after each",
		reads: 2,
		full:  4 * searchSnippetWindow,
		build: func(size int) (string, string) {
			head, tail := before.String()+" ", "zqai After."
			return snippetStart + "zqai" + snippetStop, head + strings.Repeat("`a`_b", (size-len(head)-len(tail))/5) + tail
		},
	})
	return rows
}

// The calls the rows of TestUnclosedRawHTMLShapesParseAndRenderLinearly would repeat from each
// opener of a line were its record (unclosedRawHTML) to answer none: the walk of a declaration
// (parseDeclaration) and of a comment, a processing instruction and a CDATA section (goldmark's
// parseUntil) each search the rest of a line for their closer in one call. The walk of
// `x <!a\n` crosses every later line of its paragraph, one counted turn of its loop each, so its
// row is counted: with the record answering none it executed 61 times the statements at 128 KiB
// that it executed at 16 KiB, where each one-line row executed 8.0 times.
const (
	declarationScan = "parseDeclaration's bytes.IndexByte for `>` over the rest of the line"
	closerScan      = "goldmark's parseUntil, a bytes.Index for the closer over the rest of the line"
)

// readsAndWritesLinearly is the row of a paragraph of head, then shape repeated to a size of full
// and then tail, read as a rendering is and written from that tree. uncounted is as linearRow's.
func readsAndWritesLinearly(head, shape, tail string, full int, uncounted string) linearRow {
	what := head + shape + tail
	return linearRow{fmt.Sprintf("reading and writing %q", what), full, uncounted, func(size int) func() (string, error) {
		markdown := head + strings.Repeat(shape, (size-len(head))/len(shape)) + tail + "._\n"
		return func() (string, error) {
			doc, err := ParseRendering(markdown)
			if err != nil {
				return "", fmt.Errorf("parse: %w", err)
			}
			written, err := Render(doc)
			if err != nil {
				return "", fmt.Errorf("render: %w", err)
			}
			return fmt.Sprintf("%d nodes, %d bytes written", treeNodes(doc), len(written)), nil
		}
	}}
}

// Writing a tree of many blocks into a document takes work linear in its blocks when the blocks it
// adds or replaces stand together (LEGION-465). Update inserted the children a fragment gains one
// index at a time, and ygo's fragment insert walks the fragment's children to the index it is given
// - an element no document holds yet copies the children it has buffered instead - so n blocks
// took about n²/2 steps. On one machine at a load of 140 to 200, seeding 16,384 one-word
// paragraphs took 2.1 s of CPU and 65,536 took 36 s, a quote of 21,844 rules 4.3 s, and replacing
// a quote of 21,844 empty headings with a quote of as many rules 11 s through the upload route.
// Nothing in Update bounds the blocks: a rebuild from the latest version writes a stored rendering
// whole, whatever it weighs. The work of each write grows less than linearSlack times as fast as
// its blocks from a growthStep-th of them to all of them (growsLinearly), and each write goes into
// a document of its own, built and seeded before the count starts.
//
// Replaced blocks that stand apart are not linear. ygo's Delete and Insert walk the fragment from
// its start to the index each is given (crdt/yxml.go leftChildAt, deleteChildRange, in the pinned
// sjawhar/ygo v1.55.1-sami.2), and a replaced block between two kept ones is a run of its own, so a
// document whose every other block changes type costs a walk per replaced block, as it did before
// runs were batched. That shape is held to ygo's own walks instead: the statements Update executes
// are no more than alternatingAllowance times those of a Delete and an Insert at each replaced
// index on the same document, and the bytes it allocates grow less than linearSlack times as fast
// as its blocks (countGrowthVerdict). On one machine at a load of 105 to 121, back to back, it took
// 134 ms and 5.83 s of CPU at 4,096 and 16,384 blocks (2.1 and 1.6 times ygo's walks), the Update
// before sjawhar/legion#1892 112 ms and 5.65 s (1.6 and 1.6 times); the write that typed its batch
// from the live fragment's children, walking the whole fragment once more per replaced block, took
// 936 ms at 4,096 (12.7 times). Counted, Update executes 1.0 to 1.2 times the statements of ygo's
// walks, and 1.4 to 1.5 times them with that walk put back, since a walk executes few statements
// for each child; the slice of every child it allocates for each replaced block grows its bytes
// with the square of the blocks too.
func TestUpdateIsLinearInTheBlockCount(t *testing.T) {
	t.Parallel()
	growEachLinearly(t, updateRows())
	t.Run("replacing every other block", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		var allocated [2]uint64
		for index, blocks := range alternatingBlocks {
			walked := countedWork(t, dir, alternatingWalksRow, blocks).steps
			update := countedWork(t, dir, alternatingUpdateRow, blocks)
			allocated[index] = update.bytes
			ratio := float64(update.steps) / float64(walked)
			if walked == 0 || ratio > alternatingAllowance {
				t.Errorf("replacing every other block of %d executed %d statements, %.2f times the %d that ygo's own Delete and Insert at those indexes execute (at most %.2f)",
					blocks, update.steps, ratio, walked, alternatingAllowance)
				continue
			}
			t.Logf("replacing every other block of %d: %d statements, %.2f times ygo's walks (%d, at most %.2f)", blocks, update.steps, ratio, walked, alternatingAllowance)
		}
		growth := alternatingBlocks[1] / alternatingBlocks[0]
		ratio := float64(allocated[1]) / float64(allocated[0])
		if allocated[0] == 0 || ratio > float64(linearSlack*growth) {
			t.Errorf("replacing every other block of %d allocated %d bytes, %.1f times the %d it allocated for %d: the blocks grew %d times, and work linear in them may grow %d times at most",
				alternatingBlocks[1], allocated[1], ratio, allocated[0], alternatingBlocks[0], growth, linearSlack*growth)
			return
		}
		t.Logf("replacing every other block: %d bytes allocated for %d, %d for %d, %.1f times for %d times the blocks (at most %d)",
			allocated[0], alternatingBlocks[0], allocated[1], alternatingBlocks[1], ratio, growth, linearSlack*growth)
	})
}

// updateRows are TestUpdateIsLinearInTheBlockCount's growth rows.
func updateRows() []linearRow {
	var rows []linearRow
	for _, test := range []struct {
		name, from, to string
		target         int
	}{
		{"seeding paragraphs", "", "a\n\n", updateSeedTarget},
		{"seeding a quote of rules", "", "> ***\n", updateShapeTarget},
		{"replacing headings with paragraphs", "#\n", "a\n\n", updateShapeTarget},
		{"replacing a quote of headings with a quote of rules", "> #\n", "> ***\n", updateShapeTarget},
	} {
		rows = append(rows, linearRow{test.name, test.target / len(test.to) * len(test.to), "", func(size int) func() (string, error) {
			blocks := size / len(test.to)
			want, err := ParseRendering(strings.Repeat(test.to, blocks))
			if err != nil {
				return failedInput(err)
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment("prosemirror")
			if test.from != "" {
				seed, err := ParseRendering(strings.Repeat(test.from, blocks))
				if err == nil {
					err = updateDocument(doc, fragment, seed)
				}
				if err != nil {
					return failedInput(err)
				}
			}
			return writesAndReadsBack(doc, fragment, want)
		}})
	}
	return rows
}

// alternatingUpdateRow and alternatingWalksRow are the two writes TestUpdateIsLinearInTheBlockCount
// compares where every other block is replaced, each of a document of headings and paragraphs in
// turn, the size being its blocks: Update writing a tree of as many paragraphs, and ygo's own
// Delete and Insert at each index Update replaces. Every heading is a run of its own, between two
// paragraphs Update keeps.
var (
	alternatingUpdateRow = linearRow{"replacing every other block: Update", 0, "", func(blocks int) func() (string, error) {
		doc, fragment, err := alternatingDocument(blocks)
		if err != nil {
			return failedInput(err)
		}
		want, err := ParseRendering(strings.Repeat("a\n\n", blocks))
		if err != nil {
			return failedInput(err)
		}
		return writesAndReadsBack(doc, fragment, want)
	}}
	alternatingWalksRow = linearRow{"replacing every other block: ygo's walks", 0, "", func(blocks int) func() (string, error) {
		doc, fragment, err := alternatingDocument(blocks)
		if err != nil {
			return failedInput(err)
		}
		return func() (string, error) {
			doc.Transact(func(txn *crdt.Transaction) {
				for index := 0; index < blocks; index += 2 {
					fragment.Delete(txn, index, 1)
					fragment.InsertElement(txn, index, crdt.NewYXmlElement("paragraph"))
				}
			})
			return fmt.Sprintf("replaced %d blocks", (blocks+1)/2), nil
		}
	}}
)

// alternatingDocument is a document of blocks blocks, headings and paragraphs in turn.
func alternatingDocument(blocks int) (*crdt.Doc, *crdt.YXmlFragment, error) {
	seed, err := ParseRendering(strings.Repeat("#\n\na\n\n", blocks/2))
	if err != nil {
		return nil, nil, err
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	return doc, fragment, updateDocument(doc, fragment, seed)
}

// writesAndReadsBack is the call that writes want into fragment of doc and answers the blocks it
// wrote, once the document reads back as want, so each counted write of want writes it. Only this
// build reads it back (checksItsWrites): in the counted build that read would be counted as the
// write's work.
func writesAndReadsBack(doc *crdt.Doc, fragment *crdt.YXmlFragment, want *Node) func() (string, error) {
	return func() (string, error) {
		if err := updateDocument(doc, fragment, want); err != nil {
			return "", err
		}
		if checksItsWrites {
			if got, err := Read(fragment); err != nil || !got.Equal(want) {
				return "", fmt.Errorf("%d blocks read back otherwise (%v)", len(want.Children), err)
			}
		}
		return fmt.Sprintf("wrote %d blocks", len(want.Children)), nil
	}
}

// failedInput is the call of a row whose input could not be built: it fails the row.
func failedInput(err error) func() (string, error) {
	return func() (string, error) { return "", fmt.Errorf("building the input: %w", err) }
}

// alternatingAllowance is how many times the statements of ygo's own index walks replacing every
// other block Update's may be (TestUpdateIsLinearInTheBlockCount). Update's work beside the walks
// - building each block and comparing the trees - grows linearly while the walks grow
// quadratically, so the ratio falls as the document grows: 1.0 to 1.2 at the sizes the test counts,
// and 1.4 to 1.5 with the walk of the live fragment once more per replaced block put back. A count
// moves with no load, so the allowance sits between the two.
const alternatingAllowance = 1.25

// writeUpdate writes tree into fragment in one transaction of doc.
func writeUpdate(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
	t.Helper()
	if err := updateDocument(doc, fragment, tree); err != nil {
		t.Fatalf("update: %v", err)
	}
}

// updateDocument is writeUpdate for a row's call, which answers its error rather than failing a
// test.
func updateDocument(doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) })
}

// parsed is a parse's answer: the nodes of its tree.
func parsed(tree *Node, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d nodes", treeNodes(tree)), nil
}

// rendered is a render's answer: the bytes it wrote.
func rendered(markdown string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d bytes written", len(markdown)), nil
}

// treeNodes is how many nodes tree holds, itself among them.
func treeNodes(tree *Node) int {
	nodes := 1
	for _, child := range tree.Children {
		nodes += treeNodes(child)
	}
	return nodes
}

// growEachLinearly holds each of rows to growsLinearly, each beside the others: a row's counts and
// its CPU time are each taken in a process of its own (countedChild, timedChild), which nothing in
// this one moves.
func growEachLinearly(t *testing.T, rows []linearRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			growsLinearly(t, row)
		})
	}
}

// growsLinearly holds row's work to growth linear in its size. A counted row's work is counted at
// a growthStep-th of its full size and at the full size, once each, since a count is the work
// itself and needs no sample (countedWork), and t fails where the statements or the bytes
// allocated grew more than linearSlack times as fast as the size (workGrowsLinearly): work in
// proportion to the input grows about growthStep times, and work for each pair of units about
// growthStep² times, past the bound once it is about two fifths of the rest at the smaller size. A
// row whose walk no counter sees (linearRow.uncounted) is held by its CPU time instead
// (timedChild).
func growsLinearly(t *testing.T, row linearRow) {
	t.Helper()
	if row.uncounted != "" {
		timedChild(t, row)
		return
	}
	dir := t.TempDir()
	sizes := []int{row.full / growthStep, row.full}
	workGrowsLinearly(t, row.name, sizes, linearSlack, func(size int) callWork {
		return countedWork(t, dir, row, size)
	})
}

// countedWork is the work of row's call at size: the statements it executes in the counted build
// (countedChild, heavy_bodies_test.go) and the bytes it allocates there, which no counter changes.
// The counted build runs twice, once to build the input alone and once to build it and make the
// call, and the call's statements are the second run's less the first's, so neither the start of
// the binary nor the building of the input, which may parse and write, is counted as the call's.
// The call runs here first and must answer what the counted build's answers, so a counter that
// changed what a package reads fails the row rather than counting another path. dir holds the
// counted runs' coverage profiles.
func countedWork(t *testing.T, dir string, row linearRow, size int) callWork {
	t.Helper()
	answer, err := row.input(size)()
	if err != nil {
		t.Fatalf("%s at %s: %v", row.name, sizeText(size), err)
	}
	run := func(mode string) (out string, statements uint64) {
		key := fmt.Sprintf("%s %d %q", mode, size, row.name)
		return countedChild(t, dir, "TestLinearRowHelper", linearRowEnv+"="+key, linearRowRan+key+": ")
	}
	_, built := run(linearBuilt)
	out, total := run(linearCall)
	answered := fmt.Sprintf("%s%s %d %q: %s; ", linearRowRan, linearCall, size, row.name, answer)
	at := strings.Index(out, answered)
	if at < 0 {
		t.Fatalf("the counted build answered %s at %s otherwise than this build, %q: a counter changed what it reads, so its count is of another path:\n%s", row.name, sizeText(size), answer, out)
	}
	var bytes uint64
	var nanoseconds int64
	if _, err := fmt.Sscanf(out[at+len(answered):], "%d bytes allocated; %d ns of CPU", &bytes, &nanoseconds); err != nil {
		t.Fatalf("the counted build's answer for %s at %s names no bytes allocated and CPU time (%v):\n%s", row.name, sizeText(size), err, out)
	}
	if took := time.Duration(nanoseconds); size > countedFullMax {
		if took >= countedWrapCPU {
			t.Fatalf("%s at %s took %v of CPU in the counted build, enough to run one block 2^32 times, past which its coverage counter wraps and its count of %d statements says nothing (countedWrapCPU, %v)",
				row.name, sizeText(size), took, total-min(built, total), countedWrapCPU)
		}
		t.Logf("%s at %s took %v of CPU in the counted build, under the %v a counter's wrap takes at least (countedWrapCPU)", row.name, sizeText(size), took, countedWrapCPU)
	}
	if total < built {
		t.Fatalf("%s at %s: the run that made the call executed %d statements, fewer than the %d of the run that only built its input", row.name, sizeText(size), total, built)
	}
	return callWork{steps: total - built, bytes: bytes, characters: size}
}

// countedWrapCPU is the CPU time a counted call past countedFullMax may take. Running one block
// 2^32 times takes 2^32 cycles at least, each run adding one to the same counter after the last:
// 0.7 s at 6 GHz. A call that takes this long may have wrapped a counter, so its count is refused.
// The CPU time is the call's thread's (cputest.OnThread), which a load on the machine only raises,
// so a call that stays under it wrapped nothing. The one row counted past countedFullMax, quoted
// typed blocks ending on a bare line, takes 62 to 82 ms of it at its full size.
const countedWrapCPU = 500 * time.Millisecond

// timedChild holds row to timeGrowsLinearly in a run of this test binary of its own, with one
// processor for the program (GOMAXPROCS 1). The CPU time is the thread clock's (cputest.Growth),
// which counts the row's own goroutine alone, and in a process of its own no other row's
// allocation starts a collection whose assists that goroutine would pay. t fails, with what the
// run wrote, where the run failed.
func timedChild(t *testing.T, row linearRow) {
	t.Helper()
	key := fmt.Sprintf("%s %d %q", linearTimed, row.full, row.name)
	child := exec.Command(os.Args[0], "-test.run", "^TestLinearRowHelper$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), linearRowEnv+"="+key, "GOMAXPROCS=1")
	out, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(out), linearRowRan+key) {
		t.Fatalf("%s, held by its CPU time since its walk would be %s (%v):\n%s", row.name, row.uncounted, err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); strings.Contains(line, " times, ") {
			t.Log(line)
		}
	}
}

// timeGrowsLinearly requires row's CPU time at each size to grow less than growthBound times over
// its time at a growthScale-th of it (cputest.Growth), first from full/growthScale² to
// full/growthScale, then from there to full, and stops at the first step whose time grows past the
// bound, failing there. Time for each pair of units grows about growthScale² times at either step,
// so a walk that takes minutes at full size fails at the first step, in seconds, and the full size
// is not timed. The time is the CPU time, user and system, of the thread the call runs on, not
// wall time: a wait for a core is not in it, nor the collector's work on another thread. The
// smaller size of a step runs growthScale times in one window and the larger once in another, so
// that the two windows last about as long and a load of the machine that comes and goes reaches
// both alike. Each run is of an input built for it, before its window opens.
func timeGrowsLinearly(t *testing.T, row linearRow) {
	t.Helper()
	input := func(size int) func() func() {
		return func() func() {
			call := row.input(size)
			return func() {
				if _, err := call(); err != nil {
					t.Fatalf("%s at %s: %v", row.name, sizeText(size), err)
				}
			}
		}
	}
	for _, large := range []int{row.full / growthScale, row.full} {
		small := large / growthScale
		growth, smallWork, largeWork := cputest.Growth(growthSamples, growthScale, input(small), input(large))
		if growth >= growthBound {
			untimed := ""
			if large < row.full {
				untimed = fmt.Sprintf("; %s, the full size, is not timed", sizeText(row.full))
			}
			t.Errorf("%s: the CPU time grew %.1f times, from %v for %d runs of %s to %v for one run of %s, want less than %d times%s",
				row.name, growth, smallWork, growthScale, sizeText(small), largeWork, sizeText(large), growthBound, untimed)
			return
		}
		t.Logf("%s: %s %d times %v, %s once %v: %.1f times, at most %d", row.name, sizeText(small), growthScale, smallWork, sizeText(large), largeWork, growth, growthBound)
	}
}

// growthScale is how many times the larger size of each step of a timed row is the smaller, and
// growthBound how many times its CPU time may grow over that step (timeGrowsLinearly): time in
// proportion to the input grows about growthScale times, and time for each pair of units about
// growthScale² (256) times, so a walk for each pair breaks the bound once it is about a sixth of
// the time at the smaller size.
const (
	growthScale = 16
	growthBound = 48
)

// growthSamples is how many times cputest.Growth times each window of a timed row, the two sizes in
// turn, keeping the least time of each: a load on the runner only adds to a window's time, so a
// spike that lands on the larger size raises the ratio only if it lands on all growthSamples of its
// windows. At three, a loaded envoy-go leg grew linear rows past growthBound: `p <?` 49.3 times in
// run 46526770984 (job 142237115093), where it grew 16 to 20 times in 40 runs on a development
// machine, half of them beside four cache thrashers and four memory writers on its CPUs.
const growthSamples = 5

const (
	// linearRowEnv hands TestLinearRowHelper what to do (linearBuilt, linearCall or linearTimed),
	// the size of the input it builds, and the row's name, quoted.
	linearRowEnv = "PMDOC_LINEAR_ROW"
	// linearRowRan begins the line TestLinearRowHelper logs once it has run: what it was handed,
	// then the call's answer and the bytes it allocated for linearCall.
	linearRowRan = "linear row ran: "
	// linearBuilt builds the row's input alone, linearCall builds it and makes the call once, both
	// in the counted build, and linearTimed holds the row to timeGrowsLinearly in this one.
	linearBuilt = "built"
	linearCall  = "call"
	linearTimed = "timed"
)

// checksItsWrites is whether a row's call reads its write back (writesAndReadsBack): in this
// build, and not in the counted build's run of a call (TestLinearRowHelper).
var checksItsWrites = os.Getenv(linearRowEnv) == ""

// TestLinearRowHelper is the run of a linear row in a process of its own, as linearRowEnv hands it:
// it builds the row's input at its size, and for linearCall makes the call once and logs what it
// answered with the bytes it allocated (runtime.MemStats.TotalAlloc between a reading before the
// call and one after it, this process running nothing else), and for linearTimed holds the row to
// timeGrowsLinearly. It then logs linearRowRan with what it was handed.
func TestLinearRowHelper(t *testing.T) {
	t.Parallel()
	text := os.Getenv(linearRowEnv)
	if text == "" {
		t.Skip("the child process a linear row is counted or timed in")
	}
	var mode, name string
	var size int
	if _, err := fmt.Sscanf(text, "%s %d %q", &mode, &size, &name); err != nil {
		t.Fatalf("%q is not what to do, a size and a quoted row name: %v", text, err)
	}
	var row linearRow
	for _, each := range allLinearRows() {
		if each.name == name {
			row = each
		}
	}
	if row.input == nil {
		t.Fatalf("no linear row is named %q", name)
	}
	switch mode {
	case linearBuilt:
		row.input(size)
		t.Logf("%s%s: built", linearRowRan, text)
	case linearCall:
		call := row.input(size)
		runtime.GC()
		var before, after runtime.MemStats
		var answer string
		var err error
		runtime.ReadMemStats(&before)
		took := cputest.OnThread(func() { answer, err = call() })
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("%s at %s: %v", name, sizeText(size), err)
		}
		t.Logf("%s%s: %s; %d bytes allocated; %d ns of CPU", linearRowRan, text, answer, after.TotalAlloc-before.TotalAlloc, took.Nanoseconds())
	case linearTimed:
		// The process times one row and nothing else, so the collector stays stopped for it, up to
		// windowMemoryLimit: cputest.Growth collects before each window, and a collection inside
		// one would charge the row's goroutine assists that depend on when it lands and on how
		// much of a core the collector's own workers get on a loaded runner, not on the row's
		// work.
		defer debug.SetGCPercent(debug.SetGCPercent(-1))
		defer debug.SetMemoryLimit(debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), windowMemoryLimit)))
		row.full = size
		timeGrowsLinearly(t, row)
		t.Logf("%s%s: timed", linearRowRan, text)
	default:
		t.Fatalf("%q: no such thing to do as %q", text, mode)
	}
}

// allLinearRows is every row of this file, which TestLinearRowHelper finds a row among by its name.
func allLinearRows() []linearRow {
	var rows []linearRow
	for _, group := range [][]linearRow{
		delimiterRows(), runRows(), tablePipeRows(), footnoteRows(), bareURLRows(), unclosedRawHTMLRows(), updateRows(), unclosedCommentCutRows(), searchSnippetRows(),
		{alternatingUpdateRow, alternatingWalksRow},
	} {
		rows = append(rows, group...)
	}
	return rows
}

// processCPUTime is this process's total CPU time, user and system, since it started
// (cputest.Process), not wall time: it leaves out the time the process waits for a core, though
// another process's load still slows its own CPU time through shared caches and clock frequency.
// Every test that measures a call through it is serial (it does not call t.Parallel), and go test
// starts a run's parallel tests only once every serial test of that run has ended, so ordinarily
// at most one measured call runs at a time and nothing else runs beside it. leakedCallGuard
// (below) is what keeps that true even once a call has missed its own deadline and gone on running
// in the background. Every measured call reads it through timedWindow or cpuOf
// (heavy_bodies_test.go).
func processCPUTime() time.Duration { return cputest.Process() }

// cpuTimeOf is the CPU time one run of an operation takes, for a test that holds one run to a
// budget of CPU time rather than to a growth (heavyBodyCPUBudget). prepare builds one run's input,
// untimed, and returns the run, as the small and large of cputest.Growth do. cputest.Measure picks
// how many runs one timed window holds, so the clock resolves the window, and divides by them;
// every run's input is built before its window opens (timedWindow), since the input is not the
// code under test.
func cpuTimeOf(prepare func() (run func())) (time.Duration, error) {
	return cputest.Measure(func(count int) (time.Duration, error) {
		runs := make([]func(), count)
		for i := range runs {
			runs[i] = prepare()
		}
		return timedWindow(func() {
			for _, run := range runs {
				run()
			}
		})
	})
}

// timedWindow is the CPU time this process spends running op, with the garbage collector settled
// before op starts and stopped while it runs, so the time is op's own work alone.
//
// A collection inside the window adds CPU time that depends on when it lands rather than on op.
// Whether one lands depends on the heap goal the untimed setup and the tests before it leave
// behind, so a small size's write can run with no collection at all while a full-size write runs
// one or two. A collection's own CPU time varies several times over between cycles, since its
// idle mark workers run on every processor the single-threaded write leaves idle and
// processCPUTime counts them. Either way the full size's time grows against the small size's
// without the work growing.
//
// Stopping the collector hides nothing a regression would show: work that grows quadratically
// does so on op's own goroutine, and allocation that grows quadratically still pays inside the
// window for the fresh memory it touches. The heap may grow to windowMemoryLimit while the
// collector is stopped, so a regression that allocates without bound is collected rather than
// killing the process; a window that reaches the limit comes back with an error naming its
// collections, since that collection would put its noise back into the time.
//
// timedWindow reports through no *testing.T. It runs inside the goroutine runWithDeadline starts,
// which a call that misses its deadline leaves running past its test's end, and testing panics the
// whole binary on a Fail from such a goroutine; the caller waiting on runWithDeadline reports the
// error on its test's own goroutine (timedWithDeadline). A call that misses its deadline may also
// never return to restore the collector, so runWithDeadline restores it as well.
func timedWindow(op func()) (time.Duration, error) {
	runtime.GC()
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	limit := min(debug.SetMemoryLimit(-1), windowMemoryLimit)
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(limit))
	cycles := gcCycles()
	before := processCPUTime()
	op()
	took := processCPUTime() - before
	if collected := gcCycles() - cycles; collected != 0 {
		return took, fmt.Errorf("%d collections ran inside a timed window, which grew the heap to the %d MiB memory limit; their CPU time is in its %s", collected, limit>>20, took.Round(time.Millisecond))
	}
	return took, nil
}

// windowMemoryLimit is the most memory timedWindow lets a window grow the heap to with the
// collector stopped, unless the process already runs under a lower limit. A window times the parse
// of one body that a test holds to a budget (heavyBodyCPUBudget), or of many runs of a smaller one
// that hold about 50 of the clock's steps of work (cputest.Measure), around a second's even at
// gVisor's 10 ms step.
const windowMemoryLimit = 3 << 30

// gcCycles is how many collections this process has completed.
func gcCycles() uint64 {
	sample := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

// collectorSettings is GOGC and the memory limit as they stand, read without changing either.
func collectorSettings() (percent int, limit int64) {
	sample := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(sample)
	return int(int64(sample[0].Value.Uint64())), debug.SetMemoryLimit(-1)
}

// leaking counts how many of each what (timedWithDeadline's label) are currently
// running past their own deadline - a count, not a single flag, so two concurrently leaking calls
// sharing one label cannot be mistaken for one clearing when either returns. Go cannot cancel a
// goroutine mid-computation, so this is the only way a later call can tell that measuring right
// now would share processCPUTime's process-wide counter with CPU a still-running earlier call
// keeps spending. runWithDeadline adds to it the instant a deadline misses and removes from it
// only once that call's own goroutine finally returns; leakedCallGuard reads it.
var leaking struct {
	mu   sync.Mutex
	what map[string]int
}

// leakedCallGuard reports what, if anything, is still running past its own deadline - the message
// timedWithDeadline fails a new call with before ever starting it, naming the call still leaking
// CPU into this process's RUSAGE_SELF rather than inventing a ratio out of a measurement that
// shared it. heavy_bodies_test.go's workOf refuses to count a call's bytes the same way, since the
// heap's allocations are the whole process's too. A pure function (no *testing.T) so a unit test
// can assert it directly: see TestLeakedCallBlocksTheNextMeasurement.
func leakedCallGuard(what string) string {
	leaking.mu.Lock()
	defer leaking.mu.Unlock()
	if len(leaking.what) == 0 {
		return ""
	}
	labels := make([]string, 0, len(leaking.what))
	for label, count := range leaking.what {
		if count > 1 {
			label = fmt.Sprintf("%s (x%d)", label, count)
		}
		labels = append(labels, label)
	}
	sort.Strings(labels) // a fixed order, not map iteration's, so the message is reproducible
	return fmt.Sprintf("%s: refusing to measure while %s is still running past its own deadline (this process's CPU time and the heap's allocations are the whole process's, so measuring now would attribute that call's ongoing work to this one)", what, strings.Join(labels, ", "))
}

// runWithDeadline runs op, labelled what, in its own goroutine and reports whether it returned
// within deadline. Go cannot cancel a goroutine mid-computation, so an op that does not return in
// time is left running - registered under what in leaking until it eventually returns and
// deregisters itself, so leakedCallGuard can refuse a later call that would otherwise share its
// ongoing CPU - rather than stopped; the point of the deadline is only to stop waiting for it and
// report that promptly, not to free its resources. A deregistration goroutine is spawned only on
// a deadline miss, and only then: on a call that truly never returns, it stays parked on result's
// receive, at no CPU cost, for as long as the test binary runs. cleared, non-nil only on a
// deadline miss, closes the instant that goroutine deregisters op's own entry - the signal
// waitForLeakToClear waits on, rather than polling. err is op's own, a timed window's verdict
// (timedWindow), handed back only with an op that returned in time: a late op's is dropped with it,
// since no test waits for it any more. It hands back the collector's settings as it found them on
// either return, since an op stopped inside timedWindow that misses its deadline would
// otherwise leave the collector stopped for every later test in the binary.
func runWithDeadline(what string, deadline time.Duration, op func() (time.Duration, error)) (took time.Duration, onTime bool, cleared <-chan struct{}, err error) {
	percent, limit := collectorSettings()
	defer debug.SetMemoryLimit(limit)
	defer debug.SetGCPercent(percent)
	type outcome struct {
		took time.Duration
		err  error
	}
	result := make(chan outcome, 1)
	go func() {
		took, err := op()
		result <- outcome{took, err}
	}()
	select {
	case got := <-result:
		return got.took, true, nil, got.err
	case <-time.After(deadline):
		leaking.mu.Lock()
		if leaking.what == nil {
			leaking.what = make(map[string]int)
		}
		leaking.what[what]++
		leaking.mu.Unlock()
		done := make(chan struct{})
		go func() {
			<-result
			leaking.mu.Lock()
			leaking.what[what]--
			if leaking.what[what] == 0 {
				delete(leaking.what, what)
			}
			leaking.mu.Unlock()
			close(done)
		}()
		return 0, false, done, nil
	}
}

// timedWithDeadline refuses to run op, naming whatever is still leaking (leakedCallGuard), then
// runs it under runWithDeadline and fails t, naming what and deadline, if it did not return in
// time, and reports op's error, naming what, if it did. Both are reported here, on t's own
// goroutine, never from inside op, which can outlive t.
func timedWithDeadline(t *testing.T, what string, deadline time.Duration, op func() (time.Duration, error)) time.Duration {
	t.Helper()
	if msg := leakedCallGuard(what); msg != "" {
		t.Fatal(msg)
	}
	took, onTime, _, err := runWithDeadline(what, deadline, op)
	if !onTime {
		t.Fatalf("%s did not return within %s", what, deadline)
	}
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
	return took
}

// TestRunWithDeadlineReportsAHangPromptly proves runWithDeadline's own guarantee directly: a
// synthetic op that blocks far longer than its deadline is reported late (onTime=false) promptly -
// close to the deadline itself, not close to how long op actually blocks - the property
// timedWithDeadline relies on to fail fast and name its call instead of waiting out go test's own
// default timeout with none attached.
func TestRunWithDeadlineReportsAHangPromptly(t *testing.T) {
	const deadline = 20 * time.Millisecond
	release := make(chan struct{})
	started := time.Now()
	_, onTime, cleared, _ := runWithDeadline("synthetic prompt hang", deadline, func() (time.Duration, error) {
		<-release // blocked until this test has its verdict, however the scheduler runs it
		return 0, nil
	})
	if elapsed := time.Since(started); elapsed > 10*deadline {
		t.Errorf("runWithDeadline took %s to report a hang against a %s deadline, want close to immediate", elapsed, deadline)
	}
	if onTime {
		t.Error("runWithDeadline reported onTime=true for an op still blocked past its deadline")
	}
	close(release)
	waitForLeakToClear(t, cleared)
}

// TestLeakedCallBlocksTheNextMeasurement proves leakedCallGuard directly: once a synthetic op has
// missed its own deadline and is still running, a second, otherwise-healthy call through
// timedWithDeadline refuses to start - naming the first call - rather than silently sharing its
// still-accruing CPU (processCPUTime is this whole process's, not per-goroutine). The op is held
// until the guard has answered, so it is still running when asked, however late the test runs.
func TestLeakedCallBlocksTheNextMeasurement(t *testing.T) {
	const deadline = 20 * time.Millisecond
	release := make(chan struct{})
	_, onTime, cleared, _ := runWithDeadline("synthetic leaked hang", deadline, func() (time.Duration, error) {
		<-release
		return 0, nil
	})
	if onTime {
		close(release)
		t.Fatal("runWithDeadline reported onTime=true for an op still blocked past its deadline")
	}
	if msg := leakedCallGuard("a second call"); msg == "" {
		t.Error("leakedCallGuard let a second call measure while the first was still registered as leaked, want it refused")
	} else {
		t.Logf("leakedCallGuard correctly refused: %s", msg)
	}
	close(release)
	waitForLeakToClear(t, cleared)
}

// TestAMissedDeadlineLeavesTheCollectorAsItWas proves runWithDeadline hands back the collector as
// it found it when a call misses its deadline inside timedWindow, where the collector is
// stopped: the call may never return to restore it, and a collector left stopped would hold every
// later test in this binary to the window's memory limit with no collection below it.
func TestAMissedDeadlineLeavesTheCollectorAsItWas(t *testing.T) {
	percent, limit := collectorSettings()
	stopped, release := make(chan struct{}), make(chan struct{})
	runtime.GC() // so the window's own collection takes no part of the deadline
	_, onTime, cleared, _ := runWithDeadline("synthetic hang inside a timed window", time.Second, func() (time.Duration, error) {
		return timedWindow(func() {
			close(stopped)
			<-release
		})
	})
	if onTime {
		close(release)
		t.Fatal("runWithDeadline reported onTime=true for an op still blocked past its deadline")
	}
	select {
	case <-stopped:
	default:
		close(release)
		waitForLeakToClear(t, cleared)
		t.Fatal("the op had not stopped the collector by its deadline, so this test proves nothing")
	}
	gotPercent, gotLimit := collectorSettings()
	if gotPercent != percent || gotLimit != limit {
		t.Errorf("after a missed deadline the collector reads GOGC %d and a %d-byte memory limit, want %d and %d as before the call", gotPercent, gotLimit, percent, limit)
	}
	close(release)
	waitForLeakToClear(t, cleared)
}

// TestALateCallFinishingAfterItsTestDoesNotPanic proves a timed call that misses its deadline and
// returns only after its test has ended, with a collection in its window, reports nothing through
// that test: testing panics the whole binary on a Fail from a goroutine whose test has completed,
// which would turn one missed deadline into a crash of every test in pmdoc. The call runs in a
// child process so that crash, if it happens, is this test's failure rather than the binary's; the
// child's own verdict is the missed deadline, reported on its test's goroutine.
func TestALateCallFinishingAfterItsTestDoesNotPanic(t *testing.T) {
	t.Parallel()
	child := exec.Command(os.Args[0], "-test.run", "^TestALateCallFinishingAfterItsTestDoesNotPanicHelper$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), lateCallHelperEnv+"=1")
	output, _ := child.CombinedOutput() // the helper fails by design: its call misses its deadline
	if strings.Contains(string(output), "panic:") {
		t.Fatalf("a call that finished after its test had ended crashed the test binary:\n%s", output)
	}
	if !strings.Contains(string(output), lateCallWhat+" did not return within") || !strings.Contains(string(output), lateCallFinished) {
		t.Fatalf("the child process did not report the missed deadline and then outlive the late call:\n%s", output)
	}
}

const (
	// lateCallHelperEnv names the child process TestALateCallFinishingAfterItsTestDoesNotPanic
	// starts.
	lateCallHelperEnv = "PMDOC_LATE_CALL_HELPER"
	// lateCallWhat labels the child's call.
	lateCallWhat = "synthetic call finishing after its test"
	// lateCallFinished is what the child logs once the late call has returned.
	lateCallFinished = "the late call returned after its test had ended"
)

// TestALateCallFinishingAfterItsTestDoesNotPanicHelper is that child process: a subtest whose call
// misses its deadline through timedWithDeadline, as heavyBodyCPUBudget's measurement does, then the
// call's release once the subtest has ended, a collection inside its window, and a wait until it
// has returned.
func TestALateCallFinishingAfterItsTestDoesNotPanicHelper(t *testing.T) {
	if os.Getenv(lateCallHelperEnv) == "" {
		t.Skip("the child process of TestALateCallFinishingAfterItsTestDoesNotPanic")
	}
	stopped, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	runtime.GC() // so the window's own collection takes no part of the deadline
	t.Run("a call that misses its deadline", func(t *testing.T) {
		timedWithDeadline(t, lateCallWhat, time.Second, func() (time.Duration, error) {
			defer close(finished)
			return timedWindow(func() {
				close(stopped)
				<-release
				runtime.GC() // a collection inside the window, once its test has ended
			})
		})
	})
	select {
	case <-stopped:
	default:
		t.Fatal("the op had not opened its window by its deadline, so this test proves nothing")
	}
	close(release)
	select {
	case <-finished:
		t.Log(lateCallFinished)
	case <-time.After(10 * time.Second):
		t.Fatal("the late call never returned")
	}
}

// waitForLeakToClear blocks until cleared closes or fails t: the deregistration goroutine
// runWithDeadline spawned on a deadline miss closes cleared the instant it has removed its own
// entry from leaking, so a later test in this same binary never starts measuring while this
// test's own synthetic leak is still registered. 10s (packages/envoy/internal/cistore/burst_test.go's
// waitAll uses the same bound for the same kind of wait) is far more than the handoff needs; past
// it, something is wrong.
func waitForLeakToClear(t *testing.T, cleared <-chan struct{}) {
	t.Helper()
	select {
	case <-cleared:
	case <-time.After(10 * time.Second):
		t.Fatal("a synthetic leaked call never deregistered")
	}
}

// perCallReportMargin is what perCallDeadline leaves of the test binary's own deadline, so a
// measured call that hangs fails by name (timedWithDeadline) while go test's own timeout is still
// some way off.
const perCallReportMargin = 60 * time.Second

// perCallHangCap bounds a measured call when the run has no deadline to read (-timeout 0): a
// hang still has to be reported, and half an hour is far past any healthy call at these sizes.
const perCallHangCap = 30 * time.Minute

// perCallDeadline bounds a call that timedWithDeadline measures: what the test binary's own
// deadline leaves after perCallReportMargin (testwait.Remaining), capped at perCallHangCap. It is
// read from the deadline rather than fixed because each measured call is a CPU-time measurement
// (cpuTimeOf, cputest.Measure) that repeats its operation until a window reaches the measurement's
// resolution, so the wall time it takes is the CPU it needs multiplied by whatever contention the
// runner is under; a fixed wall-clock bound over a CPU-time budget fails healthy calls on a
// loaded shared runner, which is what this file's own history records. For scale: a healthy
// '<a b="x;a@b.cc ">' call at the 1 MiB tag shape, measured under -race in a two-CPU gVisor pod on
// 2026-11-03, took 50.26s - 84% of the 60s bound this replaced, which is why the bound had to go
// rather than be raised. A run whose deadline leaves no more than the margin fails once, by name,
// saying whether the -timeout was too short or the tests before used it up.
func perCallDeadline(t *testing.T) time.Duration {
	t.Helper()
	return min(perCallHangCap, testwait.Remaining(t, perCallReportMargin))
}

// sizeText is size, a count of bytes, in KiB or MiB.
func sizeText(size int) string {
	if size >= 1<<20 && size%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", size>>20)
	}
	return fmt.Sprintf("%d KiB", size>>10)
}
