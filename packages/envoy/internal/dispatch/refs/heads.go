package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// The heads of stored text that Dispatch sends a reader to draw with its references: a first
// line, an item's excerpt, a block's excerpt and a finding's. Each is cut where no reference
// crosses the cut (mentions.HeadRefs, mentions.HeadRefsOfPiece), so a mention, an address, a key
// or a `#id` is never half of itself where it is drawn: `CORE-12` of `CORE-1234` would be a
// working link to another issue. heads_test.go holds every other cut of Dispatch text to the
// reason it is none of these.

// firstLineRunes bounds a first line, its ellipsis included: the bound contracts.OneLineSummary
// cuts a line to.
const firstLineRunes = 160

// excerptRunes bounds the head of an item's text shown beside an edge.
const excerptRunes = 240

// BlockExcerptRunes bounds the containing block a document mention's excerpt shows.
const BlockExcerptRunes = 480

// FirstLine is the line a person reads to tell one text from another: its first line that holds
// more than whitespace (contracts.FirstNonEmptyLine), cut to firstLineRunes runes with `…` as
// contracts.OneLineSummary cuts it, but where no reference crosses the cut; origins are the
// server's, whose dashboard URLs are references. It is an Inbox row's subject and its reply's
// first line, a person page row's title, and an id prefix candidate's first line. It answers the
// engine's error where the engine reads no syntax of the line.
//
// body is a whole text, so the line is chosen as the browser reads body: after the one U+FEFF, a
// byte order mark, that body may start with is dropped (plain.WithoutLeadingMark). A body of the
// mark, a blank line and "Ship it" shows "Ship it"; a second mark is the first line's text.
//
// piece reports whether the line starts past the first byte behind that mark, which is body's
// first byte where body starts with no mark. A line at that byte is answered with the mark still
// ahead of it and cut as the whole text it starts (mentions.HeadRefs), which drops one leading
// U+FEFF before reading references, so the read of its tree drops that one mark and no other: the
// line without the mark, read as a whole text, would lose a second mark it starts with. Every
// other line is cut as a piece (mentions.HeadRefsOfPiece), whose leading U+FEFF is text. The
// display tree must use the same rule, reading a piece through pmdoc.PieceMarkdown. The caller
// keeps piece beside the line in a `json:"-"` field until that read: Candidate.FirstLinePiece,
// displaymodel.MyReplyRow.SubjectPiece or the person page row's TitlePiece
// (api/person_nodes.go). A caller that reads no tree discards piece.
func FirstLine(body string, origins text.Origins) (line string, piece bool, err error) {
	return FirstLineWithin(body, origins, firstLineRunes)
}

// FirstLineWithin is FirstLine cut to runes runes in place of firstLineRunes, for a surface whose
// own design gives its first line more room: a person's page shows 240 (api/person_nodes.go).
func FirstLineWithin(body string, origins text.Origins, runes int) (line string, piece bool, err error) {
	rest, mark := plain.WithoutLeadingMark(body)
	line = contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		line, err = mentions.HeadRefsOfPiece(line, runes, "…", origins)
		return line, true, err
	}
	line, err = mentions.HeadRefs(body[:mark+len(line)], runes, "…", origins)
	return line, false, err
}

// firstLineOfPiece is FirstLine of piece, a text cut from inside another and read alone - a
// document block's text (blockCandidate) - whose first line is a piece wherever it stands in
// piece, its first byte included, so a U+FEFF it starts with is its first character
// (mentions.HeadRefsOfPiece), as BlockExcerpt reads the same text.
func firstLineOfPiece(piece string, origins text.Origins) (string, error) {
	return mentions.HeadRefsOfPiece(contracts.FirstNonEmptyLine(piece), firstLineRunes, "…", origins)
}

// itemExcerpt is the head of an item's text shown beside an edge (Edges): its first excerptRunes
// runes, cut where no reference crosses the cut.
func itemExcerpt(body string, origins text.Origins) (string, error) {
	return mentions.HeadRefs(body, excerptRunes, "", origins)
}

// BlockExcerpt is a block's markdown as a mention it holds shows it and as the block's row stores
// it: its first BlockExcerptRunes runes, cut where no reference crosses the cut. The markdown is a
// piece of its owner's text, so a U+FEFF it starts with is its first character and is read as text
// (mentions.HeadRefsOfPiece): the mark a comment's or a message's body starts with, which its first
// block holds (itemblocks.Split), and the character a later block starts with alike. Every build
// serving the database reads a block's markdown so, so each cuts one block's stored excerpt alike.
func BlockExcerpt(markdown string, origins text.Origins) (string, error) {
	return mentions.HeadRefsOfPiece(markdown, BlockExcerptRunes, "", origins)
}

// findingExcerpt is the head of a finding's text shown in its place (resolvedNode.name): its first
// BlockExcerptRunes runes, cut where no reference crosses the cut, as BlockExcerpt cuts a block's.
// A finding's text is a whole text, read from the store, so a U+FEFF it starts with is a byte
// order mark, dropped before its references are read (mentions.HeadRefs), where a block's markdown
// is a piece whose leading U+FEFF is text.
func findingExcerpt(body string, origins text.Origins) (string, error) {
	return mentions.HeadRefs(body, BlockExcerptRunes, "", origins)
}
