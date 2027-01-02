package doctext

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ReadStored reads the Markdown of a stored version as a document. A block whose Markdown carries no id
// gets one from mint, or a random one where mint is nil. The error is the refusal of the text, or the
// error of codec where that gives no answer (ErrNoAnswer).
func ReadStored(ctx context.Context, codec Codec, markdown string, mint func() string) (*pmdoc.Node, Reading, error) {
	readings, err := codec.Read(ctx, []Piece{{Markdown: markdown, Source: Stored, Place: Whole}})
	if err != nil {
		return nil, Reading{}, err
	}
	reading := readings[0]
	if reading.Refused != nil {
		return nil, reading, reading.Refused
	}
	tree := &pmdoc.Node{Type: "doc", Children: reading.Blocks}
	pmdoc.EnsureBlockIDsWith(tree, mint)
	return tree, reading, nil
}
