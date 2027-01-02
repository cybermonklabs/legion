package docupload

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// Reach is the bytes of Markdown that a codec reads for an upload, the stored ones beside a change among
// them. Why says what asked for them. It is one of few texts, so a series can have it as a label.
type Reach struct {
	Bytes int
	Why   string
}

const (
	reachParts = "the parts that differ"
	reachList  = "a list with more or fewer items"
	reachNew   = "no stored text"
)

// ReachOf answers what Read would read of text over stored before it knows of a block that reads as a
// stored one in another spelling. It asks no codec.
func ReachOf(stored *pmdoc.RenderedDocument, text string) Reach {
	r, text := readerOf(nil, stored, text)
	if why := r.document(); why != "" {
		return Reach{Bytes: len(text), Why: r.reason(why)}
	}
	a := r.asked(text)
	r.lists = a.readsOtherItems()
	if a.why != "" {
		return Reach{Bytes: len(text), Why: r.reason(a.why)}
	}
	size := 0
	for _, words := range r.wordsIn(a.stretches) {
		if paragraphs, ok := words.paragraphs(); ok {
			size, words.s.read = size+sizeOfWords(paragraphs), true
		}
	}
	if a.inNoBlock() {
		return Reach{Bytes: len(text), Why: r.reason(textparts.EveryBlock)}
	}
	return Reach{Bytes: size + sizeOf(r.pieces(a.unread())), Why: r.reason("")}
}

func (r *reader) reason(whole string) string {
	switch {
	case len(r.stored.Tree.Children) == 0:
		return reachNew
	case whole != "":
		return whole
	case r.lists:
		return reachList
	}
	return reachParts
}

func sizeOf(pieces []doctext.Piece) (size int) {
	for _, piece := range pieces {
		size += len(piece.Markdown)
	}
	return size
}

// readsOtherItems says whether a part of the upload is a whole list, and not the items that came to it
// or went alone.
func (a asked) readsOtherItems() bool {
	found := false
	for _, top := range a.stretches {
		top.leaves(func(s *stretch) {
			found = found || s.in.ofBlocks() && s.to == s.from+1 && isList(s.in.blocks[s.from]) && textparts.OpenItems(strings.Trim(s.text, "\n")) != len(s.in.blocks[s.from].Children)
		})
	}
	return found
}
