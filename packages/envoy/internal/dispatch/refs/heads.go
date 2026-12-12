package refs

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The heads of stored text that Dispatch sends a reader to draw with its references: a first
// line, an item's excerpt and a block's excerpt. Each is cut where no reference crosses the cut
// (mentions.HeadRefs), so a mention, an address, a key or a `#id` is never half of itself where it is
// drawn: `CORE-12` of `CORE-1234` would be a working link to another issue. heads_test.go holds
// every other cut of Dispatch text to the reason it is none of these.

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
// server's, whose dashboard URLs are references (mentions.HeadRefs). It is an Inbox row's subject
// and its reply's first line, and an id prefix candidate's first line. It answers the engine's
// error where the engine reads no syntax of the line.
func FirstLine(body string, origins text.Origins) (string, error) {
	return FirstLineWithin(body, origins, firstLineRunes)
}

// FirstLineWithin is FirstLine cut to runes runes in place of firstLineRunes, for a surface whose
// own design gives its first line more room: a person's page shows 240 (api/person_nodes.go).
func FirstLineWithin(body string, origins text.Origins, runes int) (string, error) {
	return mentions.HeadRefs(contracts.FirstNonEmptyLine(body), runes, "…", origins)
}

// itemExcerpt is the head of an item's text shown beside an edge (Edges): its first excerptRunes
// runes, cut where no reference crosses the cut.
func itemExcerpt(body string, origins text.Origins) (string, error) {
	return mentions.HeadRefs(body, excerptRunes, "", origins)
}

// BlockExcerpt is a block's markdown as a mention it holds shows it and as the block's row stores
// it: its first BlockExcerptRunes runes, cut where no reference crosses the cut.
func BlockExcerpt(markdown string, origins text.Origins) (string, error) {
	return mentions.HeadRefs(markdown, BlockExcerptRunes, "", origins)
}
