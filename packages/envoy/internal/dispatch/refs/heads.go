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

// FirstLineCut is the first line of body, to cut to runes.
func FirstLineCut(body string, runes int) mentions.Cut {
	rest, mark := text.WithoutLeadingMark(body)
	line := contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		return mentions.Cut{Text: line, Limit: runes, Ellipsis: "…", Piece: true}
	}
	return mentions.Cut{Text: body[:mark+len(line)], Limit: runes, Ellipsis: "…"}
}

func ItemExcerpt(body string, origins text.Origins) string { return itemCut(body).Head(origins) }

func itemCut(body string) mentions.Cut { return mentions.Cut{Text: body, Limit: excerptRunes} }

func BlockExcerpt(markdown string, origins text.Origins) string {
	return BlockCut(markdown).Head(origins)
}

// BlockCut is the Markdown of a block, to cut to the length of a block's excerpt.
func BlockCut(markdown string) mentions.Cut {
	return mentions.Cut{Text: markdown, Limit: BlockExcerptRunes, Piece: true}
}

func findingCut(body string) mentions.Cut { return mentions.Cut{Text: body, Limit: BlockExcerptRunes} }
