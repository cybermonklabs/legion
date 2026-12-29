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

// Write holds the renderings of a write to twice the bytes that it may store. A nil Write holds them to nothing: a
// state between two operations of a write is not stored, so it may be longer.
type Write struct{ before *Node }

// WriteOver is a write that changes before, nil for a new document.
func WriteOver(before *Node) *Write { return &Write{before: before} }

func (w *Write) render(doc *Node, spanCells int, validate, recordLayout bool) (*renderer, error) {
	if w == nil {
		return renderDocument(doc, spanCells, validate, recordLayout, 0)
	}
	limit, length := 2*MaxDocumentBytes, 0
	r, err := renderDocument(doc, spanCells, validate, recordLayout, limit)
	if !errors.Is(err, errRenderingStopped) {
		return r, err
	}
	if w.before != nil {
		if doc.EqualOutsideServerState(w.before) {
			return renderDocument(doc, spanCells, validate, recordLayout, 0)
		}
		if was, err := render(w.before, maxSpanCells); err == nil {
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

const (
	spareBytesPerTextByte = 8
	spareBytesPerText     = 32
)

func (r *renderer) spareTexts(nodes []*Node) {
	for _, n := range nodes {
		if n.Type == "text" {
			r.spare += spareBytesPerTextByte*len(n.Text) + spareBytesPerText
		}
	}
}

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
