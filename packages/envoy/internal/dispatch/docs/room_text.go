package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomtext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

type savedText struct {
	markdown string
	writer   int
	same     bool
}

var savedTextSQL = `
		select ` + versions.TextOf("latest") + `, coalesce(latest.renderer_version, 0), coalesce(latest.document_token, ''),
			coalesce(` + versions.SchemaDigestOf("latest") + `, '')
		from (select * from artifact_versions where artifact_id = $1 order by number desc limit 1) latest
		where $2 or latest.renderer_version = $3`

func (s *Service) savedTextOf(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.Schema, tree *pmdoc.Node) (*savedText, error) {
	var saved savedText
	var markdown *string
	var token, digest string
	err := q.QueryRow(ctx, savedTextSQL, artifactID, s.codec != doctext.Go(), doctext.EditorWriter).Scan(&markdown, &saved.writer, &token, &digest)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || err == nil && markdown == nil:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the text that the document was saved with: %w", err)
	}
	saved.markdown = *markdown
	if token != "" && digest == schema.Digest() {
		now, err := nodeToken(tree)
		saved.same = err == nil && now == token
	}
	return &saved, nil
}

func (s *Service) firstTextOf(ctx context.Context, q store.Queryer, artifactID string, schema pmdoc.Schema, tree *pmdoc.Node) (first admissionRendering, err error) {
	first = admissionRendering{tree: tree, schema: schema}
	if first.saved, err = s.savedTextOf(ctx, q, artifactID, schema, tree); err != nil {
		return first, err
	}
	if first.saved == nil && s.codec == doctext.Go() {
		first.rendering, err = layoutRenderingOf(schema, tree)
		return first, err
	}
	_, err = pmdoc.ValidateReadDocument(tree)
	return first, documentSchemaError(err)
}

func (r *roomRendering) publishFirst(loaded loadedText) {
	switch {
	case loaded.rendering != nil:
		r.publish(0, loaded.rendering, loaded.blocks)
	case loaded.saved != nil:
		shown := shownBlocks(make([]roomtext.Block, 0, len(loaded.blocks)), loaded.blocks)
		r.text.Publish(roomtext.Saved(loaded.saved.markdown, loaded.saved.writer, loaded.schema, shown, loaded.saved.same))
	}
}

func shownBy(tree *pmdoc.Node) []roomtext.Block {
	blocks := make([]roomtext.Block, len(tree.Children))
	for index, block := range tree.Children {
		blocks[index] = roomtext.Of(block)
	}
	return blocks
}

func (p textPoint) shown(tree *pmdoc.Node) []roomtext.Block {
	if p.schema != pmdoc.ServedSchema() || len(p.blocks) != len(tree.Children) {
		return shownBy(tree)
	}
	return p.blocks
}

func (p textPoint) finished(tree *pmdoc.Node) *pmdoc.RenderedDocument {
	if text := p.room.text.Newest(); text != nil && roomtext.Behind(text, p.shown(tree)).Current() {
		return documentOfText(text, tree)
	}
	return nil
}

func (p textPoint) text(ctx context.Context, tree *pmdoc.Node) (*roomtext.Text, error) {
	made, err := p.room.written(ctx, p.seq, p.shown(tree), tree)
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
	case step.Reads():
		r.paths.textRead.Add(1)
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
