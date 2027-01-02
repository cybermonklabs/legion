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

// LargeBlock is the most bytes of a block's stored text with which LargeBlocks leaves it out.
const LargeBlock = 16 << 10

// LargeBlocks counts the blocks of stored documents whose text is longer than LargeBlock. Same is how
// many of them the editor's copy reads and writes back with the same bytes, and Different how many with
// other bytes. Unwritten are those of a document that it does not write. Spellings counts the different
// ones by the names of the list, or, where the list does not explain one, by the signs around its first
// difference: a letter stands there as a, a digit as 0, and each other sign beyond ASCII as x.
type LargeBlocks struct {
	Blocks    int            `json:"blocks"`
	Same      int            `json:"same"`
	Different int            `json:"different"`
	Unwritten int            `json:"unwritten"`
	Spellings map[string]int `json:"spellings"`
}

func (l *LargeBlocks) add(ctx context.Context, editor doctext.Codec, markdown string) error {
	if len(markdown) <= LargeBlock {
		return nil
	}
	readings, err := editor.Read(ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}})
	if err != nil {
		return err
	}
	written := readings[0].Written
	for _, block := range readings[0].Source {
		index, err := strconv.Atoi(block.Path)
		stored := strings.TrimRight(markdown[block.From:block.To], "\r\n")
		if err != nil || len(stored) <= LargeBlock {
			continue
		}
		l.Blocks++
		if written == nil || index >= len(written.Starts) {
			l.Unwritten++
			continue
		}
		again := blockAt(written, index)
		if again == stored {
			l.Same++
			continue
		}
		l.Different++
		if names, ok := spelledBy(Spellings, stored, again); ok {
			for _, name := range names {
				l.Spellings[name]++
			}
			continue
		}
		l.Spellings[firstDifference(stored, again)]++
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
