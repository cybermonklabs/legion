package pmdoc

import (
	"bytes"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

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

type inlineRawHTMLParser struct{ parser.InlineParser }

func (p inlineRawHTMLParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	line, _ := block.PeekLine()
	kind := rawHTMLCloser(line)
	if kind == htmlNoCloser {
		return p.InlineParser.Parse(parent, block, pc)
	}
	_, segment := block.Position()
	record := unclosedRawHTMLOf(pc, parent)
	if record.holdsNoCloser(kind, segment.Start) {
		return nil
	}
	record.walked.Reader = block
	html := p.parseWalk(parent, &record.walked, pc, kind)
	record.walked.Reader = nil
	if html == nil {
		record.noCloserFrom(kind, segment.Start)
	}
	return html
}

func (p inlineRawHTMLParser) parseWalk(parent ast.Node, walked *walkedLines, pc parser.Context, kind int) ast.Node {
	switch kind {
	case htmlDeclaration:
		return parseDeclaration(walked)
	case htmlNoCloser:
		return p.InlineParser.Parse(parent, walked.Reader, pc)
	default:
		return p.InlineParser.Parse(parent, walked, pc)
	}
}

// walkedLines is a reader whose lines a walk for an inline HTML closer reads, each counted in
// ParseWork, and in tally, the record of the parse's counts where it keeps one (tallyKey).
type walkedLines struct {
	text.Reader
	tally *parseTally
}

func (r *walkedLines) PeekLine() ([]byte, text.Segment) {
	line, segment := r.Reader.PeekLine()
	parseWork.Add(uint64(len(line)))
	if r.tally != nil {
		r.tally.walked += uint64(len(line))
	}
	return line, segment
}

func parseDeclaration(block text.Reader) ast.Node {
	savedLine, savedSegment := block.Position()
	node := ast.NewRawHTML()
	for {
		line, segment := block.PeekLine()
		if line == nil {
			break
		}
		if index := bytes.IndexByte(line, '>'); index >= 0 {
			node.Segments.Append(segment.WithStop(segment.Start + index + 1))
			block.Advance(index + 1)
			return node
		}
		node.Segments.Append(segment)
		block.AdvanceLine()
	}
	block.SetPosition(savedLine, savedSegment)
	return nil
}

var unclosedRawHTMLKey = parser.NewContextKey()

const htmlUnclosedUnwalked = -1

type unclosedRawHTML struct {
	walked walkedLines
	parent ast.Node
	from   [htmlCloserKinds]int
}

func unclosedRawHTMLOf(pc parser.Context, parent ast.Node) *unclosedRawHTML {
	record, _ := pc.Get(unclosedRawHTMLKey).(*unclosedRawHTML)
	if record == nil || record.parent != parent {
		record = &unclosedRawHTML{walked: walkedLines{tally: tallyOf(pc)}, parent: parent}
		for kind := range record.from {
			record.from[kind] = htmlUnclosedUnwalked
		}
		pc.Set(unclosedRawHTMLKey, record)
	}
	return record
}

func (u *unclosedRawHTML) holdsNoCloser(kind, at int) bool {
	from := u.from[kind]
	return from != htmlUnclosedUnwalked && at >= from
}

func (u *unclosedRawHTML) noCloserFrom(kind, at int) {
	u.from[kind] = at
}

// declarationBlockParser is goldmark's HTML block parser opening its type 4, a declaration block,
// wherever CommonMark 0.31 and the browser editor's engine (micromark) open one: `<!` and an ASCII
// letter, after up to three spaces of indentation. goldmark opens that type only after an
// uppercase letter (parser/html_block.go:88 at v1.8.6), so a line holding a lone `<!a>` was a
// paragraph of inline raw HTML to the reader, stored unescaped, where the engine reads an HTML
// block. Opening the block here has the two readers agree instead of disagreeing silently: Parse
// refuses it (ErrBlockHTML), as it refuses a line holding a lone `<b>`, and a document's read takes
// it as the engine does (blocksOfHTMLRead).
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
