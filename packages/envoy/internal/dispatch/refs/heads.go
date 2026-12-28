package refs

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

const firstLineRunes = 160

const excerptRunes = 240

const BlockExcerptRunes = 480

const itemExcerptWindow = excerptRunes + mentions.WindowRunes

// ItemExcerptWindowSQL is the part of body, a comment's or a message's text, that a read takes from
// the database: ItemExcerpt answers the same for it and for the whole text.
func ItemExcerptWindowSQL(body string) string {
	return `left(` + body + `, ` + strconv.Itoa(itemExcerptWindow) + `)`
}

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

func BlockExcerpt(markdown string, origins text.Origins) string {
	return mentions.HeadRefsOfPiece(markdown, BlockExcerptRunes, "", origins)
}

func findingExcerpt(body string, origins text.Origins) string {
	return mentions.HeadRefs(body, BlockExcerptRunes, "", origins)
}
