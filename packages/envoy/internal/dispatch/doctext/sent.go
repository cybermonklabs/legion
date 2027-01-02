package doctext

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ReadSent reads a whole document that somebody sent. A block whose Markdown carries no id gets one from
// mint, or a random one where mint is nil. The error is the refusal of the text, or the error of codec
// where that gives no answer.
func ReadSent(ctx context.Context, codec Codec, markdown string, mint func() string) (*pmdoc.Node, error) {
	readings, err := codec.Read(ctx, []Piece{{Markdown: markdown, Source: Sent, Place: Whole}})
	if err == nil {
		err = readings[0].Refused
	}
	if err != nil {
		return nil, err
	}
	tree := &pmdoc.Node{Type: "doc", Children: readings[0].Blocks}
	pmdoc.EnsureBlockIDsWith(tree, mint)
	return tree, nil
}

// WriteDocument writes a whole document. The error is the refusal of its blocks, or the error of codec
// where that gives no answer.
func WriteDocument(ctx context.Context, codec Codec, tree *pmdoc.Node) (Writing, error) {
	writings, err := codec.Write(ctx, []Run{{Blocks: tree.Children, Place: Whole}})
	if err == nil {
		err = writings[0].Refused
	}
	if err != nil {
		return Writing{}, err
	}
	return writings[0], nil
}
