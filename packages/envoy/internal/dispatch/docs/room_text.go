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

func (s *Service) withoutRoom(artifactID string) *roomRendering {
	return &roomRendering{room: artifactID, codec: s.codec, paths: &s.renderPaths}
}

func (s *Service) textPointOf(artifactID string, live *crdt.Doc) textPoint {
	if rendering := s.renderingOf(live); rendering != nil {
		return rendering.textPoint()
	}
	return textPoint{room: s.withoutRoom(artifactID)}
}

func (r *roomRendering) textPoint() textPoint {
	return textPoint{room: r, seq: r.seq, schema: r.schema, blocks: shownBlocks(make([]roomtext.Block, 0, len(r.blocks)), r.blocks)}
}

func (r *roomRendering) publish(seq uint64, rendering *layoutRendering, blocks []roomBlock) {
	text := rendering.text
	if text == nil {
		text = &roomtext.Text{Document: rendering.of(nil), Blocks: shownBlocks(make([]roomtext.Block, 0, len(blocks)), blocks)}
	}
	r.text.Publish(text.At(seq, rendering.layout.Reading()))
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
		return nil, fmt.Errorf("%w: read the text that the document was saved with: %w", ErrServiceUnavailable, err)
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

func (s *Service) textBeside(ctx context.Context, q store.Queryer, artifactID string, tree *pmdoc.Node) (textPoint, error) {
	at := textPoint{room: s.withoutRoom(artifactID)}
	if live := s.srv.GetDoc(artifactID); live != nil {
		if rendering := s.renderingOf(live); rendering != nil {
			if text := rendering.text.Newest(); text != nil {
				at.room.text.Publish(text)
				return at, nil
			}
		}
	}
	first, err := s.firstTextOf(ctx, q, artifactID, pmdoc.ServedSchema(), tree)
	switch {
	case err != nil:
		return textPoint{}, err
	case first.rendering != nil:
		at.room.text.Publish(textFrom(first.rendering.of(nil), tree))
	case first.saved != nil:
		at.room.text.Publish(roomtext.Saved(first.saved.markdown, first.saved.writer, first.schema, shownBy(tree), first.saved.same))
	}
	return at, nil
}

func (s *Service) textOfVersion(artifactID string, stored versions.Stored, tree *pmdoc.Node, same bool) textPoint {
	at, writer := textPoint{room: s.withoutRoom(artifactID)}, 0
	if stored.RendererVersion != nil {
		writer = *stored.RendererVersion
	}
	if s.codec != doctext.Go() || writer == doctext.EditorWriter {
		at.room.text.Publish(roomtext.Saved(stored.Text, writer, pmdoc.ServedSchema(), shownBy(tree), same))
	}
	return at
}

func textFrom(document *pmdoc.RenderedDocument, tree *pmdoc.Node) *roomtext.Text {
	return &roomtext.Text{Document: document, Blocks: shownBy(tree)}
}

func (s *Service) textOfTree(ctx context.Context, artifactID string, tree *pmdoc.Node) (*pmdoc.RenderedDocument, error) {
	at, err := s.textBeside(ctx, s.queryFrom(ctx), artifactID, tree)
	if err != nil {
		return nil, err
	}
	return at.document(ctx, tree)
}

func (s *Service) textInWrite(ctx context.Context, q store.Queryer, write *liveWrite, tree *pmdoc.Node) (*roomtext.Text, error) {
	at := textPoint{room: write.texts}
	if at.room == nil {
		var err error
		if at, err = s.textBeside(ctx, q, write.artifactID, tree); err != nil {
			return nil, err
		}
		write.texts = at.room
	}
	ctx, stop := withinTransaction(ctx)
	defer stop()
	text, err := at.next().text(ctx, tree)
	return text, documentSchemaError(err)
}

func (s *Service) keepText(write *liveWrite, text *roomtext.Text) {
	write.texts = s.withoutRoom(write.artifactID)
	write.texts.text.Publish(text)
}

func (p textPoint) document(ctx context.Context, tree *pmdoc.Node) (*pmdoc.RenderedDocument, error) {
	text, err := p.bounded(ctx, tree)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return documentOfText(text, tree), nil
}

func (p textPoint) bounded(ctx context.Context, tree *pmdoc.Node) (*roomtext.Text, error) {
	if _, joined := txFromContext(ctx); joined {
		var stop context.CancelFunc
		ctx, stop = withinTransaction(ctx)
		defer stop()
	}
	return p.text(ctx, tree)
}

func (p textPoint) next() textPoint {
	if newest := p.room.text.Newest(); newest != nil {
		p.seq = newest.Position + 1
	}
	return p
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
	case err != nil:
		return nil, NoAnswer(r.room, err)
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
	return context.WithTimeoutCause(ctx, textInTransactionLimit, fmt.Errorf("%w: %w: the text of the document took too long inside a transaction", ErrServiceUnavailable, doctext.ErrLimit))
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
	return renderedTree{tree: tree, writer: document.Writer, markdown: document.Markdown, offsets: document.Offsets, layout: document.Layout, schema: document.Schema, text: text}
}

func (t renderedTree) laidOut(schema pmdoc.Schema) *layoutRendering {
	return &layoutRendering{writer: t.writer, schema: schema, markdown: t.markdown, offsets: t.offsets, layout: t.layout, text: t.text}
}

func (t renderedTree) asText() *roomtext.Text {
	if t.text != nil {
		return t.text
	}
	return textFrom(t.laidOut(t.schema).of(nil), t.tree)
}
