package pmdoc

import (
	"errors"
	"fmt"
	"strconv"
)

var ErrDocumentTooLarge = errors.New("document too large to store")

var errRenderingStopped = errors.New("the rendering passed its limit")

// TooLong refuses a write that would make a document's markdown after bytes, where it was before.
func TooLong(after string, before int) error {
	return fmt.Errorf("%w: a markdown document is at most %d MiB (%d bytes), and this change would make the document's markdown %s bytes (it was %d); shorten the change, or split the document",
		ErrDocumentTooLarge, MaxDocumentBytes>>20, MaxDocumentBytes, after, before)
}

// renderWrite renders what a write makes of before, nil for a new document, and refuses one that surely passes
// twice the bytes the write may store. Below that it renders whole, so that its caller's refusal names the size.
func renderWrite(before, doc *Node, spanCells int, validate, recordLayout bool) (*renderer, error) {
	limit, length := 2*MaxDocumentBytes, 0
	r, err := renderDocument(doc, spanCells, validate, recordLayout, limit)
	if !errors.Is(err, errRenderingStopped) {
		return r, err
	}
	if before != nil {
		// docs' refuseGrowth holds a write of server state alone to no length.
		if doc.EqualOutsideServerState(before) {
			return renderDocument(doc, spanCells, validate, recordLayout, 0)
		}
		if was, err := render(before, maxSpanCells); err == nil {
			length = was.b.Len()
		}
	}
	if length > MaxDocumentBytes {
		limit = 2 * length
		if r, err = renderDocument(doc, spanCells, validate, recordLayout, limit); !errors.Is(err, errRenderingStopped) {
			return r, err
		}
	}
	return nil, TooLong("more than "+strconv.Itoa(limit), length)
}

// The most bytes that a run's first spelling writes for a text and another spelling of the run does not: character
// references, delimiters, and the address of a link that the other writes as its text alone. A code span's fence,
// which can be as long as the longest beside it, is counted where it is written.
const (
	spareBytesPerTextByte = 8
	spareBytesPerText     = 32
)

// spareTexts keeps the bytes that another spelling of nodes, one run, may do without out of the limit.
func (r *renderer) spareTexts(nodes []*Node) {
	for _, n := range nodes {
		if n.Type == "text" {
			r.spare += spareBytesPerTextByte*len(n.Text) + spareBytesPerText
		}
	}
}

// stopped reports whether the rendering has an error, which it has from its limit on.
func (r *renderer) stopped() bool {
	return r.err != nil || r.limit > 0 && r.pastLimit()
}

func (r *renderer) pastLimit() bool {
	if r.b.Len()-r.spare <= r.limit {
		return false
	}
	r.err = errRenderingStopped
	return true
}
