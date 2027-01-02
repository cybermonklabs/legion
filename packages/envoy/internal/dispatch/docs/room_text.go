package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomtext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const textInTransactionLimit = store.IdleTransactionTimeout - 5*time.Second

type textPoint struct {
	room   *roomRendering
	seq    uint64
	schema pmdoc.Schema
	blocks []roomtext.Block
}

func (s *Service) withoutRoom() *roomRendering {
	return &roomRendering{codec: s.codec, paths: &s.renderPaths}
}

func (s *Service) textPointOf(live *crdt.Doc) textPoint {
	if rendering := s.renderingOf(live); rendering != nil {
		return rendering.textPoint()
	}
	return textPoint{room: s.withoutRoom()}
}

func (r *roomRendering) textPoint() textPoint {
	return textPoint{room: r, seq: r.seq, schema: r.schema, blocks: shownBlocks(make([]roomtext.Block, 0, len(r.blocks)), r.blocks)}
}

func (r *roomRendering) publish(seq uint64, rendering *layoutRendering, blocks []roomBlock) {
	r.text.Publish(&roomtext.Text{Position: seq, Document: rendering.of(nil), Blocks: shownBlocks(make([]roomtext.Block, 0, len(blocks)), blocks)})
}

func shownBy(tree *pmdoc.Node) []roomtext.Block {
	blocks := make([]roomtext.Block, len(tree.Children))
	for index, block := range tree.Children {
		blocks[index] = roomtext.Of(block)
	}
	return blocks
}

func (p textPoint) text(ctx context.Context, tree *pmdoc.Node) (*roomtext.Text, error) {
	shown := p.blocks
	if p.schema != pmdoc.ServedSchema() || len(shown) != len(tree.Children) {
		shown = shownBy(tree)
	}
	made, err := p.room.written(ctx, p.seq, shown, tree)
	if err == nil {
		p.room.text.Publish(made)
	}
	return made, err
}

func (p textPoint) another() textPoint { return textPoint{room: p.room} }

func (r *roomRendering) written(ctx context.Context, seq uint64, shown []roomtext.Block, tree *pmdoc.Node) (*roomtext.Text, error) {
	step := roomtext.Behind(r.text.Newest(), shown)
	made, err := step.Make(ctx, r.codec, seq, tree.Children)
	switch {
	case err != nil && ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrServiceUnavailable):
		return nil, context.Cause(ctx)
	case errors.Is(err, doctext.ErrNoAnswer):
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	case err != nil:
		return nil, err
	case made.Whole:
		r.paths.textWhole.Add(1)
		countDocumentRender(made.Document.Markdown)
	case step.Current():
		r.paths.textCurrent.Add(1)
	default:
		r.paths.textSpliced.Add(1)
	}
	return made, nil
}

func withinTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, textInTransactionLimit, fmt.Errorf("%w: the text of the document took too long inside a transaction", ErrServiceUnavailable))
}

func textInTransaction(ctx context.Context, at textPoint, tree *pmdoc.Node) (*roomtext.Text, error) {
	ctx, stop := withinTransaction(ctx)
	defer stop()
	text, err := at.text(ctx, tree)
	return text, renderTreeError(err)
}

func documentOfText(text *roomtext.Text, tree *pmdoc.Node) *pmdoc.RenderedDocument {
	document := *text.Document
	document.Tree = tree
	return &document
}

func treeOfText(text *roomtext.Text, tree *pmdoc.Node) renderedTree {
	document := text.Document
	return renderedTree{tree: tree, writer: document.Writer, markdown: document.Markdown, offsets: document.Offsets, layout: document.Layout, schema: document.Schema}
}

func (t renderedTree) laidOut(schema pmdoc.Schema) *layoutRendering {
	return &layoutRendering{writer: t.writer, schema: schema, markdown: t.markdown, offsets: t.offsets, layout: t.layout}
}
