package docs

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Service) readUploadOver(ctx context.Context, artifactID string, was *pmdoc.RenderedDocument, live *pmdoc.Node, markdown string) (uploadReading, error) {
	if _, edits := s.codec.Editor(); !edits {
		reachesAtCommit(ctx, artifactID, reachOfGo(was, markdown))
		return readUpload(pmdoc.ParseWritten, live, markdown)
	}
	if was == nil {
		was = noDocument()
	}
	reading, err := s.readChanges(ctx, artifactID, was, markdown)
	if err != nil {
		return uploadReading{}, err
	}
	reachesAtCommit(ctx, artifactID, func() docupload.Reach { return reading.Reach })
	if refusal, question := reading.Refusal(); question {
		return uploadReading{}, &ErrInvalidAskBlock{Reason: refusal}
	} else if refusal != nil {
		return uploadReading{}, &textRefusalError{uploadRefusal(refusal)}
	}
	upload, err := s.uploadOf(ctx, was, live, reading)
	upload.unlinked = func(live *pmdoc.Node) (uploadReading, error) {
		return s.uploadOf(ctx, was, live, reading.WithoutImageLinks())
	}
	return upload, err
}

func (s *Service) uploadOf(ctx context.Context, was *pmdoc.RenderedDocument, live *pmdoc.Node, reading docupload.Reading) (uploadReading, error) {
	made, err := reading.Document(was, live)
	if err != nil {
		return uploadReading{}, &textRefusalError{uploadRefusal(err)}
	}
	stored, err := made.Rendered(ctx, s.codec, was)
	if errors.Is(err, doctext.ErrNoAnswer) || errors.Is(err, doctext.ErrRequest) {
		return uploadReading{}, err
	}
	if err != nil {
		return uploadReading{}, &textRefusalError{uploadRefusal(err)}
	}
	upload := uploadReading{live: live, alike: reading.Alike, stands: made.Stands, stored: renderedTree{
		tree: stored.Tree, markdown: stored.Markdown, offsets: stored.Offsets, layout: stored.Layout,
	}}
	upload.read = upload.stored.readAs(stored.ReadBackOf())
	return upload, nil
}

func (s *Service) unchangedInUpload(ctx context.Context) func(stand, live *pmdoc.Node) (bool, error) {
	return func(stand, live *pmdoc.Node) (bool, error) {
		if _, edits := s.codec.Editor(); !edits {
			return pmdoc.UnchangedUploadedBlock(stand, live), nil
		}
		return docupload.Unchanged(ctx, s.codec, stand, live)
	}
}
