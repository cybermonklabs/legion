package pmdoc

import (
	"bytes"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// opensDeclaration reports whether line, read from its own `<`, opens an inline HTML declaration
// as CommonMark 0.31 and the browser editor's engine (micromark's html-text) read one: `<!` and an
// ASCII letter. goldmark's raw HTML parser opens one only after an uppercase letter
// (parser/raw_html.go:41 at v1.8.6), so `p <!a> q` was text to the reader where the engine reads
// the html node `<!a>` between two texts, and `p <!A> q` raw HTML to both. `<!>`, `<!1>` and
// `<! a>` open none for either.
//
// This is the rule's one definition, read from a string or from bytes as its caller holds the
// line: rawHTMLCloser asks it of a line the inline reader (inlineRawHTMLParser) or the writer's
// scan (rawHTMLScan) is at a `<` of, the reader asks it for a block (declarationBlockParser), and
// the writer asks it for the HTML block the engine opens at a `<` a line begins with
// (htmlBlockStart), so the three cannot drift.
func opensDeclaration[T string | []byte](line T) bool {
	return len(line) > 2 && line[0] == '<' && line[1] == '!' && isASCIILetter(line[2])
}

const (
	htmlComment = iota
	htmlInstruction
	htmlDeclaration
	htmlCDATA
	htmlCloserKinds
)

const htmlNoCloser = -1

func rawHTMLCloser(line []byte) int {
	switch {
	case bytes.HasPrefix(line, []byte("<!--")):
		return htmlComment
	case bytes.HasPrefix(line, []byte("<?")):
		return htmlInstruction
	case opensDeclaration(line):
		return htmlDeclaration
	case bytes.HasPrefix(line, []byte("<![CDATA[")):
		return htmlCDATA
	}
	return htmlNoCloser
}

// inlineRawHTMLParser is the package's inline raw HTML parser: goldmark's own, wrapped and asked
// for every kind but an inline HTML declaration (opensDeclaration) and a processing instruction,
// which it reads itself (parseToCloser) as one ast.RawHTML, the node every other inline raw HTML
// is read as, whose segments are the lines it spans, so the element counter and the weigher charge
// it as the raw HTML it is (elementWeight) and parse reads its value with segmentsText, the line
// endings between those lines kept: the engine reads `p <!a\nb> q` as one html node whose value
// holds the newline.
//
// Every reader configuration swaps it in for goldmark's own parser where that parser stands, by
// its type (inlineParsers), rather than asking a parser of its own at a `<` before it, so every
// kind of inline raw HTML a reader reads is read by this one parser; the writer's scan asks it too
// (rawHTMLParser) for every kind but an open tag, which it matches against openTagPattern.
// goldmark's own reads a declaration opening at an uppercase letter by that same walk, to
// the first `>` over as many lines of the block as it takes (parseUntil over closeDecl,
// parser/raw_html.go:101-120 at v1.8.6), so `<!A` is read as it was read before, and `<!a`, which
// that parser declines, as the engine reads it.
//
// Everything else a `<` opens is the wrapped parser's, which is asked for it: a comment (`<!--`),
// a CDATA section (`<![CDATA[`), an open or closing tag, and `<!` before anything that is no ASCII
// letter. An open tag it declines is read against openTagPattern too (parseOpenTag), so a tag
// whose unquoted attribute value holds a control character is raw HTML here as to the engine.
//
// A construct of a kind that ends at a closer of its own (rawHTMLCloser) is read by walking the
// lines of its block to that closer, so one whose block holds no such closer is text, as it is to
// the engine, or, for `<?>`, the instruction atom (instructionAtom), and the walk that learns so
// reaches the block's end. The block's record of where it holds no closer of each kind
// (unclosedRawHTML) answers every later opener of that kind in that block without walking again,
// so each block is walked to its end at most once per kind, however many openers of it the block
// holds: that is the invariant linear_test.go holds the reader and the writer to.
type inlineRawHTMLParser struct{ parser.InlineParser }

func (p inlineRawHTMLParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	line, _ := block.PeekLine()
	kind := rawHTMLCloser(line)
	if kind == htmlNoCloser {
		// A tag is read by a pattern anchored at this `<` which reads past another only inside a
		// quoted attribute value, and everything else by nothing at all, so neither walk crosses
		// the block and neither is worth a record. A tag goldmark declines is one openTagPattern
		// reads only where it holds a control character (tagControls), so that pattern is asked
		// only in a parse whose source holds one.
		html := p.InlineParser.Parse(parent, block, pc)
		if html == nil && len(line) > 1 && isASCIILetter(line[1]) && sourceHoldsTagControl(pc, block) {
			html = parseOpenTag(block)
		}
		return html
	}
	if kind == htmlInstruction && instructionAtomAt(line, true) {
		return readInstructionAtom(block)
	}
	_, segment := block.Position()
	record := unclosedRawHTMLOf(pc, parent)
	if record.holdsNoCloser(kind, segment.Start) {
		return unclosedRead(kind, line, block)
	}
	record.walked.Reader = block
	html := p.parseWalk(parent, &record.walked, pc, kind)
	record.walked.Reader = nil
	if html == nil {
		// Each walk, this parser's over a declaration or an instruction and the wrapped parser's
		// over a comment or a CDATA section, takes each line of the block whole from this opener
		// until one holds the kind's closer, so it gives up only where the block holds no such
		// closer from this offset on, and this is the first offset the block holds none of this
		// kind from: every later opener of the kind is refused above without walking again.
		record.noCloserFrom(kind, segment.Start)
		return unclosedRead(kind, line, block)
	}
	return html
}

// parseWalk passes closer searches through the counted reader. Tags and other openers without
// their own closer keep the original reader because they do not need a walk to the block's end.
func (p inlineRawHTMLParser) parseWalk(parent ast.Node, walked *walkedLines, pc parser.Context, kind int) ast.Node {
	switch kind {
	case htmlDeclaration:
		return parseToCloser(walked, ">")
	case htmlInstruction:
		return parseToCloser(walked, "?>")
	case htmlNoCloser:
		return p.InlineParser.Parse(parent, walked.Reader, pc)
	default:
		return p.InlineParser.Parse(parent, walked, pc)
	}
}

// instructionAtom is the one processing instruction both readers read where CommonMark 0.31 reads
// none, or reads more: the three bytes `<?>`, right before an empty link (`[]()`), or where the
// block holds no `?>` after them. goldmark's own parser read every `<?>` as a whole instruction
// (parseToCloser says why), so the html node `<?>` is a tree stored documents hold and older
// builds write as `<?>`; the browser editor's engine reads the atom by the same rule
// (packages/proof-editor's micromark-core-commonmark patch, html-text's instruction). Anywhere
// else `<?>` opens an instruction that runs to the next `?>`, as CommonMark has it, so each writer
// writes the empty link right after an html node of value `<?>` that its block writes a `?>`
// after (separateInstructionAtoms in the Go renderer).
const instructionAtom = "<?>"

// instructionAtomAt reports whether line, read from its `<`, is the instruction atom: right before
// an empty link, or, where closerFollows is false, wherever it stands.
func instructionAtomAt(line []byte, closerFollows bool) bool {
	if !bytes.HasPrefix(line, []byte(instructionAtom)) {
		return false
	}
	return !closerFollows || bytes.HasPrefix(line[len(instructionAtom):], []byte(emptyLink))
}

// unclosedRead is what an opener of kind reads as where its block holds no closer of that kind
// after it: the instruction atom, or nothing.
func unclosedRead(kind int, line []byte, block text.Reader) ast.Node {
	if kind == htmlInstruction && instructionAtomAt(line, false) {
		return readInstructionAtom(block)
	}
	return nil
}

func readInstructionAtom(block text.Reader) ast.Node {
	_, segment := block.Position()
	node := ast.NewRawHTML()
	node.Segments.Append(segment.WithStop(segment.Start + len(instructionAtom)))
	block.Advance(len(instructionAtom))
	return node
}

// tagControls are the control characters CommonMark 0.31's unquoted attribute value takes and
// goldmark's pattern refuses: every C0 control but a tab, a line feed and a carriage return.
const tagControls = "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x0b\x0c\x0e\x0f" +
	"\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f"

var tagControlKey = parser.NewContextKey()

// sourceHoldsTagControl reports whether the parse's source holds a character of tagControls: one
// search of the source, made the first time the parse asks, so a run of tags goldmark declines
// in a source that holds none costs no second read of each.
func sourceHoldsTagControl(pc parser.Context, block text.Reader) bool {
	return pc.ComputeIfAbsent(tagControlKey, func() any {
		return bytes.ContainsAny(block.Source(), tagControls)
	}).(bool)
}

// parseOpenTag reads an open tag that goldmark's parser declines and CommonMark 0.31 and the
// engine read (openTagPattern, the pattern the writer's scan reads tags with): one whose unquoted
// attribute value holds a control character, which goldmark's own pattern excludes. It builds the
// node as goldmark's parser builds one from its pattern (parseMultiLineRegexp,
// parser/raw_html.go:122-153 at v1.8.6), one segment for each line the tag spans.
func parseOpenTag(block text.Reader) ast.Node {
	startLine, startSegment := block.Position()
	if !block.Match(openTagPattern) {
		return nil
	}
	node := ast.NewRawHTML()
	endLine, endSegment := block.Position()
	block.SetPosition(startLine, startSegment)
	for {
		_, segment := block.PeekLine()
		lineAt, _ := block.Position()
		start, end := segment.Start, segment.Stop
		if lineAt == startLine {
			start = startSegment.Start
		}
		if lineAt == endLine {
			end = endSegment.Start
		}
		node.Segments.Append(text.NewSegment(start, end))
		if lineAt == endLine {
			block.Advance(end - start)
			return node
		}
		block.AdvanceLine()
	}
}

// walkedLines counts the bytes on each line an inline HTML walk reads. The coverage build
// counts the calls to search those lines, but not how far the standard library scans.
type walkedLines struct{ text.Reader }

func (r *walkedLines) PeekLine() ([]byte, text.Segment) {
	line, segment := r.Reader.PeekLine()
	parseWork.Add(uint64(len(line)))
	return line, segment
}

// parseToCloser reads the declaration (`<!` and an ASCII letter, closing at `>`) or the processing
// instruction (`<?`, closing at `?>`) the block reader is at as CommonMark 0.31 and the engine
// read one: its closer is the first one after the two bytes that open it, over as many lines of
// the block as it takes, each line taken whole until one holds it, and the node's last segment
// stops after it. goldmark's parser reads a declaration only after an uppercase letter, and
// searches an instruction's closer from its `<` (parseUntil, parser/raw_html.go:101-120 at
// v1.8.6), so it took the `?` of `<?` for its closer's and read `<?>?>` as the instruction `<?>`
// and the text `?>`. Where no line of the block holds the closer the reader is put back where it
// stood and nothing is read.
func parseToCloser(block text.Reader, closer string) ast.Node {
	savedLine, savedSegment := block.Position()
	node := ast.NewRawHTML()
	from := len("<?")
	for {
		line, segment := block.PeekLine()
		if line == nil {
			break
		}
		if index := bytes.Index(line[from:], []byte(closer)); index >= 0 {
			end := from + index + len(closer)
			node.Segments.Append(segment.WithStop(segment.Start + end))
			block.Advance(end)
			return node
		}
		from = 0
		node.Segments.Append(segment)
		block.AdvanceLine()
	}
	block.SetPosition(savedLine, savedSegment)
	return nil
}

var unclosedRawHTMLKey = parser.NewContextKey()

// htmlUnclosedUnwalked is what a kind's entry in unclosedRawHTML.from holds before any walk of
// that kind reached the block's end, no offset being known to hold no closer of it. What is
// recorded there is the offset of an opener, which in the first block of a document can be 0, so
// the empty state cannot be 0 as the writer's own record spells its own (htmlEndUnasked).
const htmlUnclosedUnwalked = -1

// unclosedRawHTML is what the inline raw HTML parser knows of the block it is reading. It is kept
// in the parse's context, where the bare-address reader keeps what it knows of a block
// (linkifyBlock) and of a line (literalDomains), and starts afresh at the first opener of the
// next block, since a closer in another block closes nothing in this one.
type unclosedRawHTML struct {
	// The record already lives on the heap, so the reader passed to Goldmark needs no allocation
	// of its own. The parser clears it after the walk so the record does not retain the reader.
	walked walkedLines
	parent ast.Node
	// from is, for each kind rawHTMLCloser tells apart - a comment, closing at `-->`, a
	// processing instruction, at `?>`, a declaration, at `>`, and a CDATA section, at `]]>` - the
	// source offset of the first opener of that kind whose walk reached the block's end with no
	// closer of its own on the way, so the block holds none at or after it, and
	// htmlUnclosedUnwalked before any such walk. One entry per kind, since a `-->` the block does
	// hold says nothing of where its `?>` is.
	from [htmlCloserKinds]int
}

// unclosedRawHTMLOf is the parse's record of parent, the block whose inline markdown it is being
// asked about, made at its first opener of a kind that ends at a closer of its own. A parse keeps
// one; the writer keeps its own record and calls parseWalk directly (rawHTMLScan.ends).
func unclosedRawHTMLOf(pc parser.Context, parent ast.Node) *unclosedRawHTML {
	record, _ := pc.Get(unclosedRawHTMLKey).(*unclosedRawHTML)
	if record == nil || record.parent != parent {
		record = &unclosedRawHTML{parent: parent}
		for kind := range record.from {
			record.from[kind] = htmlUnclosedUnwalked
		}
		pc.Set(unclosedRawHTMLKey, record)
	}
	return record
}

// holdsNoCloser reports whether the block is known to hold no closer of kind at or after at, the
// offset of an opener of it.
func (u *unclosedRawHTML) holdsNoCloser(kind, at int) bool {
	from := u.from[kind]
	return from != htmlUnclosedUnwalked && at >= from
}

// noCloserFrom records that the block holds no closer of kind at or after at.
func (u *unclosedRawHTML) noCloserFrom(kind, at int) {
	u.from[kind] = at
}

// declarationBlockParser is goldmark's HTML block parser opening its type 4, a declaration block,
// wherever CommonMark 0.31 and the browser editor's engine (micromark) open one: `<!` and an ASCII
// letter, after up to three spaces of indentation. goldmark opens that type only after an
// uppercase letter (parser/html_block.go:88 at v1.8.6), so a line holding a lone `<!a>` was a
// paragraph of inline raw HTML to the reader, stored unescaped, where the engine reads an HTML
// block, a reading the Proof schema has no node for. Opening the block here has such a document
// refused on the write path (ErrBlockHTML), which is already what a line holding a lone `<b>`
// does: the two readers then agree instead of disagreeing silently.
//
// It asks opensDeclaration, the one definition of `<!` and an ASCII letter, which the inline
// reader (inlineRawHTMLParser) and the writer ask too, so block and inline cannot drift.
//
// The real parser answers first, so every line it already opened - `<!DOCTYPE html>`, `<!A>`, a
// comment, a CDATA section, a processing instruction, a tag - opens exactly the block it opened
// before, and only a line goldmark declines is looked at again. Everything else is the embedded
// parser's: Trigger, Continue and Close read a type 4 block from the node alone
// (parser/html_block.go:157-218), closing it at the first `>` however many lines that takes, and
// CanInterruptParagraph stays true, as CommonMark has a type 4 block interrupt a paragraph.
type declarationBlockParser struct{ parser.BlockParser }

func (p declarationBlockParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	if node, state := p.BlockParser.Open(parent, reader, pc); node != nil {
		return node, state
	}
	line, segment := reader.PeekLine()
	// goldmark's own opening patterns allow three spaces of indentation and no tab
	// (parser/html_block.go:79-96), a fourth space being indented code; this reads the same
	// indentation before asking the rule.
	indent := 0
	for indent < 3 && indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if !opensDeclaration(line[indent:]) {
		return nil, parser.NoChildren
	}
	node := ast.NewHTMLBlock(ast.HTMLBlockType4)
	reader.AdvanceToEOL()
	node.Lines().Append(segment)
	return node, parser.NoChildren
}
