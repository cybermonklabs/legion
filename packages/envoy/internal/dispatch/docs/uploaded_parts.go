package docs

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Service) readUploadOver(ctx context.Context, was *pmdoc.RenderedDocument, live *pmdoc.Node, markdown string) (uploadReading, error) {
	if _, edits := s.codec.Editor(); !edits {
		return readUpload(pmdoc.ParseWritten, live, markdown)
	}
	if was == nil {
		was = &pmdoc.RenderedDocument{Tree: &pmdoc.Node{Type: "doc"}, Schema: pmdoc.ServedSchema()}
	}
	reading, err := docupload.Read(ctx, s.codec, was, markdown)
	if err != nil {
		return uploadReading{}, err
	}
	if whole := reading.Whole; whole != nil {
		if whole.Refused != nil {
			return uploadReading{}, &textRefusalError{uploadRefusal(whole.Refused)}
		}
		if len(whole.Broken) > 0 {
			return uploadReading{}, &ErrInvalidAskBlock{Reason: errors.New(whole.Broken[0].Broke)}
		}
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
	stored, err := doctext.Splice(ctx, s.codec, was, made.Changes)
	if errors.Is(err, doctext.ErrNoAnswer) {
		return uploadReading{}, err
	}
	if err != nil {
		return uploadReading{}, &textRefusalError{uploadRefusal(err)}
	}
	upload := uploadReading{live: live, stands: made.Stands, stored: renderedTree{
		tree: stored.Tree, markdown: stored.Markdown, offsets: stored.Offsets, layout: stored.Layout,
	}}
	upload.read = upload.stored.readAs(stored.ReadBackOf())
	return upload, nil
}
