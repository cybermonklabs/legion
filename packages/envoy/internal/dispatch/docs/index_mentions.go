package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The mentions one version's index resolves. The whole pass
// reads the document's text for them (refs.Reader.Mentions), which builds the code ranges and the
// paragraph breaks of every block whether or not one holds a reference.
//
// A version whose index derived its blocks against the stored rows (refs.DeriveBlockIndex) reads
// instead the blocks that index names (refs.BlockIndex.ScannedBlocks): the blocks the version
// changed, and the blocks that hold a link the index already holds, whose mentions the index must
// resolve again because a mention resolves anew for each version. Every other block holds the
// mentions its stored rows name and is not read at all, so an edit resolves the references of the
// blocks it changed.
//
// A block-local scan must stand where a reading of the whole document stands at the block's
// start, or it reads a reference written inside a fenced code block as prose. Two readings give
// that state: the layout of the render the version's markdown came from, which recorded it beside
// each block (pmdoc.Layout.MentionsIn), and, with no layout, the code context of the block's own
// offset (text.CodeAtOffsets), which walks the document's lines and allocates one answer per
// block it was asked about.

// scannedBlock is one top-level block a version's index reads: its id, its place among the
// document's top-level blocks, which is the block the layout recorded under that index, and its
// own bytes' range in the markdown.
type scannedBlock struct {
	id       string
	ordinal  int
	from, to int
}

// scannedRead is the blocks one version's index reads, in document order, and whether the
// document's top-level blocks tile its markdown: each starting where the one before it ended,
// with the blank line between them, which is how a render writes them (`B0 "\n\n" B1 … "\n"`).
// Where they do, the nth top-level block of the render's offsets is the nth block of its layout,
// and a scan may read the layout's record of it; where they do not - a top-level block carrying
// no id, which the offsets leave out - nothing says which block of the layout is which, and the
// scan reads the markdown itself.
type scannedRead struct {
	blocks []scannedBlock
	tiles  bool
}

// layoutMentions is the mentions of the blocks read hold that an index holds, resolved through r
// (refs.Reader.CollectMentions), each located by the layout from the state it recorded where that
// block begins (pmdoc.Layout.MentionsIn), and false where the layout records no such block: it is
// not the layout of this markdown, it was recorded with another document's blocks, or its records
// are not measured, which hold the states the scan starts from. That last answer comes before
// anything is allocated, since every layout a render or a splice makes is unmeasured and its
// caller scans the markdown instead.
//
// A scan the layout makes may read past the block it was asked for, where the state that block
// leaves is not the one the layout recorded at the block after it, and what it read then stands
// for the blocks after it too: the blocks it covered are not read again.
func layoutMentions(r *refs.Reader, layout *pmdoc.Layout, markdown string, origins text.Origins, read []scannedBlock) ([]text.Located, bool) {
	if !layout.BlocksMeasured() {
		return nil, false
	}
	return r.CollectMentions(markdown, func(resolver mentions.Resolver) ([]text.Located, bool) {
		return scanLayoutMentions(resolver, layout, markdown, origins, read)
	})
}

func scanLayoutMentions(resolver mentions.Resolver, layout *pmdoc.Layout, markdown string, origins text.Origins, read []scannedBlock) ([]text.Located, bool) {
	located := make([]text.Located, 0, len(read))
	scanned := -1
	for _, block := range read {
		if block.ordinal <= scanned {
			continue
		}
		found, last, err := layout.MentionsIn(markdown, block.ordinal, block.ordinal, origins, resolver)
		if err != nil || last < block.ordinal {
			return nil, false
		}
		scanned = last
		located = append(located, found...)
	}
	return located, true
}

// markdownMentions is the mentions of the blocks read hold that an index holds, resolved through
// r (refs.Reader.CollectMentions), each located by a scan of that block's own bytes from the code
// context the block's offset stands in (text.CodeAtOffsets): the fenced code block a line before
// it opened, whose opening line the scan reads before the block so that a reference written under
// it is read as written in code, exactly where the reading of the whole text reads it.
//
// It answers false where a block stands inside an indented code block, which no one line enters:
// a rendered document holds none across a block boundary, since the renderer writes a code block
// as a fence, and a caller that meets one reads the whole text instead.
func markdownMentions(r *refs.Reader, markdown string, read []scannedBlock) ([]text.Located, bool) {
	starts := make([]int, len(read))
	for at, block := range read {
		starts[at] = block.from
	}
	contexts := text.CodeAtOffsets(markdown, starts)
	return r.CollectMentions(markdown, func(resolver mentions.Resolver) ([]text.Located, bool) {
		return scanMarkdownMentions(resolver, markdown, r.Origins(), read, contexts)
	})
}

func scanMarkdownMentions(resolver mentions.Resolver, markdown string, origins text.Origins, read []scannedBlock, contexts []text.CodeAt) ([]text.Located, bool) {
	located := make([]text.Located, 0, len(read))
	for at, block := range read {
		if contexts[at].Indented {
			return nil, false
		}
		own, prefix := markdown[block.from:block.to], 0
		if line := contexts[at].FenceLine(); line != "" {
			own, prefix = line+"\n"+own, len(line)+len("\n")
		} else if block.from > 0 {
			piece := pmdoc.PieceMarkdown(own)
			own, prefix = piece, len(piece)-len(own)
		}
		found, err := mentions.Mentions(own, origins, resolver)
		if err != nil {
			return nil, false
		}
		for _, mention := range found {
			mention.Offset += block.from - prefix
			located = append(located, mention)
		}
	}
	return located, true
}

// versionLayout is the layout of the render markdown came from, which the mention scan reads each
// block's code context out of (versionMentions): the layout of the version write's own rendering,
// where the write made one and that rendering is this version's markdown (rendered); otherwise
// the layout the document's room holds, and only where that room's rendering is this very
// markdown, since a room standing ahead of the version records the blocks of another text; and
// nil where neither answers, which leaves the scan to read the markdown itself.
//
// The room's rendering is read inside a view of its live document, as every reader of it reads
// it (atPoint), because the room's commit replaces it under that lock.
// Only immutable metadata for these exact bytes is borrowed, not the room's current state,
// so an instance that later becomes stale cannot supply another version's layout.
func (s *Service) versionLayout(artifactID, markdown string, rendered *pmdoc.Layout) *pmdoc.Layout {
	if rendered != nil {
		return rendered
	}
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		return nil
	}
	state := s.renderingOf(live)
	if state == nil {
		return nil
	}
	var layout *pmdoc.Layout
	live.View(func(*crdt.ApplyView) {
		if held := state.rendering; held != nil && held.markdown == markdown {
			layout = held.currentLayout()
		}
	})
	return layout
}
