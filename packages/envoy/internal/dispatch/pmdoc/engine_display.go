package pmdoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// typedBlocksLive is the engine's live reading of typed blocks: a refused directive and a typed
// block whose content breaks its content rule are drawn as the read-only reading draws them, and
// every attribute, a server-owned one included, is kept.
const typedBlocksLive mdengine.TypedBlocks = "live"

// displayPolicy is the engine's read for mode. Every mode reads a soft break as a space, as a
// document means it, and refuses nothing a reader must still be shown: DisplayLatest draws a
// refused typed block as its lines and drops the server-owned attributes (the engine's read-only
// reading), DisplayVersion makes the same drawing and keeps them (the live reading), and
// DisplayBody is DisplayLatest with an HTML comment drawn as nothing.
func displayPolicy(mode DisplayMode) mdengine.ReadPolicy {
	policy := mdengine.ReadPolicy{
		SoftBreaks:  mdengine.SoftBreaksSpace,
		RawHTML:     mdengine.RawHTMLRefuse,
		TypedBlocks: mdengine.TypedBlocksReadOnly,
	}
	switch mode {
	case DisplayVersion:
		policy.TypedBlocks = typedBlocksLive
	case DisplayBody:
		policy.RawHTML = mdengine.RawHTMLText
	}
	return policy
}

// displayRead is one display read of a text: text is the text as the read took it (LineFeeds,
// then nulAsReplacement), doc the tree a reader is shown, with the mode's steps taken
// (displayModeSteps), and syntax the parser's syntax tree with its places in text, where the read
// asked for it. A read the engine could not answer is literal text (literalDocument) and holds no
// syntax tree.
type displayRead struct {
	text   string
	doc    *Node
	syntax *mdengine.SyntaxNode
}

// readForDisplay is the display read of markdown in mode, and the one driver of it: ReadForDisplay
// takes its tree, and readDisplayPlaces its tree and its syntax tree, which syntax asks for.
//
// The text is read with line feeds alone (LineFeeds), as every write of caller text is: a text
// stored before that held for a message or a comment keeps the carriage returns it was sent with,
// and the literal text of a read the engine cannot answer must end its lines where the parse does.
// Every U+0000 is read as U+FFFD (nulAsReplacement), as CommonMark requires of a reader, so no
// fallback carries a character PostgreSQL's text and jsonb cannot hold.
//
// The engine mints no id: a display tree is drawn, never edited, so a block carries only the id
// its Markdown names, and a second read of the text gives the same tree, which the kept encoding
// (DisplayJSON, keyed by the text's sum and the mode) relies on. A read the engine refuses, a
// read past its limits, a tree outside the schema and a panic are answered with the text's literal
// characters, since a reader shown no tree is shown nothing; a failure that is no verdict on the
// text is logged.
func readForDisplay(markdown string, mode DisplayMode, syntax bool) (read displayRead) {
	text := nulAsReplacement(LineFeeds(markdown))
	literal := func() displayRead {
		return displayRead{text: text, doc: displayModeSteps(literalDocument(text), mode)}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("pmdoc: the display read panicked", "panic", recovered, "stack", string(debug.Stack()))
			read = literal()
		}
	}()
	doc, tree, err := displayEngineRead(text, displayPolicy(mode), syntax)
	if err != nil {
		var refusal *mdengine.Refusal
		if !errors.As(err, &refusal) && !errors.Is(err, ErrSchema) && !errors.Is(err, ErrTooManyElements) {
			slog.Warn("pmdoc: the display read fell back to the literal text", "error", err)
		}
		return literal()
	}
	return displayRead{text: text, doc: displayModeSteps(doc, mode), syntax: tree}
}

// displayEngineRead reads text, which holds line feeds alone and no U+0000, through the engine
// under policy, with its front matter: the tree the engine draws, with no id minted and its marks
// in the schema's order, and, where syntax asks for it, the syntax tree with its places in text.
// A read the engine refuses answers its *mdengine.Refusal.
func displayEngineRead(text string, policy mdengine.ReadPolicy, syntax bool) (*Node, *mdengine.SyntaxNode, error) {
	e, err := engine()
	if err != nil {
		return nil, nil, err
	}
	result, err := e.Read(context.Background(), text, policy, syntax)
	if err != nil {
		return nil, nil, err
	}
	var encoded jsonNode
	if err := json.Unmarshal(result.Doc, &encoded); err != nil {
		return nil, nil, fmt.Errorf("pmdoc: decode the Markdown engine's tree: %w", err)
	}
	doc, err := encoded.toNode(0)
	if err != nil {
		return nil, nil, err
	}
	// A typed block whose Markdown names no id holds a null one, which is no id.
	var unnamed func(node *Node)
	unnamed = func(node *Node) {
		if node.Attrs.BlockID.state == attrNull {
			node.Attrs.BlockID = Attr[string]{}
		}
		for _, child := range node.Children {
			unnamed(child)
		}
	}
	unnamed(doc)
	sortNodeMarks(doc)
	if err := doc.Validate(); err != nil {
		return nil, nil, err
	}
	return doc, result.Syntax, nil
}

// syntaxPlaces is the places of a display read's syntax tree root in text, the text the read took
// (readForDisplay): its top-level blocks (syntaxBlocks), the bytes each code span's and each code
// block's text is copied from with the bytes left out between them (displayPlaces.appendCode), and
// each fenced code block's opening line. The tree is the one the read's remark plugins left, so a
// directive drawn as its lines holds its content's code, a body's HTML comment is no node, and an
// image's alt text holds no code span.
func syntaxPlaces(root *mdengine.SyntaxNode, text string) displayPlaces {
	places := displayPlaces{blocks: syntaxBlocks(root, text)}
	var pieces []sourcePiece
	var walk func(node *mdengine.SyntaxNode)
	walk = func(node *mdengine.SyntaxNode) {
		switch node.Type {
		case "inlineCode", "code":
			if node.Value == nil || node.From < 0 || node.To > len(text) || node.From >= node.To {
				return
			}
			if node.Type == "inlineCode" {
				pieces = inlineCodePieces(*node.Value, text, node.From, node.To, pieces[:0])
			} else {
				pieces = codeBlockPieces(*node.Value, text, node.From, &places.fences, pieces[:0])
			}
			places.appendCode(pieces)
			return
		}
		for index := range node.Children {
			walk(&node.Children[index])
		}
	}
	walk(root)
	return places
}

// syntaxBlocks is where each top-level block of root stands in text, every byte of text in
// exactly one block: the front matter from the text's start to the line after it, and each block
// of the body from where the parser places it to where the next one starts, so the blank lines
// after a block are its own, the first opening where the body does. A node with no place, and a
// link reference definition, which the syntax tree holds no node for, are left to the block
// before them.
func syntaxBlocks(root *mdengine.SyntaxNode, text string) []textRange {
	children := root.Children
	body := 0
	var blocks []textRange
	if len(children) > 0 && children[0].Type == "yaml" && children[0].From == 0 && children[0].To >= 0 {
		body = min(snippetLineEnd(text, children[0].To)+1, len(text))
		blocks = append(blocks, textRange{0, body})
		children = children[1:]
	}
	opened := len(blocks)
	for _, child := range children {
		start := child.From
		if start < body || len(blocks) > opened && start <= blocks[len(blocks)-1].start {
			continue
		}
		if len(blocks) > opened {
			blocks[len(blocks)-1].stop = start
		}
		blocks = append(blocks, textRange{start, len(text)})
	}
	if len(blocks) == opened {
		return append(blocks, textRange{body, len(text)})
	}
	blocks[opened].start = body
	return blocks
}

// inlineCodePieces is pieces with the pieces of a code span's text, value, that text copies from
// text, the code span standing at [from, to) with its backtick runs (sourcePiece). The text is the
// span's bytes between its runs as the parser reads them (codeSpanPieces); where the parser took
// a space or a line ending off each end, both ends are put back to place the text, and taken off
// its pieces again. A text the bytes do not place holds no piece.
func inlineCodePieces(value, text string, from, to int, pieces []sourcePiece) []sourcePiece {
	run := 0
	for from+run < to && text[from+run] == '`' {
		run++
	}
	if to-run < from+run {
		return pieces
	}
	inner := text[from+run : to-run]
	opened := len(pieces)
	if placed, ok := codeSpanPieces(value, inner, from+run, pieces); ok {
		return placed
	}
	if len(inner) >= 2 && isCodePadding(inner[0]) && isCodePadding(inner[len(inner)-1]) {
		padded := inner[:1] + value + inner[len(inner)-1:]
		if placed, ok := codeSpanPieces(padded, inner, from+run, pieces[:opened]); ok {
			return append(placed[:opened], piecesWithin(placed[opened:], 1, len(padded)-1)...)
		}
	}
	return pieces[:opened]
}

// codeSpanPieces is pieces with the pieces of a code span's text, value, that inner, the span's
// bytes between its backtick runs standing at at in the text, copies, and whether inner places
// value: line for line, the first line of value its first line whole, and every later line a
// line of inner after the containers' prefix before it (codeLinePieces), the line ending between
// two lines copied.
func codeSpanPieces(value, inner string, at int, pieces []sourcePiece) ([]sourcePiece, bool) {
	offset := 0
	for first := true; ; first = false {
		line, restValue, moreValue := strings.Cut(value, "\n")
		source, restInner, moreInner := strings.Cut(inner, "\n")
		if !first {
			pieces = appendPiece(pieces, offset-1, offset, at-1)
		}
		var ok bool
		if pieces, ok = codeLinePieces(pieces, line, offset, source, at, first); !ok || moreValue != moreInner {
			return pieces, false
		}
		if !moreValue {
			return pieces, true
		}
		offset += len(line) + 1
		at += len(source) + 1
		value, inner = restValue, restInner
	}
}

// codeBlockPieces is pieces with the pieces of a code block's text, value, that the text copies,
// the block's place opening at from, and with the block's opening fence line added to fences
// where it is fenced. A fenced block's place opens at its fence, and its text's lines are the
// lines after that one; an indented block's opens at its indentation, on its text's first line.
// Each line of the text is the end of its line in the text past the containers' prefix and the
// block's indentation (codeLinePieces), and the line ending after it is copied; a line that does
// not place holds no piece.
func codeBlockPieces(value, text string, from int, fences *[]textRange, pieces []sourcePiece) []sourcePiece {
	at := from
	if text[from] == '`' || text[from] == '~' {
		end := snippetLineEnd(text, from)
		*fences = append(*fences, textRange{from, end})
		at = end + 1
	}
	for offset, first := 0, true; at <= len(text); first = false {
		line, rest, more := strings.Cut(value, "\n")
		end := snippetLineEnd(text, at)
		if !first {
			pieces = appendPiece(pieces, offset-1, offset, at-1)
		}
		pieces, _ = codeLinePieces(pieces, line, offset, text[at:end], at, false)
		if !more {
			break
		}
		offset += len(line) + 1
		at = end + 1
		value = rest
	}
	return pieces
}

// codeLinePieces is pieces with the pieces of line, one line of a code text standing at offset in
// it, that source, the line of the text it is copied from standing at at, holds, and whether source
// places line. The two are matched from their ends, byte for byte, passing over a backslash of
// source before a `|` that line holds bare (a table cell's escaped pipe). Where whole is set,
// source places line only where the match takes all of both; else every byte of source left is
// the containers' prefix, and the bytes of line left are spaces, the columns of a tab a container
// took part of, which stand nowhere in the text.
func codeLinePieces(pieces []sourcePiece, line string, offset int, source string, at int, whole bool) ([]sourcePiece, bool) {
	matched := line
	var held [2]sourcePiece
	runs := held[:0]
	end, sourceAt := len(line), len(source)
	for len(matched) > 0 && sourceAt > 0 {
		last := len(matched) - 1
		if matched[last] == source[sourceAt-1] {
			matched, sourceAt = matched[:last], sourceAt-1
		} else if source[sourceAt-1] == '\\' && sourceAt < len(source) && source[sourceAt] == '|' && line[len(matched)] == '|' {
			runs = append(runs, sourcePiece{offset + len(matched), offset + end, at + sourceAt})
			end, sourceAt = len(matched), sourceAt-1
		} else {
			break
		}
	}
	if whole && (len(matched) > 0 || sourceAt > 0) || strings.Trim(matched, " ") != "" {
		return pieces, false
	}
	runs = append(runs, sourcePiece{offset + len(matched), offset + end, at + sourceAt})
	for index := len(runs) - 1; index >= 0; index-- {
		pieces = appendPiece(pieces, runs[index].from, runs[index].to, runs[index].at)
	}
	return pieces, true
}
