package textparts

import (
	"strings"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// Inside answers the parts to read of a typed block whose first line and closing line stay, for a
// part of Changed that is exactly that block. stored and next are the block's text, from its first
// line to its closing line, and blocks are the blocks that stand in stored. The parts are as Changed
// answers them, a line feed after the last block included. What follows that line feed is the same in
// both texts, and a reader of the last block adds all of it: empty lines can end a block of code.
// ok is false where the whole block must be read.
func Inside(stored string, blocks []Block, next string) (parts []Part, ok bool) {
	if len(blocks) == 0 || !strings.HasPrefix(stored, ":::") {
		return nil, false
	}
	first, last := blocks[0].Start, blocks[len(blocks)-1].End
	head, foot := stored[:first], stored[last:]
	if !strings.HasSuffix(head, "\n") || !strings.HasPrefix(foot, "\n") || len(next) < len(head)+len(foot) ||
		!strings.HasPrefix(next, head) || !strings.HasSuffix(next, foot) {
		return nil, false
	}
	text := next[first:len(next)-len(foot)] + "\n"
	if blank(text) || closesAround(text, dispatchtext.ColonRun(stored)) {
		return nil, false
	}
	inner := make([]Block, len(blocks))
	for index, block := range blocks {
		inner[index] = Block{Range: Range{block.Start - first, block.End - first}, Kind: block.Kind}
	}
	parts, whole := Changed(stored[first:last]+"\n", inner, text)
	if whole != "" {
		return nil, false
	}
	for index, part := range parts {
		parts[index] = Part{
			Stored: Range{part.Stored.Start + first, part.Stored.End + first},
			New:    Range{part.New.Start + first, part.New.End + first},
		}
	}
	return parts, true
}

func closesAround(text string, size int) bool {
	for line := range strings.Lines(text) {
		if dispatchtext.ClosingColons(line) >= size {
			return true
		}
	}
	return false
}
