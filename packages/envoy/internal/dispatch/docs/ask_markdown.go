package docs

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type writtenText struct {
	markdown string
	same     bool
	refused  error
}

func writeEach(ctx context.Context, codec doctext.Codec, texts ...[]*pmdoc.Node) ([]writtenText, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	runs := make([]doctext.Run, len(texts))
	for index, blocks := range texts {
		runs[index] = doctext.Run{Blocks: blocks, Place: doctext.Whole}
	}
	writings, err := codec.Write(ctx, runs)
	if err != nil {
		return nil, err
	}
	written := make([]writtenText, len(writings))
	for index, writing := range writings {
		written[index] = writtenText{markdown: writing.Markdown, same: writing.Same}
		if !errors.Is(writing.Refused, pmdoc.ErrMisreadRendering) && !errors.Is(writing.Refused, pmdoc.ErrRenderingRefused) {
			written[index].refused = writing.Refused
		}
	}
	return written, nil
}

func writtenAlike(ctx context.Context, codec doctext.Codec, left, right []*pmdoc.Node) ([]bool, error) {
	texts := make([][]*pmdoc.Node, 0, len(left)+len(right))
	for index := range left {
		texts = append(texts, left[index:index+1], right[index:index+1])
	}
	written, err := writeEach(ctx, codec, texts...)
	if err != nil {
		return nil, err
	}
	alike := make([]bool, len(left))
	for index := range alike {
		one, other := written[2*index], written[2*index+1]
		alike[index] = one.refused == nil && other.refused == nil && one.markdown == other.markdown
	}
	return alike, nil
}

func blockMarkdown(ctx context.Context, codec doctext.Codec, block *pmdoc.Node) (string, error) {
	written, err := writeEach(ctx, codec, []*pmdoc.Node{block})
	if err != nil {
		return "", err
	}
	return written[0].markdown, written[0].refused
}

type sentBody struct {
	field    string
	blocks   []*pmdoc.Node
	markdown string
	refused  error
	reading  doctext.Reading
}

func readBack(ctx context.Context, codec doctext.Codec, question, items, list *sentBody) error {
	var toWrite []*sentBody
	var texts [][]*pmdoc.Node
	for _, body := range []*sentBody{question, items, list} {
		if body != nil && body.blocks != nil {
			toWrite, texts = append(toWrite, body), append(texts, body.blocks)
		}
	}
	written, err := writeEach(ctx, codec, texts...)
	if err != nil {
		return err
	}
	for index, body := range toWrite {
		body.markdown, body.refused = written[index].markdown, written[index].refused
	}
	if question != nil && items != nil {
		items.markdown = strings.TrimRight(question.markdown, "\n") + "\n\n" + items.markdown
	}
	var toRead []*sentBody
	var pieces []doctext.Piece
	for _, body := range []*sentBody{question, items, list} {
		if body != nil && body.refused == nil {
			toRead = append(toRead, body)
			pieces = append(pieces, doctext.Piece{Markdown: body.markdown, Source: doctext.Sent, Place: doctext.Inside})
		}
	}
	if len(pieces) == 0 {
		return nil
	}
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return err
	}
	for index, body := range toRead {
		body.reading = readings[index]
	}
	return nil
}

func (b *sentBody) read() ([]*pmdoc.Node, error) {
	if err := renderTreeError(b.refused); err != nil {
		if !errors.Is(err, ErrDocSchema) {
			return nil, err
		}
		return nil, &ErrAskBlockUnrepresentable{Field: b.field, Reason: "the text cannot be written as document markdown: " + err.Error()}
	}
	read := &pmdoc.Node{Type: "doc", Children: b.reading.Blocks}
	err := b.reading.Refused
	if err == nil {
		err = pmdoc.RefuseUncreatable(read, &pmdoc.Node{Type: "doc", Children: b.blocks})
	}
	if err != nil && !errors.Is(err, pmdoc.ErrSchema) {
		return nil, err
	}
	if err != nil || pmdoc.RepeatedBlockID(nil, read, read) != nil || slices.ContainsFunc(b.reading.Broken, func(block doctext.BrokenBlock) bool {
		return !pmdoc.TypeWaitsOnPerson(block.Type)
	}) {
		return nil, &ErrAskBlockUnrepresentable{Field: b.field, Reason: "the text would leave the document's markdown unreadable"}
	}
	pmdoc.EnsureBlockIDs(read)
	return read.Children, nil
}
