package docs

import (
	"cmp"
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type codecReading struct {
	back    pmdoc.WrittenReadBack
	refused error
	size    pmdoc.DocumentSize
}

type codecText struct {
	ctx   context.Context
	codec doctext.Codec
	read  map[string]codecReading
}

func storedTextOf(ctx context.Context, codec doctext.Codec) *codecText {
	if codec == nil || codec.Writer() == pmdoc.RendererVersion {
		return nil
	}
	return newCodecText(ctx, codec)
}

func newCodecText(ctx context.Context, codec doctext.Codec) *codecText {
	return &codecText{ctx: ctx, codec: codec, read: map[string]codecReading{}}
}

func (t codecText) reading(markdown string) (codecReading, error) {
	if reading, held := t.read[markdown]; held {
		return reading, nil
	}
	readings, err := t.codec.Read(t.ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		return codecReading{}, err
	}
	counts := pmdoc.TextCounts(readings[0].Counts)
	t.read[markdown] = codecReading{
		back:    pmdoc.ReadBackAs(markdown, readings[0].Blocks, counts),
		refused: readings[0].Refused,
		size:    pmdoc.DocumentSize{Bytes: len(markdown), Elements: counts.Elements, Counted: true},
	}
	return t.read[markdown], nil
}

func (t codecText) Read(markdown string) (pmdoc.WrittenReadBack, error) {
	reading, err := t.reading(markdown)
	return reading.back, cmp.Or(err, reading.refused)
}

func (t codecText) measured(markdown string) (pmdoc.DocumentSize, error) {
	reading, err := t.reading(markdown)
	return reading.size, err
}

func (t codecText) Write(doc *pmdoc.Node) (string, error) {
	written, err := t.writing(doc)
	return written.Markdown, err
}

func (t codecText) writing(doc *pmdoc.Node) (doctext.Writing, error) {
	writings, err := t.codec.Write(t.ctx, []doctext.Run{{Blocks: doc.Children, Place: doctext.Whole}})
	if err != nil {
		return doctext.Writing{}, err
	}
	if refused := writings[0].Refused; refused != nil && !doctext.ReadsOtherwise(refused) {
		return doctext.Writing{}, refused
	}
	return writings[0], nil
}

func renderedThrough(text *codecText, tree *pmdoc.Node) (renderedTree, error) {
	if text == nil {
		markdown, offsets, layout, err := renderTreeWithLayout(tree)
		return renderedTree{tree: tree, markdown: markdown, offsets: offsets, layout: layout}, err
	}
	written, err := text.writing(tree)
	if err != nil {
		return renderedTree{}, renderTreeError(err)
	}
	laidOut, apart := pmdoc.LayoutOf(pmdoc.ServedSchema(), written.Markdown, tree.Children, written.Starts, written.Offsets, pmdoc.TextCounts(written.Counts))
	if !apart {
		return renderedTree{}, fmt.Errorf("%w: the blocks of a written document do not stand one blank line apart", doctext.ErrUnavailable)
	}
	return renderedTree{tree: tree, markdown: written.Markdown, offsets: laidOut.Offsets, layout: laidOut.Layout.WithoutReading()}, nil
}

func (t codecText) ReadAlone(doc *pmdoc.Node) error {
	markdown, err := t.Write(doc)
	if err != nil {
		return err
	}
	_, err = t.Read(markdown)
	return err
}
