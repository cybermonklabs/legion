package refs

import (
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

const firstLineRunes = 160

const excerptRunes = 240

// The extra rune tells HeadRefs whether the body continues beyond its lookahead.
const itemExcerptWindowRunes = excerptRunes + mentions.LongestWholeReferenceRunes + 1

const BlockExcerptRunes = 480

func FirstLine(body string, origins text.Origins) (line string, piece bool) {
	return FirstLineWithin(body, origins, firstLineRunes)
}

func FirstLineWithin(body string, origins text.Origins, runes int) (line string, piece bool) {
	rest, mark := text.WithoutLeadingMark(body)
	line = contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		return mentions.HeadRefsOfPiece(line, runes, "…", origins), true
	}
	return mentions.HeadRefs(body[:mark+len(line)], runes, "…", origins), false
}

func firstLineOfPiece(piece string, origins text.Origins) string {
	return mentions.HeadRefsOfPiece(contracts.FirstNonEmptyLine(piece), firstLineRunes, "…", origins)
}

func ItemExcerpt(body string, origins text.Origins) string {
	return mentions.HeadRefs(body, excerptRunes, "", origins)
}

// ExcerptWindowCut is whether text, a comment's or a message's body as the references read loads
// it, may be cut short of the whole body: the loader reads its first itemExcerptWindowRunes runes.
func ExcerptWindowCut(text string) bool {
	return utf8.RuneCountInString(text) >= itemExcerptWindowRunes
}

func BlockExcerpt(markdown string, origins text.Origins) string {
	return mentions.HeadRefsOfPiece(markdown, BlockExcerptRunes, "", origins)
}

func findingExcerpt(body string, origins text.Origins) string {
	return mentions.HeadRefs(body, BlockExcerptRunes, "", origins)
}
