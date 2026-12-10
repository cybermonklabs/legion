// Package itemblocks holds the blocks of comments, messages and asks: how a body splits into
// blocks, and how an edit keeps their ids, which an ask's parts take through Align too. It also
// builds the windows a block index embeds its owner's blocks in (Windows), for a document as
// much as for an item: a window is text alone, so it lives here, where neither the embedder nor
// anything it dials is in the package's closure.
package itemblocks

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Block is one top-level block of an item's body: its Proof type and its text, the slice of the
// body as its author wrote it, body[From:To] in bytes, and Hash(Text), its identity hash. The
// stored text, the excerpt and the identity hash all read this slice, never the canonical
// rendering, which can differ from what was written.
type Block struct {
	Type     string
	Text     string
	Hash     string
	From, To int
}

// Split reads body as the document parser reads a document and returns its top-level blocks in
// order, each the body's text from the start of the line where the block starts to where the next
// one starts, less the spaces, tabs and line endings that end it. A body the parser refuses, or
// one whose blocks' starts it cannot place, splits at blank lines into blocks of type "text", so
// every body splits and no item is refused for its shape. A body of only whitespace has no blocks.
//
// A U+FEFF the body starts with is the byte order mark the parser drops before the first line
// (text.WithoutLeadingMark), and it belongs to no block: the first line starts past it, so the
// first block of such a body starts at byte 3 and its text holds no mark. Every other U+FEFF is
// the body's content, so a block whose text starts with one keeps it, whatever its index: block 0
// of `\n\n\ufeffx` starts at byte 2 with the mark.
func Split(body string) []Block {
	blocks, _ := split(body)
	return blocks
}

// split is Split's blocks together with the document the parser read body as, which is nil where
// the parser refused body and where body holds only whitespace. It is the package's one parse of
// a body the parser reads: Check reads the ask blocks of this document rather than parsing
// the body a second time, since it runs on every body write. A body the parser refused is read
// once more, by the reader that answers no refusal (pmdoc.FindDecisionCard), which is the only
// way to see what the browser reader draws for it. Both cuts, by the parser's starts and at blank
// lines, leave out the byte order mark body may start with, as the parser does.
//
// Where the parse stands but bySourceStarts cannot place its block starts, the blocks are the
// blank-line fallback's while the document is still the parser's, so the two count their
// top-level blocks differently; a caller that reads both says which count it means.
func split(body string) ([]Block, *pmdoc.Node) {
	// The parser answers one empty paragraph for a body of only whitespace, which holds none of
	// the body.
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	var blocks []Block
	ok := false
	doc, starts, err := pmdoc.ParseWithSourceStarts(body)
	if err != nil {
		doc = nil
	} else {
		blocks, ok = bySourceStarts(body, doc, starts)
	}
	if !ok {
		blocks = byBlankLines(body)
	}
	for index := range blocks {
		blocks[index].Hash = Hash(blocks[index].Text)
	}
	return blocks, doc
}

// bySourceStarts cuts body at the parser's block starts. Each start is taken back to the start of
// its line: every top-level block begins a line, and the parser counts a tab before a block as the
// columns it spans, so its start can land inside the line. The first line starts past the byte
// order mark body may start with, which the parser drops and no block holds, so a start is never
// taken back before it. It reports false unless every start is known, the starts strictly
// increase, and every block holds text.
func bySourceStarts(body string, doc *pmdoc.Node, starts []int) ([]Block, bool) {
	if len(starts) != len(doc.Children) {
		return nil, false
	}
	_, mark := text.WithoutLeadingMark(body)
	blocks := make([]Block, len(starts))
	for index, start := range starts {
		if start < 0 || start > len(body) {
			return nil, false
		}
		start = max(strings.LastIndexByte(body[:start], '\n')+1, mark)
		if index > 0 && start <= blocks[index-1].From {
			return nil, false
		}
		blocks[index] = Block{Type: doc.Children[index].Type, From: start}
	}
	for index := range blocks {
		end := len(body)
		if index+1 < len(blocks) {
			end = blocks[index+1].From
		}
		text := strings.TrimRight(body[blocks[index].From:end], " \t\r\n")
		if text == "" {
			return nil, false
		}
		blocks[index].Text = text
		blocks[index].To = blocks[index].From + len(text)
	}
	return blocks, true
}

// byBlankLines cuts body at its blank lines, each run of lines that are not blank one block of
// type "text". The walk starts past the byte order mark body may start with, which the parser
// drops and no block holds, so the first line is read from byte 3 of such a body.
func byBlankLines(body string) []Block {
	var blocks []Block
	_, mark := text.WithoutLeadingMark(body)
	from := -1 // the start of the block being read, -1 between blocks
	to := 0    // the end of its last line that is not blank
	for start := mark; start < len(body); {
		end := strings.IndexByte(body[start:], '\n')
		if end < 0 {
			end = len(body)
		} else {
			end += start
		}
		if strings.Trim(body[start:end], " \t\r") == "" {
			blocks = appendText(blocks, body, from, to)
			from = -1
		} else {
			if from < 0 {
				from = start
			}
			to = end
		}
		start = end + 1
	}
	return appendText(blocks, body, from, to)
}

func appendText(blocks []Block, body string, from, to int) []Block {
	if from < 0 {
		return blocks
	}
	for from < to && (body[from] == '\r' || body[from] == '\n') {
		from++
	}
	for to > from && (body[to-1] == '\r' || body[to-1] == '\n') {
		to--
	}
	if from == to {
		return blocks
	}
	return append(blocks, Block{Type: "text", Text: body[from:to], From: from, To: to})
}

// Hash is a block's identity: BodySHA256 of text with each CR LF read as LF, so a block that only
// changed its line endings (a textarea writes LF where the body had CR LF) keeps it.
func Hash(text string) string {
	return BodySHA256(strings.ReplaceAll(text, "\r\n", "\n"))
}

// BodySHA256 is the hex SHA-256 of an item's body as stored, byte for byte: the state row's
// body_sha256, which says which body the item's blocks were last indexed from.
func BodySHA256(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}
