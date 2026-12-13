package pmdoc

import (
	"cmp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// lineFeeds is text with its line endings read as reader reads them: each CR LF and each lone
// carriage return written as a line feed (LineFeeds), but in the body of each display formula
// reader reads, where every byte stays as written, carriage returns included. A CR inside a display
// formula's body is a byte of that formula, which every reader keeps, as the browser's reader keeps
// it; the line endings of the text outside formulas, the formula's fences and the containers'
// prefixes on its lines among them, are written as line feeds, as every reader of a document reads
// them.
//
// A display formula is a dollar fence wherever reader reads math, and a math-language code fence
// where it reads that fence as a formula rather than as code (keepMathCode). Its body is the bytes
// the parse takes its source from, so the formula read from the text this answers holds the source
// the parse reads from text's own bytes (ParseRendering): of a dollar fence, every line it holds,
// each with its line ending as written, of which the parse takes off the last line feed alone
// (parse.go's mathBlock); of a math fence, its text (fencedCodeTextPieces), which holds no last line
// ending, so that ending is written as a line feed, but for a CR LF after a carriage return the text
// ends in, which stays a CR LF for the parse to take off whole (fencedMathText). Which lines a formula
// holds, where it closes and which blocks hold it are read from the line-feed copy, so the text
// answered reads the blocks LineFeeds' copy reads: the parse ends each display formula's line at
// a lone carriage return too (lastLineColumns), and a math fence's text ends before its last line
// ending. readFrontmatter is whether the text's reader reads a closed front-matter block opening
// it (parseMarkdown), whose lines hold no formula. leading chooses whether a U+FEFF at the start is
// a byte order mark or content; the returned text keeps the mark in either case.
//
// A text with no carriage return is answered as it is, with no copy. One read in a grammar that
// reads no math, or holding neither a dollar fence nor a math fence that grammar reads as a formula,
// and one whose formulas hold no carriage return, is LineFeeds of it; only a text holding a dollar
// or math fence and a carriage return, in a grammar that reads math, is parsed once more to find its
// formulas (displayFormulaBodies). A parse that panics answers no text and ErrPanic (recoverPanic),
// as a parse of the text itself would: a text whose formulas this cannot find has no reading that
// keeps their bytes.
func (reader markdownReader) lineFeeds(text string, readFrontmatter bool, leading leadingMark) (lineFed string, err error) {
	if !strings.Contains(text, "\r") {
		return text, nil
	}
	normalized := lineEndings.Replace(text)
	if !reader.readsMathNow() {
		return normalized, nil
	}
	defer recoverPanic(&lineFed, &err, "reading a text's display formulas")
	bodies := reader.displayFormulaBodies(text, normalized, readFrontmatter, leading)
	if !slices.ContainsFunc(bodies, func(body textRange) bool { return strings.Contains(text[body.start:body.stop], "\r") }) {
		return normalized, nil
	}
	var written strings.Builder
	written.Grow(len(text))
	at := 0
	for _, body := range bodies {
		written.WriteString(LineFeeds(text[at:body.start]))
		written.WriteString(text[body.start:body.stop])
		at = body.stop
	}
	written.WriteString(LineFeeds(text[at:]))
	return written.String(), nil
}

// loneCRsAsLineFeeds is loneCRsAsLineFeeds of source, text's bytes, as reader's parse reads them
// (parseMarkdown), and reports whether it wrote a line feed there: each lone carriage return is
// written as a line feed in place, but in the body of each display formula reader reads, where
// every byte stays as written, as lineFeeds keeps it, since a CR there is a byte of the formula,
// which every reader keeps. Both are one byte, so every offset into source still stands where it
// stood. The bodies are found as lineFeeds finds them (displayFormulaBodies), and only where a lone
// carriage return was written and reader's grammar reads math. A parse that panics answers ErrPanic
// (recoverPanic), as a parse of the text itself would.
func (reader markdownReader) loneCRsAsLineFeeds(text string, source []byte, readFrontmatter bool, leading leadingMark) (wrote bool, err error) {
	if !loneCRsAsLineFeeds(source) {
		return false, nil
	}
	if !reader.readsMathNow() {
		return true, nil
	}
	defer recoverPanic(&wrote, &err, "reading a text's display formulas")
	bodies := reader.displayFormulaBodies(text, lineEndings.Replace(text), readFrontmatter, leading)
	if len(bodies) == 0 {
		return true, nil
	}
	for _, body := range bodies {
		copy(source[body.start:body.stop], text[body.start:body.stop])
	}
	return string(source) != text, nil
}

// readsMathNow reports whether reader reads a formula between dollars and a dollar fence as math
// on this build (mathReading).
func (reader markdownReader) readsMathNow() bool {
	return reader.math == mathOn || reader.math == mathAsCreated && createsMath()
}

// displayFormulaBodies is where the body of each display formula reader reads stands in text, as
// formulaBodies finds them in normalized, text's line-feed copy, read with math: none, with no
// parse, where normalized holds neither a dollar fence nor a math fence reader reads as a formula
// (keepMathCode).
func (reader markdownReader) displayFormulaBodies(text, normalized string, readFrontmatter bool, leading leadingMark) []textRange {
	fenceFormula := !reader.keepMathCode && mayHoldMathFence(normalized)
	if !fenceFormula && !strings.Contains(normalized, "$$") {
		return nil
	}
	return reader.withMath(true, reader.keepMathCode).formulaBodies(text, normalized, readFrontmatter, leading)
}

// formulaBodies is where the body of each display formula of normalized, text's line-feed copy,
// stands in text (lineFeeds), in order, ranges that touch joined: reader's parse of normalized as
// parseMarkdown reads it, U+0000 read as U+FFFD and front matter read where readFrontmatter says so,
// each range of that parse mapped back to text's bytes (storedOffsets). The parse is goldmark's tree
// alone (readSource), refusing nothing, spending the read-back's budget, and walked through its
// blocks only, which the nesting guard bounds.
func (reader markdownReader) formulaBodies(markdown, normalized string, readFrontmatter bool, leading leadingMark) []textRange {
	unmarked, mark := normalized, 0
	if leading == dropLeadingMark {
		unmarked, mark = text.WithoutLeadingMark(normalized)
	}
	source := []byte(nulAsReplacement(unmarked))
	rest, unclosed := 0, false
	if readFrontmatter {
		_, rest, unclosed = parseFrontmatterBlock(source)
		source = source[rest:]
	}
	pc, _ := reader.readContext(unclosed, readBackBudget(), 0)
	root := readSource(reader.md.Parser(), source, pc)
	offsets := markdownOffsets{mark: mark}
	if strings.IndexByte(unmarked, 0) >= 0 {
		offsets.nuls = replacementsIn(unmarked)
	}
	inText := storedOffsets(markdown, normalized, rest, offsets)
	var bodies []textRange
	add := func(start, stop int) {
		start, stop = inText(start), inText(stop)
		if last := len(bodies) - 1; last >= 0 && bodies[last].stop == start {
			bodies[last].stop = stop
		} else if start < stop {
			bodies = append(bodies, textRange{start, stop})
		}
	}
	var pieces []sourcePiece
	var walk func(parent ast.Node)
	walk = func(parent ast.Node) {
		for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
			switch block := child.(type) {
			case *mathBlock:
				if reader.cut && !block.closed {
					continue
				}
				lines := block.Lines()
				for index := range lines.Len() {
					line := lines.At(index)
					add(line.Start, line.Stop)
				}
			case *ast.FencedCodeBlock:
				if formula, _ := block.Attribute(mathFenceAttr); formula != true {
					continue
				}
				if _, closed := block.Attribute(fenceClosedAttr); reader.cut && !closed {
					continue
				}
				fencedCodeTextPieces(block, source, &pieces)
				for _, piece := range pieces {
					add(piece.at, piece.at+piece.to-piece.from)
				}
				if last := len(bodies) - 1; len(pieces) > 0 && last >= 0 {
					if stop := bodies[last].stop; markdown[stop-1] == '\r' && strings.HasPrefix(markdown[stop:], "\r\n") {
						bodies[last].stop += len("\r\n")
					}
				}
			default:
				if first := child.FirstChild(); first != nil && first.Type() == ast.TypeBlock {
					walk(child)
				}
			}
		}
	}
	walk(root)
	slices.SortFunc(bodies, func(a, b textRange) int { return cmp.Compare(a.start, b.start) })
	return bodies
}

// LineFeeds is text as g's display read reads its line endings (ReadForDisplay): LineFeeds of it,
// but in the body of each display formula the display reader reads in g, which keeps every byte as
// written (lineFeeds). A body a write stores as a reader is shown it - a comment's, a message's, an
// answer's - is stored so, so its display read gives each formula the source it was sent with. A
// read that panics is ErrPanic, which the write refuses as it refuses any other.
func (g DisplayGrammar) LineFeeds(text string) (string, error) {
	return g.reader().lineFeeds(text, true, dropLeadingMark)
}

// LoneCRLineFeeds is text as g's display read reads its lone carriage returns: LoneCRLineFeeds of
// it, each lone carriage return written as a line feed in place and each CR LF kept, but in the
// body of each display formula the display reader reads in g, which keeps every byte as written
// (markdownReader.loneCRsAsLineFeeds), as LineFeeds keeps it. The architecture importer stores a
// component's prose so: a note that holds no lone carriage return keeps the bytes and the digest
// it had, and the display read of what is stored gives each formula the source the note wrote. A
// text that holds no lone carriage return is answered as it is, with no copy. A read that panics
// is ErrPanic.
func (g DisplayGrammar) LoneCRLineFeeds(text string) (string, error) {
	if !HoldsALoneCR(text) {
		return text, nil
	}
	written := []byte(text)
	wrote, err := g.reader().loneCRsAsLineFeeds(text, written, true, dropLeadingMark)
	if err != nil {
		return "", err
	}
	if !wrote {
		return text, nil
	}
	return string(written), nil
}

// RenderingLineFeeds is markdown, a stored rendering, as ParseRendered reads its line endings in
// the grammar math names (a stored version's StampReadsMath): LineFeeds of it, but in the body of
// each dollar fence that grammar reads, which keeps every byte as written (lineFeeds). A
// base-grammar rendering, and one whose formulas hold no carriage return, is LineFeeds of it. A
// read that panics is ErrPanic, as a parse of the rendering that panics is.
func RenderingLineFeeds(markdown string, math bool) (string, error) {
	return blockReader.withMath(math, true).lineFeeds(markdown, true, dropLeadingMark)
}

// FragmentLineFeeds is markdown a caller writes into held - an edit's insert or replacement, an
// accepted suggestion - as the write reads its line endings (ParseFragmentHolding,
// ParseFragmentInto): LineFeeds of it, but in the body of each display formula that write reads,
// which keeps every byte as written (lineFeeds). Front matter is not read, since a fragment opens
// a document only where it lands at the document's start, and a formula read where front matter
// would stand keeps its bytes for the write's own parse, which reads its line endings again. A
// read that panics is ErrPanic, as the write's own parse that panics is.
func FragmentLineFeeds(markdown string, held *Node) (string, error) {
	return writeReader(nil, held).lineFeeds(markdown, false, keepLeadingMark)
}
