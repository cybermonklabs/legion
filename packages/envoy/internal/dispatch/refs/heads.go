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

func itemExcerptWindowSQL(body string) string {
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

// Title is the words that a list shows for a node of text: its first line, within as many characters as an
// excerpt holds and with "…" where the line goes on. piece is as FirstLineWithin answers it.
func Title(body string, origins text.Origins) (title string, piece bool) {
	return FirstLineWithin(body, origins, excerptRunes)
}

func (n resolvedNode) title(origins text.Origins) (title string, piece bool) {
	if n.named {
		return mentions.HeadRefs(n.text, excerptRunes, "…", origins), false
	}
	title, piece = Title(n.text, origins)
	return title, piece || n.piece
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
