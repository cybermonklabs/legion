package docs

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/editortexts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type uploadAhead struct {
	markdown string
	was      *pmdoc.RenderedDocument
	reading  docupload.Reading
}

type uploadAheadKey struct{}

// LoadUploadBeforeLock is LoadBeforeLock for an upload of markdown. Its load also reads the upload over
// the document it loaded, so that the editor's code works while no transaction is open and no lock is
// held. ReplaceText takes that reading where the document still has the same text, and otherwise reads
// the upload once more. With the Go copy the load reads no upload.
func (s *Service) LoadUploadBeforeLock(ctx context.Context, artifactID, markdown string, owner store.Owner) (context.Context, store.TurnLoad) {
	ctx, load := s.LoadBeforeLock(ctx, artifactID, owner)
	ahead, edit, loadDocument, forget := &uploadAhead{}, preloadedEditOf(ctx, artifactID), load.Load, load.Forget
	load.Load = func(ctx context.Context) error {
		if err := loadDocument(ctx); err != nil || edit.rendered == nil {
			return err
		}
		was, err := s.withWrittenTexts(ctx, artifactID, edit.rendered)
		if err != nil {
			return err
		}
		return s.readAhead(ctx, ahead, artifactID, was, markdown)
	}
	load.Forget = func() {
		*ahead = uploadAhead{}
		forget()
	}
	return context.WithValue(ctx, uploadAheadKey{}, ahead), load
}

// ReadNewTextAhead reads markdown as the text of a new document before its transaction opens. SeedText
// finds the reading in the context that it answers. With the Go copy it reads nothing.
func (s *Service) ReadNewTextAhead(ctx context.Context, markdown string) (context.Context, error) {
	ahead := &uploadAhead{}
	if err := s.readAhead(ctx, ahead, "", noDocument(), markdown); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, uploadAheadKey{}, ahead), nil
}

func dropAhead(ctx context.Context) {
	if ahead, ok := ctx.Value(uploadAheadKey{}).(*uploadAhead); ok {
		*ahead = uploadAhead{}
	}
}

func noDocument() *pmdoc.RenderedDocument {
	return &pmdoc.RenderedDocument{Tree: &pmdoc.Node{Type: "doc"}, Schema: pmdoc.ServedSchema()}
}

func (s *Service) readAhead(ctx context.Context, ahead *uploadAhead, artifactID string, was *pmdoc.RenderedDocument, markdown string) error {
	if _, edits := s.codec.Editor(); !edits {
		return nil
	}
	reading, err := s.readChanges(ctx, artifactID, was, markdown)
	if err == nil {
		*ahead = uploadAhead{markdown: markdown, was: was, reading: reading}
	}
	return err
}

func (s *Service) readChanges(ctx context.Context, artifactID string, was *pmdoc.RenderedDocument, markdown string) (docupload.Reading, error) {
	if ahead, ok := ctx.Value(uploadAheadKey{}).(*uploadAhead); ok && ahead.was != nil && ahead.markdown == markdown && sameText(ahead.was, was) {
		return ahead.reading, nil
	}
	return docupload.Read(ctx, s.codec, was, markdown, func() ([][]byte, error) {
		return editortexts.Alike(ctx, s.queryFrom(ctx), artifactID)
	})
}

func sameText(one, other *pmdoc.RenderedDocument) bool {
	return one.Markdown == other.Markdown && one.Schema == other.Schema && slices.EqualFunc(one.Offsets, other.Offsets, func(one, other pmdoc.BlockOffset) bool {
		return one.ID == other.ID && one.From == other.From && one.To == other.To
	})
}

func (s *Service) withWrittenTexts(ctx context.Context, artifactID string, document *pmdoc.RenderedDocument) (*pmdoc.RenderedDocument, error) {
	if _, edits := s.codec.Editor(); !edits || document == nil {
		return document, nil
	}
	return editortexts.WithWritten(ctx, s.queryFrom(ctx), artifactID, document)
}
