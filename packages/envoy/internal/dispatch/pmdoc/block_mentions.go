package pmdoc

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// What a render records of each top-level block for the version's index (INFRA-7453's plan,
// section 8): the question blocks the block's own bytes declare, and the state the readers of a
// document's text stand in where the block begins, so an edit locates the mentions and the
// declarations of the blocks it touched and takes every other block's from here, with neither
// scan run over the whole document.
//
// The two readers carry little from one top-level block into the next: a render writes the blocks
// as `B0 "\n\n" B1 … "\n"` (Layout), and the blank line between two of them ends the paragraph
// above it, closes every container the block before it opened and finishes every code span. What
// is left is a fenced code block opened at the top level, which runs on until a line closes it and
// reads every reference under it as written in code (text/code.go), and the front matter the
// document's first block may open, under which no container opens at the document's level
// (frontMatterEnd). A block-local scan stands where the document's scan stands by reading the line
// that opened each of those before the block's own bytes.
//
// The plan has the layout keep each block's located mention candidates as well. It cannot here: a
// candidate is located against the server's origins (text.Origins), which RenderWithLayout is not
// given and a Layout, never modified once made, cannot be given later, and text exports no way to
// turn a raw reference into the Ref its own scan makes of it. So the layout keeps the state a
// block-local scan starts from, and Layout.Mentions locates each block's candidates from the
// block's own bytes, reading no block twice and no byte of a block it is not asked for.

// blockFence is a fenced code block open where a top-level block begins: the character its
// opening line was written with and how many of them it held, which is what a later line must
// hold at least as many of to close it (text's fenceOpener and closesFence). The zero blockFence
// is no fence open, which is every block of a document whose fences the renderer wrote itself:
// the renderer closes every fence it opens, so only text it writes as it stands
// (VerbatimTextCause) leaves one open.
type blockFence struct {
	char  byte
	width int32
}

// open reports whether a fence is open.
func (f blockFence) open() bool {
	return f.char != 0
}

// line is the line that opened the fence, which a block-local scan reads before a block's own
// bytes to stand where the document's scan stands at that block's start. It holds no reference
// and declares nothing: it is fence characters alone.
func (f blockFence) line() string {
	return strings.Repeat(string(f.char), int(f.width))
}

// blockCarry is what the readers of a document's text carry into one top-level block from the
// blocks before it: the fenced code block open at its start, and whether the front matter the
// document's first block opened is still open there, which no later `---` has closed
// (frontMatterEnd). The zero blockCarry is a block that reads its own bytes as the document reads
// them, which is every block of almost every document.
type blockCarry struct {
	fence       blockFence
	frontMatter bool
}

// carries reports whether the scan carries anything into the block.
func (c blockCarry) carries() bool {
	return c.fence.open() || c.frontMatter
}

// mentionText is the bytes text.Mentions reads of the top-level block whose own bytes are own,
// and how many of them stand before the block's own: the block's bytes behind the opening line of
// a fence open at its start, so the scan reads each reference in code exactly where the document's
// scan reads it. Every other block is read from its own bytes, with nothing allocated and nothing
// copied - the blank line before a block changes no reference of it, since a bare candidate at the
// block's first byte stands at the start of the text instead, which mentionStart allows alike.
func (c blockCarry) mentionText(own string) (string, int) {
	if !c.fence.open() {
		return own, 0
	}
	line := c.fence.line()
	return line + "\n" + own, len(line) + 1
}

// questionText is the bytes QuestionBlocks reads of the top-level block whose own bytes are own,
// first where the block opens the document: the block's bytes behind the `---` of front matter the
// document opened and nothing has closed, which keeps a container from opening at the document's
// level and which a `---` of this block's own closes here as it closes it there; behind the
// opening line of a fence open at the block's start, which hides what the block would otherwise
// declare; and behind a blank line where the block's own first line would open front matter, which
// only the document's first block does.
func (c blockCarry) questionText(own string, first bool) string {
	prefix := ""
	switch {
	case c.frontMatter:
		prefix = "---\n"
	case !first && frontMatterFence(firstLine(own)):
		prefix = "\n"
	}
	if c.fence.open() {
		prefix += c.fence.line() + "\n"
	}
	if prefix == "" {
		return own
	}
	return prefix + own
}

// after is what the readers carry out of the top-level block whose own bytes are own, first where
// it opens the document, which they entered in c. A block holding no fence run leaves the code
// state as it found it, so only a block that may open or close a fence is read for one.
func (c blockCarry) after(own string, first bool) blockCarry {
	out := blockCarry{fence: c.fence, frontMatter: frontMatterAfter(own, first, c.frontMatter)}
	if holdsFenceRun(own) {
		scan, _ := c.mentionText(own)
		out.fence = fenceLeftOpen(scan)
	}
	return out
}

// holdsFenceRun reports whether own holds three of a fence character in a row, which every line
// that opens or closes a fenced code block holds (text's fenceOpener and closesFence).
func holdsFenceRun(own string) bool {
	return strings.Contains(own, "```") || strings.Contains(own, "~~~")
}

// fenceLeftOpen is the fenced code block text's own scan leaves open at the end of body, whose
// first line opens the fence the scan entered body in, if any. It reads one line more than body:
// that line stands in code only while a fenced block opened at the top level holds it, since a
// block opened inside a list item or a quote ends where a line leaves that container and an
// indented block ends at a line carrying no indentation, and it is the one reading of where a code
// block ends that this package makes. The fence's character and width are read off the line the
// block it stands in opened on.
func fenceLeftOpen(body string) blockFence {
	probe := body + "\nZ"
	at := len(probe) - 1
	for _, found := range text.CodeRanges(probe) {
		if found.Block && found.Start <= at && at < found.End {
			return fenceOpenedOn(probe, found.Start)
		}
	}
	return blockFence{}
}

// fenceOpenedOn is the fence the line of body starting at start opens, or none where it opens
// none: the run of backticks or tildes after the line's indentation, which text's fenceOpener
// read as an opener where the code block it placed starts here.
func fenceOpenedOn(body string, start int) blockFence {
	end, _ := lineEnd(body, start)
	at := start
	for at < end && (body[at] == ' ' || body[at] == '\t') {
		at++
	}
	if at >= end || body[at] != '`' && body[at] != '~' {
		return blockFence{}
	}
	char, width := body[at], 0
	for at+width < end && body[at+width] == char {
		width++
	}
	if width < 3 {
		return blockFence{}
	}
	return blockFence{char: char, width: int32(width)}
}

// frontMatterAfter reports whether the front matter the document opened is still open past the
// top-level block whose own bytes are own, first where the block opens the document, open being
// whether it was open where the block begins: the document's first block opens it where its first
// line is `---` and any spaces or tabs, and the first later line that is the same closes it,
// wherever it stands (frontMatterEnd).
func frontMatterAfter(own string, first bool, open bool) bool {
	at := 0
	if first {
		end, next := lineEnd(own, 0)
		if !frontMatterFence(own[:end]) {
			return false
		}
		open, at = true, next
	}
	for open && at < len(own) {
		end, next := lineEnd(own, at)
		if frontMatterFence(own[at:end]) {
			return false
		}
		at = next
	}
	return open
}

// firstLine is the first line of body, its line feed and the carriage return before it left out.
func firstLine(body string) string {
	end, _ := lineEnd(body, 0)
	return body[:end]
}

// lineEnd is where the line of body starting at offset ends, the carriage return of a `\r\n` left
// out, and where the next line starts, as QuestionBlocks reads lines (strings.Split on "\n" with
// each line's `\r` trimmed).
func lineEnd(body string, offset int) (end, next int) {
	found := strings.IndexByte(body[offset:], '\n')
	if found < 0 {
		return len(body), len(body)
	}
	end = offset + found
	if end > offset && body[end-1] == '\r' {
		return end - 1, end + 1
	}
	return end, end + 1
}

// blockCarried is what the scan carries into one top-level block, kept under the block's index
// for the blocks it carries anything into: almost every document holds none.
type blockCarried struct {
	block int32
	carry blockCarry
}

// blockQuestion is one question block a top-level block's own bytes declare (QuestionBlocks),
// kept under the block's index: the declarations of a document stand here in document order, and
// a document that declares none holds none.
type blockQuestion struct {
	block    int32
	question QuestionBlock
}

// recordCarry records what the scan carries into top-level block index, whose own bytes are own,
// and the question blocks the block declares there, and answers what the scan carries out of it.
func (l *Layout) recordCarry(index int, carry blockCarry, own string) blockCarry {
	if carry.carries() {
		l.carried = append(l.carried, blockCarried{block: int32(index), carry: carry})
	}
	for _, question := range QuestionBlocks(carry.questionText(own, index == 0)) {
		l.questions = append(l.questions, blockQuestion{block: int32(index), question: question})
	}
	return carry.after(own, index == 0)
}

// carryScan takes old block old's question blocks and the state the scan stands in where it
// begins into the new layout, under index, markdown being the block's own bytes, and leaves the
// splice standing at the state after the block. Where the splice stands at the state the render
// recorded there and the block's place as the document's first is the one it had, the block
// declares what it declared and leaves behind what it left, and nothing is read again; where a
// block the change rendered left another state behind, the block is read again, and so is each
// block after it until one stands at the state its own render recorded (INFRA-7453's plan,
// section 8).
func (s *splicer) carryScan(old, index int, markdown string) {
	if s.scan == s.l.carriedAt(old) && (old == 0) == (index == 0) {
		if s.scan.carries() {
			s.next.carried = append(s.next.carried, blockCarried{block: int32(index), carry: s.scan})
		}
		for _, declared := range s.l.questions {
			if declared.block == int32(old) {
				s.next.questions = append(s.next.questions, blockQuestion{block: int32(index), question: declared.question})
			}
		}
		s.scan = s.l.carriedAfter(old, markdown)
		return
	}
	s.scan = s.next.recordCarry(index, s.scan, markdown)
}

// carriedAt is what the scan carries into top-level block index, as the render that wrote the
// block recorded it: nothing for the blocks the render carried nothing into (carried).
func (l *Layout) carriedAt(index int) blockCarry {
	for _, carried := range l.carried {
		if carried.block > int32(index) {
			break
		}
		if carried.block == int32(index) {
			return carried.carry
		}
	}
	return blockCarry{}
}

// carriedAfter is what the scan carries out of top-level block index, whose own bytes are own: the
// state the render recorded at the block after it, and for the document's last block what the
// block's own bytes leave.
func (l *Layout) carriedAfter(index int, own string) blockCarry {
	if index+1 < len(l.ends) {
		return l.carriedAt(index + 1)
	}
	return l.carriedAt(index).after(own, index == 0)
}

// QuestionBlocks is every question block the document l was recorded with declares, in document
// order and the first of each id, which is QuestionBlocks of the whole markdown: the union of the
// declarations the render that wrote each top-level block read of that block's bytes, with no
// block read again.
func (l *Layout) QuestionBlocks() []QuestionBlock {
	if l == nil || len(l.questions) == 0 {
		return nil
	}
	blocks := make([]QuestionBlock, 0, len(l.questions))
	seen := make(map[string]struct{}, len(l.questions))
	for _, declared := range l.questions {
		if _, found := seen[declared.question.ID]; found {
			continue
		}
		seen[declared.question.ID] = struct{}{}
		blocks = append(blocks, declared.question)
	}
	return blocks
}

// Mentions is every mention markdown holds, the rendering l was recorded with, as
// text.Mentions(markdown, origins, resolver) reads them over the whole of it: the union of the
// candidates each top-level block's own bytes hold, each located and resolved by a scan of that
// block alone from the state the render recorded at the block's start, with their offsets in the
// document, in document order. The resolver is asked by each block's scan for what that block
// holds, which is at most what one scan of the whole markdown asks it for, and every error of its
// is returned.
//
// It is the whole document's scan here, so it reads every block; an index that reads the blocks a
// write derived scans those blocks alone, each from the state kept for it (carriedAt). A layout
// that was not recorded with this markdown reads it whole, as Layout.Measure measures it whole.
func (l *Layout) Mentions(markdown string, origins text.Origins, resolver text.Resolver) ([]text.Located, error) {
	if l == nil || len(l.ends) == 0 || int(l.ends[len(l.ends)-1]) > len(markdown) {
		return text.Mentions(markdown, origins, resolver)
	}
	located := []text.Located{}
	at := 0
	for index := range l.ends {
		var carry blockCarry
		carry, at = l.carriedFrom(at, index)
		start := l.start(index)
		scan, prefix := carry.mentionText(markdown[start:l.ends[index]])
		found, err := text.Mentions(scan, origins, resolver)
		if err != nil {
			return nil, err
		}
		for _, mention := range found {
			mention.Offset += start - prefix
			located = append(located, mention)
		}
	}
	return located, nil
}

// carriedFrom is what the scan carries into top-level block index and the place in l.carried to
// read the next block's from: the records are kept in block order and every reader walks the
// blocks in that order, so each is found in one step.
func (l *Layout) carriedFrom(at, index int) (blockCarry, int) {
	for at < len(l.carried) && l.carried[at].block < int32(index) {
		at++
	}
	if at < len(l.carried) && l.carried[at].block == int32(index) {
		return l.carried[at].carry, at + 1
	}
	return blockCarry{}, at
}
