package pmdoc

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// What a render records of each top-level block for the version's index:
// the question blocks the block's own bytes declare, and the state the readers of a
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
// Located mention candidates depend on the server's origins (text.Origins), which
// RenderWithLayout does not receive. A Layout is immutable once recorded, so it retains only
// the state a block-local scan starts from. Layout.Mentions locates each block's candidates
// from that block's bytes using the caller's origins, reading no block twice.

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
// blocks before it: the fenced code block open at its start, as each reader reads one, and
// whether the front matter the document's first block opened is still open there, which no later
// `---` has closed (frontMatterEnd). The two readers keep a fence each, since they read a closed
// first front matter apart: the mention scan (mentions.Mentions) reads `~~~` inside
// `---\n~~~\n---` as a fence it carries on to the document's end, while QuestionBlocks reads no
// line of front matter as markdown and finds the ask right after it. So fence is the mention
// scan's and questionFence the question reader's, each read by that reader's own rules. The zero
// blockCarry is a block that reads its own bytes as the document reads them, which is every block
// of almost every document.
type blockCarry struct {
	fence         blockFence
	questionFence blockFence
	frontMatter   bool
}

// carries reports whether the scan carries anything into the block.
func (c blockCarry) carries() bool {
	return c.fence.open() || c.questionFence.open() || c.frontMatter
}

// mentionText is the bytes mentions.Mentions reads of the top-level block whose own bytes are own,
// and how many of them stand before the block's own: the block's bytes behind the opening line of
// a fence open at its start, so the scan reads each reference in code exactly where the document's
// scan reads it. Every other block is read from its own bytes, except that a later block
// starting with U+FEFF gets a blank line before it: that character is text there, not the byte
// order mark a whole-text scan drops. A bare candidate at any other block's first byte stands
// at the start of the text instead, which mentionStart allows alike.
func (c blockCarry) mentionText(own string, first bool) (string, int) {
	if !c.fence.open() {
		if !first {
			piece := PieceMarkdown(own)
			return piece, len(piece) - len(own)
		}
		return own, 0
	}
	line := c.fence.line()
	return line + "\n" + own, len(line) + 1
}

// questionText is the bytes QuestionBlocks reads of the top-level block whose own bytes are own,
// first where the block opens the document: the block's bytes behind the `---` of front matter the
// document opened and nothing has closed, which keeps a container from opening at the document's
// level and which a `---` of this block's own closes here as it closes it there; behind the
// opening line of a fence the question reader holds open at the block's start (questionFence),
// which hides what the block would otherwise declare; and behind a blank line where the block's
// own first line would open front matter, which only the document's first block does.
func (c blockCarry) questionText(own string, first bool) string {
	prefix := ""
	switch {
	case c.frontMatter:
		prefix = "---\n"
	case !first && (frontMatterFence(firstLine(own)) || strings.HasPrefix(own, text.ByteOrderMark)):
		prefix = "\n"
	}
	if c.questionFence.open() {
		prefix += c.questionFence.line() + "\n"
	}
	if prefix == "" {
		return own
	}
	return prefix + own
}

// after is what the readers carry out of the top-level block whose own bytes are own, first where
// it opens the document, which they entered in c. A block holding no fence run leaves each code
// state as it found it, so only a block that may open or close a fence is read for one, by each
// reader from the text it reads of the block.
func (c blockCarry) after(own string, first bool) blockCarry {
	out := blockCarry{fence: c.fence, questionFence: c.questionFence, frontMatter: frontMatterAfter(own, first, c.frontMatter)}
	if holdsFenceRun(own) {
		scan, _ := c.mentionText(own, first)
		out.fence = fenceLeftOpen(scan)
		out.questionFence = questionFenceLeftOpen(c.questionText(own, first))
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
	end, _ := mentionLineEnd(body, start)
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
		own, _ = text.WithoutLeadingMark(own)
		end, next := mentionLineEnd(own, 0)
		if !frontMatterFence(own[:end]) {
			return false
		}
		open, at = true, next
	}
	for open && at < len(own) {
		end, next := mentionLineEnd(own, at)
		if frontMatterFence(own[at:end]) {
			return false
		}
		at = next
	}
	return open
}

// firstLine is the first line of body, its line feed and the carriage return before it left out.
func firstLine(body string) string {
	end, _ := mentionLineEnd(body, 0)
	return body[:end]
}

// mentionLineEnd is where the line of body starting at offset ends, the carriage return of a `\r\n` left
// out, and where the next line starts, as QuestionBlocks reads lines (strings.Split on "\n" with
// each line's `\r` trimmed).
func mentionLineEnd(body string, offset int) (end, next int) {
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
func (records *blockRecords) recordCarry(index int, carry blockCarry, own string) blockCarry {
	if carry.carries() {
		records.carried = append(records.carried, blockCarried{block: int32(index), carry: carry})
	}
	for _, question := range QuestionBlocks(carry.questionText(own, index == 0)) {
		records.questions = append(records.questions, blockQuestion{block: int32(index), question: question})
	}
	return carry.after(own, index == 0)
}

// carryScan takes old block old's question blocks and the state the scan stands in where it
// begins into the new layout, under index, markdown being the block's own bytes, and leaves the
// splice standing at the state after the block. Where the splice stands at the state the render
// recorded there and the block's place as the document's first is the one it had, the block
// declares what it declared and leaves behind what it left, and nothing is read again; where a
// block the change rendered left another state behind, the block is read again, and so is each
// block after it until one stands at the state its own render recorded.
func (s *splicer) carryScan(old, index int, markdown string) {
	if s.scan == s.carriedAt(old) && (old == 0) == (index == 0) {
		if s.scan.carries() {
			s.records.carried = append(s.records.carried, blockCarried{block: int32(index), carry: s.scan})
		}
		for _, declared := range takeBlock(s.old.questions, &s.atQuestions, func(record blockQuestion) int32 { return record.block }, old) {
			s.records.questions = append(s.records.questions, blockQuestion{block: int32(index), question: declared.question})
		}
		if old+1 < len(s.l.ends) {
			s.scan = s.carriedAt(old + 1)
		} else {
			s.scan = s.scan.after(markdown, old == 0)
		}
		return
	}
	s.scan = s.records.recordCarry(index, s.scan, markdown)
}

// carriedAt walks the sparse records in old-block order, including the next block
// whose starting state carryScan reads after carrying a kept block.
func (s *splicer) carriedAt(index int) blockCarry {
	for s.atCarried < len(s.old.carried) && s.old.carried[s.atCarried].block < int32(index) {
		s.atCarried++
	}
	if s.atCarried < len(s.old.carried) && s.old.carried[s.atCarried].block == int32(index) {
		return s.old.carried[s.atCarried].carry
	}
	return blockCarry{}
}

// carriedAt is what the scan carries into top-level block index, as the render that wrote the
// block recorded it: nothing for the blocks the render carried nothing into (carried). A scan
// reads it only where l's records are measured (scanFrom).
func (l *Layout) carriedAt(index int) blockCarry {
	carried := l.recorded().carried
	at, found := slices.BinarySearchFunc(carried, int32(index), func(held blockCarried, block int32) int {
		return int(held.block - block)
	})
	if !found {
		return blockCarry{}
	}
	return carried[at].carry
}

// QuestionBlocks is every question block the document l was recorded with declares, in document
// order and the first of each id, which is QuestionBlocks of the whole markdown: the union of the
// declarations the measure of each top-level block read of that block's bytes, with no block read
// again. ok is false where l is nil or its records are not measured (MeasureBlocks), and the
// caller reads the markdown itself.
func (l *Layout) QuestionBlocks() (blocks []QuestionBlock, ok bool) {
	records := l.measuredRecords()
	if records == nil {
		return nil, false
	}
	if len(records.questions) == 0 {
		return nil, true
	}
	blocks = make([]QuestionBlock, 0, len(records.questions))
	seen := make(map[string]struct{}, len(records.questions))
	for _, declared := range records.questions {
		if _, found := seen[declared.question.ID]; found {
			continue
		}
		seen[declared.question.ID] = struct{}{}
		blocks = append(blocks, declared.question)
	}
	return blocks, true
}

// Mentions is every mention markdown holds, the rendering l was recorded with, as
// mentions.Mentions(markdown, origins, resolver) reads them over the whole of it: the union of the
// candidates each top-level block's own bytes hold, each located and resolved by a scan of that
// block alone from the state the render recorded at the block's start, with their offsets in the
// document, in document order. The resolver is asked by each block's scan for what that block
// holds, which is at most what one scan of the whole markdown asks it for, and every error of its
// is returned. A nil or empty layout, one whose records are not measured (MeasureBlocks), or
// markdown shorter than its recorded blocks, is scanned whole. Otherwise the caller must supply
// the rendering this layout describes.
func (l *Layout) Mentions(markdown string, origins text.Origins, resolver mentions.Resolver) ([]text.Located, error) {
	if l == nil || len(l.ends) == 0 || !l.BlocksMeasured() || int(l.ends[len(l.ends)-1]) > len(markdown) {
		return mentions.Mentions(markdown, origins, resolver)
	}
	located, _, err := l.MentionsIn(markdown, 0, len(l.ends)-1, origins, resolver)
	return located, err
}

// MentionsIn is the mentions the top-level blocks first to scannedLast of markdown hold, the
// rendering l was recorded with: exactly the mentions mentions.Mentions finds in those blocks'
// bytes over the whole markdown, at their offsets there, in document order, which is what a
// version's index needs of the blocks a write derived while it keeps every other block's stored
// rows.
// Its work and what it allocates are in proportion to the bytes of the blocks it scans.
//
// It scans blocks first to last, each from the state the one before it leaves and the first from
// the state the render recorded at its start (carriedAt), and then goes on block by block while
// the state a block leaves differs from the state the record of the block after it holds: a block
// the scan now stands in another state at reads otherwise than it was recorded, so its mentions
// are the scan's too. scannedLast is the last block it read, which is last where the records of
// the blocks after it are the ones its markdown makes, and first-1 where it read none: l holds no
// such range of blocks, or markdown is not the rendering it was recorded with.
func (l *Layout) MentionsIn(markdown string, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error) {
	index, carry, ok := l.scanFrom(markdown, first, last)
	if !ok {
		return nil, first - 1, nil
	}
	located := []text.Located{}
	for {
		start, own := l.start(index), l.blockMarkdown(markdown, index)
		scan, prefix := carry.mentionText(own, index == 0)
		found, err := mentions.Mentions(scan, origins, resolver)
		if err != nil {
			return nil, first - 1, err
		}
		for _, mention := range found {
			mention.Offset += start - prefix
			located = append(located, mention)
		}
		if carry = carry.after(own, index == 0); l.scanned(index, last, carry) {
			return located, index, nil
		}
		index++
	}
}

// QuestionBlocksIn is the question blocks the top-level blocks first to scannedLast of markdown
// declare, in document order and the first of each id: what QuestionBlocks of the whole markdown
// reads in those blocks' lines. It reads the blocks MentionsIn reads, from the same states and
// for the same reason, and scannedLast is MentionsIn's.
func (l *Layout) QuestionBlocksIn(markdown string, first, last int) ([]QuestionBlock, int) {
	index, carry, ok := l.scanFrom(markdown, first, last)
	if !ok {
		return nil, first - 1
	}
	var blocks []QuestionBlock
	var seen map[string]struct{}
	for {
		own := l.blockMarkdown(markdown, index)
		for _, question := range QuestionBlocks(carry.questionText(own, index == 0)) {
			if _, found := seen[question.ID]; found {
				continue
			}
			if seen == nil {
				seen = map[string]struct{}{}
			}
			seen[question.ID] = struct{}{}
			blocks = append(blocks, question)
		}
		if carry = carry.after(own, index == 0); l.scanned(index, last, carry) {
			return blocks, index
		}
		index++
	}
}

// scanFrom is where a scan of the top-level blocks first to last begins: that block, the state
// the render recorded at its start, and false where l reads no such range - it records no block,
// its records are not measured (MeasureBlocks), markdown is not the rendering it was recorded
// with, or the range is not one of its blocks.
func (l *Layout) scanFrom(markdown string, first, last int) (int, blockCarry, bool) {
	if l == nil || len(l.ends) == 0 || !l.BlocksMeasured() || int(l.ends[len(l.ends)-1]) > len(markdown) ||
		first < 0 || last < first || last >= len(l.ends) {
		return 0, blockCarry{}, false
	}
	return first, l.carriedAt(first), true
}

// scanned reports whether a scan that has just read top-level block index, leaving it in carry,
// has read every block it must: block last, and then each block the scan no longer stands at the
// recorded state of.
func (l *Layout) scanned(index, last int, carry blockCarry) bool {
	return index >= last && (index+1 >= len(l.ends) || carry == l.carriedAt(index+1))
}

// blockMarkdown is the own bytes of top-level block index of markdown, the rendering l was
// recorded with.
func (l *Layout) blockMarkdown(markdown string, index int) string {
	return markdown[l.start(index):l.ends[index]]
}
