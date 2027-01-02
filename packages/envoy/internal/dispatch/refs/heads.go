package refs

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// FirstLineRunes is how long the first line of a text is shown.
const FirstLineRunes = 160

const excerptRunes = 240

const BlockExcerptRunes = 480

const itemExcerptWindow = excerptRunes + mentions.WindowRunes

func itemExcerptWindowSQL(body string) string {
	return `left(` + body + `, ` + strconv.Itoa(itemExcerptWindow) + `)`
}

func FirstLine(body string, origins text.Origins) (line string, piece bool) {
	return FirstLineWithin(body, origins, FirstLineRunes)
}

func FirstLineWithin(body string, origins text.Origins, runes int) (line string, piece bool) {
	cut := FirstLineCut(body, runes)
	return cut.Head(origins), cut.Piece
}

// FirstLineCut is the first line of body, to cut to runes.
func FirstLineCut(body string, runes int) mentions.Cut {
	rest, mark := text.WithoutLeadingMark(body)
	line := contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		return mentions.Cut{Text: line, Limit: runes, Ellipsis: "…", Piece: true}
	}
	return mentions.Cut{Text: body[:mark+len(line)], Limit: runes, Ellipsis: "…"}
}

func firstLineOfPiece(piece string, origins text.Origins) string {
	return mentions.HeadRefsOfPiece(contracts.FirstNonEmptyLine(piece), FirstLineRunes, "…", origins)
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
