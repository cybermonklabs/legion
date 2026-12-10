package refs

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The heads of stored text that Dispatch sends a reader to draw with its references: a first
// line, an item's excerpt, a block's excerpt and a finding's. Each is cut where no reference
// crosses the cut (text.HeadRefs, text.HeadRefsOfPiece), so a mention, an address, a key or a
// `#id` is never half of itself where it is drawn: `CORE-12` of `CORE-1234` would be a working
// link to another issue. heads_test.go holds every other cut of Dispatch text to the reason it is
// none of these.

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
// server's, whose dashboard URLs are references (text.HeadRefs). It is an Inbox row's subject
// and its reply's first line, and an id prefix candidate's first line.
func FirstLine(body string, origins text.Origins) string {
	return FirstLineWithin(body, origins, firstLineRunes)
}

// FirstLineWithin is FirstLine cut to runes runes in place of firstLineRunes, for a surface whose
// own design gives its first line more room: a person's page shows 240 (api/person_nodes.go).
func FirstLineWithin(body string, origins text.Origins, runes int) string {
	return text.HeadRefs(contracts.FirstNonEmptyLine(body), runes, "…", origins)
}

// itemExcerpt is the head of an item's text shown beside an edge (Edges): its first excerptRunes
// runes, cut where no reference crosses the cut.
func itemExcerpt(body string, origins text.Origins) string {
	return text.HeadRefs(body, excerptRunes, "", origins)
}

// BlockExcerpt is a block's markdown as a mention it holds shows it and as the block's row stores
// it: its first BlockExcerptRunes runes, cut where no reference crosses the cut. The markdown is a
// piece of its owner's text, so a U+FEFF it starts with is its first character and is read as text
// (text.HeadRefsOfPiece): the mark a comment's or a message's body starts with, which its first
// block holds (itemblocks.Split), and the character a later block starts with alike. Every build
// serving the database reads a block's markdown so, so each cuts one block's stored excerpt alike.
func BlockExcerpt(markdown string, origins text.Origins) string {
	return text.HeadRefsOfPiece(markdown, BlockExcerptRunes, "", origins)
}

// findingExcerpt is the head of a finding's text shown in its place (resolvedNode.name): its first
// BlockExcerptRunes runes, cut where no reference crosses the cut, as BlockExcerpt cuts a block's.
// A finding's text is a whole text, read from the store, so a U+FEFF it starts with is a byte
// order mark, dropped before its references are read (text.HeadRefs), where a block's markdown is a
// piece whose leading U+FEFF is text.
func findingExcerpt(body string, origins text.Origins) string {
	return text.HeadRefs(body, BlockExcerptRunes, "", origins)
}
