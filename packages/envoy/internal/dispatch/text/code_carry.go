package text

import "strings"

// CodeAt is the code-block context open at one byte offset.
type CodeAt struct {
	FenceChar byte
	FenceWidth int
	Indented bool
}

// InCode reports whether an offset stands in a fenced or indented code block.
func (c CodeAt) InCode() bool { return c.FenceChar != 0 || c.Indented }

// FenceLine reproduces the fence needed to enter this context in a local scan.
func (c CodeAt) FenceLine() string {
	if c.FenceChar == 0 {
		return ""
	}
	return strings.Repeat(string(c.FenceChar), c.FenceWidth)
}

// CodeAtOffsets reads ascending offsets with the same code-block walk as CodeRanges.
// An opening line's first byte is outside the context that line opens.
func CodeAtOffsets(body string, offsets []int) []CodeAt {
	if len(offsets) == 0 {
		return nil
	}
	unmarked, mark := WithoutLeadingMark(body)
	sink := codeCarrySink{offsets: offsets, at: make([]CodeAt, len(offsets)), mark: mark}
	walkCodeLines(unmarked, &sink)
	return sink.at
}

type codeCarrySink struct {
	offsets []int
	at []CodeAt
	next, mark int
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
