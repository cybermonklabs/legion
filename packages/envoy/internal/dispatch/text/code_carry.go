package text

import "strings"

// The code context a reading of a body stands in at chosen offsets.
// A reader that scans one block of a rendered document rather than the whole of it
// must stand where a reading of the whole document stands where that block begins, or it reads a
// reference written inside a fenced code block as prose. What a reading carries across a
// rendered document's top-level block boundary is a fenced code block opened at the top level:
// the blank line between two blocks ends the paragraph above it, closes every container the
// block before it opened and finishes every code span (pmdoc's Layout records the same state
// beside each block as it renders it).
//
// CodeAtOffsets answers that state from the body alone, for a reader with no such record. It
// reads the body through the one walk this package makes of a body's lines (walkCodeLines), so
// the fence, container and indentation rules are written once and a block-local scan stands
// exactly where codeRanges says the whole scan stands.

// CodeAt is the code context a reading of a body stands in at one offset: the fenced code block
// open there, by the character its opening line was written with and how many of them that line
// held, which is what a later line must hold at least as many of to close it (closesFence); or
// an indented code block open there. The zero CodeAt is a reading standing in no code, which is
// where almost every block of almost every document begins.
type CodeAt struct {
	FenceChar  byte
	FenceWidth int
	Indented   bool
}

// InCode reports whether the reading stands inside a code block there.
func (c CodeAt) InCode() bool {
	return c.FenceChar != 0 || c.Indented
}

// FenceLine is the line a block-local scan reads before the block's own bytes to stand where the
// reading of the whole body stands at the block's start: the fence characters alone, which hold
// no reference and declare nothing. It is empty where no fence is open and where an indented
// code block is: no one line enters an indented block, since each of its lines carries the
// indentation itself, so a reader that meets one reads the body whole instead. A rendered
// document holds no indented block open across a top-level block boundary - the renderer writes
// a code block as a fence - so no block-local scan of one meets that answer.
func (c CodeAt) FenceLine() string {
	if c.FenceChar == 0 {
		return ""
	}
	return strings.Repeat(string(c.FenceChar), c.FenceWidth)
}

// CodeAtOffsets is the code context a reading of body stands in at each of offsets, which must
// be ascending. An offset stands in a code block where that block began before it and has not
// ended there: the offset of the block's own opening line stands outside it, since the reading
// enters the block on that line, while every offset after that line's first byte and before the
// block's end stands inside it - the range codeRanges reads for the block (CodeRanges), its
// opening line included. As CodeRanges does, it drops one leading byte order mark before
// reading, and every offset still counts that mark's bytes in body.
//
// It walks the body once, allocating its answer and sink plus any container stack the walk
// needs. It keeps no range per code block, so asking after one offset does not allocate in
// proportion to the number of code blocks.
func CodeAtOffsets(body string, offsets []int) []CodeAt {
	if len(offsets) == 0 {
		return nil
	}
	unmarked, mark := WithoutLeadingMark(body)
	sink := codeCarrySink{offsets: offsets, at: make([]CodeAt, len(offsets)), mark: mark}
	walkCodeLines(unmarked, &sink)
	return sink.at
}

// codeCarrySink answers the offsets of CodeAtOffsets as the walk reports its code blocks, which
// it reports in order and never overlapping: the offsets standing before the block now reported
// are outside every block and keep the zero CodeAt, and those inside it take the context its
// opening line opened.
type codeCarrySink struct {
	offsets []int
	at      []CodeAt
	// next is the first offset no block has answered yet.
	next int
	// mark moves the walk's unmarked ranges into body's stored bytes without copying offsets.
	mark int
}

func (s *codeCarrySink) codeBlock(block CodeRange, opened CodeAt) {
	block.Start += s.mark
	block.End += s.mark
	for s.next < len(s.offsets) && s.offsets[s.next] <= block.Start {
		s.next++
	}
	for s.next < len(s.offsets) && s.offsets[s.next] < block.End {
		s.at[s.next] = opened
		s.next++
	}
}

func (s *codeCarrySink) paragraphEnds(int) {}

func (s *codeCarrySink) quotedParagraph(quotedLine) {}
