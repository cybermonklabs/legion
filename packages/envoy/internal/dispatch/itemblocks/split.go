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
// A body whose parse holds a content element (pmdoc.ContentSince), such as a requirement holding a
// list, splits at blank lines too, as a body the parser refuses: a build that reads no such shape
// refuses the body and cuts it so, and the two builds serve one database during a roll. The release
// that makes the shape creatable decides when the cut follows the wider read.
//
// A U+FEFF the body starts with is the first character of the first block's text, which starts at
// byte 0, though a read of the whole body drops that character as a byte order mark: the parse
// here reads it as text (pmdoc.ParseWithSourceStarts), and the blank-line cut keeps it in the
// first line, so `\ufeff# Heading\ntext` is one paragraph whose text starts with the mark.
// The blocks are the rows of the block index (comment_blocks, message_blocks), which every build
// serving the database writes, and a build whose parse reads the mark as text cuts such a body so:
// cut alike, two builds write the same rows for one body, the same count of blocks and, for each,
// the same position, type and text hash. A read of one block's text alone reads the mark as text
// too (pmdoc.PieceMarkdown, refs.BlockExcerpt).
func Split(body string) []Block {
	blocks, _ := split(body)
	return blocks
}

// split is Split's blocks together with the document the parser read body as, which is nil where
// the parser refused body, where its parse holds a content element (Split) and where body holds
// only whitespace. It is the package's one parse of a body the parser reads: Check reads the ask
// blocks of this document rather than parsing the body a second time, since it runs on every body
// write. A body the parser refused, or whose parse holds a content element, is read once more, by
// the reader that answers no refusal (pmdoc.FindDecisionCard), as a build that reads no such shape
// reads it, and which is the only way to see what the browser reader draws for a refused body. The
// parse keeps the U+FEFF the body may start with as text (Split), where the browser reader drops
// it, so Check reads a body that starts with the mark again as that reader does (readerCopy).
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
	if err != nil || pmdoc.ContentSince(doc) > 0 {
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
// columns it spans, so its start can land inside the line. It reports false unless every start is
// known, the starts strictly increase, and every block holds text.
// Both a lone CR and an LF end a line; a CR LF stays two bytes. The cuts still index body itself,
// not the parser's copy with lone CRs read as LFs.
func bySourceStarts(body string, doc *pmdoc.Node, starts []int) ([]Block, bool) {
	if len(starts) != len(doc.Children) {
		return nil, false
	}
	blocks := make([]Block, len(starts))
	for index, start := range starts {
		if start < 0 || start > len(body) {
			return nil, false
		}
		start = strings.LastIndexAny(body[:start], "\r\n") + 1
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

func byBlankLines(body string) []Block {
	var blocks []Block
	from := -1 // the start of the block being read, -1 between blocks
	to := 0    // the end of its last line that is not blank
	for start := 0; start < len(body); {
		end := strings.IndexAny(body[start:], "\r\n")
		if end < 0 {
			end = len(body)
		} else {
			end += start
		}
		if strings.Trim(body[start:end], " \t") == "" {
			blocks = appendText(blocks, body, from, to)
			from = -1
		} else {
			if from < 0 {
				from = start
			}
			to = end
		}
		start = end + 1
		if end+1 < len(body) && body[end] == '\r' && body[end+1] == '\n' {
			start++
		}
	}
	return appendText(blocks, body, from, to)
}

func appendText(blocks []Block, body string, from, to int) []Block {
	if from < 0 {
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
