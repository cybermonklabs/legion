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
// one whose blocks' starts it cannot place, splits at the top-level blocks of the parser's syntax
// tree into blocks of type "text" (bySyntax), so every body splits and no item is refused for its
// shape. A body of only whitespace has no blocks. An error is the Markdown engine's, which read no
// syntax of body.
//
// A U+FEFF the body starts with is the first character of the first block's text, which starts at
// byte 0, though a read of the whole body drops that character as a byte order mark: the parse
// here reads it as text (pmdoc.ParseWithSourceStarts), so `\ufeff# Heading\ntext` is one
// paragraph whose text starts with the mark, and the syntax tree's cut starts the first block at
// the start of its line, on the mark. The blocks are the rows of the block index (comment_blocks,
// message_blocks), which every build serving the database writes, and a build whose parse reads
// the mark as text cuts such a body so: cut alike, two builds write the same rows for one body,
// the same count of blocks and, for each, the same position, type and text hash. A read of one
// block's text alone reads the mark as text too (pmdoc.PieceMarkdown, refs.BlockExcerpt).
func Split(body string) ([]Block, error) {
	blocks, _, err := split(body)
	return blocks, err
}

// split is Split's blocks together with the document the parser read body as, which is nil where
// the parser refused body and where body holds only whitespace. It is the package's one parse of
// a body the parser reads: Check reads the ask blocks of this document rather than parsing
// the body a second time, since it runs on every body write. A body the parser refused is read
// once more, by the reader that answers no refusal (pmdoc.FindDecisionCard), which is the only
// way to see what the browser reader draws for it. The parse keeps the U+FEFF the body may start
// with as text (Split), where the browser reader drops it, so Check reads a body that starts with
// the mark again as that reader does (readerCopy).
//
// Where the parse stands but bySourceStarts cannot place its block starts, the blocks are the
// syntax tree's (bySyntax) while the document is still the parser's, so the two can count their
// top-level blocks differently; a caller that reads both says which count it means.
func split(body string) ([]Block, *pmdoc.Node, error) {
	// The parser answers one empty paragraph for a body of only whitespace, which holds none of
	// the body.
	if strings.TrimSpace(body) == "" {
		return nil, nil, nil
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
		if blocks, err = bySyntax(body); err != nil {
			return nil, nil, err
		}
	}
	for index := range blocks {
		blocks[index].Hash = Hash(blocks[index].Text)
	}
	return blocks, doc, nil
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
		blocks[index].Text = blockText(body, blocks, index)
		if blocks[index].Text == "" {
			return nil, false
		}
		blocks[index].To = blocks[index].From + len(blocks[index].Text)
	}
	return blocks, true
}

// bySyntax cuts body at the top-level blocks of the parser's syntax tree (pmdoc.ReadSyntax), which
// the parser reads for every body, one its document read refuses included, each from the start of
// the line it starts on: of type "text", since no document names their types. Two blocks the tree
// starts on one line are one, and a cut that holds no text is none.
func bySyntax(body string) ([]Block, error) {
	root, err := pmdoc.ReadSyntax(body)
	if err != nil {
		return nil, err
	}
	var cuts []Block
	for index := range root.Children {
		child := &root.Children[index]
		if child.From < 0 || child.From > len(body) {
			continue
		}
		start := strings.LastIndexAny(body[:child.From], "\r\n") + 1
		if len(cuts) > 0 && start <= cuts[len(cuts)-1].From {
			continue
		}
		cuts = append(cuts, Block{Type: "text", From: start})
	}
	var blocks []Block
	for index := range cuts {
		if text := blockText(body, cuts, index); text != "" {
			blocks = append(blocks, Block{Type: "text", Text: text, From: cuts[index].From, To: cuts[index].From + len(text)})
		}
	}
	return blocks, nil
}

// blockText is the text of blocks[index] in body: from its start to the next block's, or to the
// end of body, less the spaces, tabs and line endings that end it.
func blockText(body string, blocks []Block, index int) string {
	end := len(body)
	if index+1 < len(blocks) {
		end = blocks[index+1].From
	}
	return strings.TrimRight(body[blocks[index].From:end], " \t\r\n")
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
