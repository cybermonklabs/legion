package compare

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// LargeBlock is the fewest bytes of a block's stored text with which LargeBlocks counts it.
const LargeBlock = 1 << 10

var blockSizes = []int{LargeBlock, 4 << 10, 16 << 10, 32 << 10, 128 << 10}

// LargeBlocks counts the blocks of stored documents from LargeBlock bytes, each in the row of its size.
// Spellings counts the ones that the editor's copy writes with other bytes by the names of the list, or,
// where the list does not explain one, by the signs around its first difference: a letter stands there
// as a, a digit as 0, and each other sign beyond ASCII as x.
type LargeBlocks struct {
	Sizes     []SizedBlocks  `json:"sizes"`
	Spellings map[string]int `json:"spellings"`
}

// SizedBlocks counts the blocks with From bytes or more and fewer than the From of the next row. Same is
// how many of them the editor's copy reads and writes back with the same bytes, and Unwritten how many
// stand in a document that it does not write.
type SizedBlocks struct {
	From      int `json:"fromBytes"`
	Blocks    int `json:"blocks"`
	Same      int `json:"same"`
	Unwritten int `json:"unwritten"`
}

func newLargeBlocks() LargeBlocks {
	counted := LargeBlocks{Sizes: make([]SizedBlocks, len(blockSizes)), Spellings: map[string]int{}}
	for index, from := range blockSizes {
		counted.Sizes[index].From = from
	}
	return counted
}

func (l *LargeBlocks) add(ctx context.Context, editor doctext.Codec, markdown string) error {
	if len(markdown) < LargeBlock {
		return nil
	}
	readings, err := editor.Read(ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}})
	if err != nil {
		return err
	}
	written := readings[0].Written
	for _, block := range readings[0].Source {
		index, err := strconv.Atoi(block.Path)
		if err != nil {
			continue
		}
		stored := strings.TrimRight(markdown[block.From:block.To], "\r\n")
		size := len(l.Sizes) - 1
		for size >= 0 && len(stored) < l.Sizes[size].From {
			size--
		}
		if size < 0 {
			continue
		}
		counted := &l.Sizes[size]
		counted.Blocks++
		if written == nil || index >= len(written.Starts) {
			counted.Unwritten++
			continue
		}
		again := blockAt(written, index)
		if again == stored {
			counted.Same++
			continue
		}
		names, ok := spelledBy(Spellings, stored, again)
		if !ok {
			names = []string{firstDifference(stored, again)}
		}
		for _, name := range names {
			l.Spellings[name]++
		}
	}
	return nil
}

func blockAt(written *doctext.Writing, index int) string {
	from, to := written.Starts[index], len(written.Markdown)
	for _, next := range written.Starts[index+1:] {
		if next >= from {
			to = next
			break
		}
	}
	return strings.TrimRight(written.Markdown[max(from, 0):to], "\n")
}

func firstDifference(stored, written string) string {
	at := 0
	for at < min(len(stored), len(written)) && stored[at] == written[at] {
		at++
	}
	for at > 0 && !utf8.RuneStart(stored[at-1]) {
		at--
	}
	return fmt.Sprintf("%q as %q", signsAround(stored, at), signsAround(written, at))
}

const signsAfter = 3

func signsAround(text string, at int) string {
	_, before := utf8.DecodeLastRuneInString(text[:at])
	signs := 0
	var around strings.Builder
	for _, sign := range text[at-before:] {
		if signs++; signs > 1+signsAfter {
			break
		}
		switch {
		case unicode.IsLetter(sign):
			sign = 'a'
		case unicode.IsDigit(sign):
			sign = '0'
		case sign >= utf8.RuneSelf:
			sign = 'x'
		}
		around.WriteRune(sign)
	}
	return around.String()
}
