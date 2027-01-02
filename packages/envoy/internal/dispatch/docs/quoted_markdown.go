package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// quoteReader reads quote, which may be written as Markdown, and answers from that reading. So a finder
// that runs while the document is locked reads nothing itself. Where the codec gave no answer, only a
// finder that asks learns of it: a quote that stands literally in the document needs no reading.
func (s *Service) quoteReader(ctx context.Context, artifactID, quote string) pmdoc.QuoteReader {
	readings, err := s.codec.Read(ctx, []doctext.Piece{{
		Markdown: pmdoc.QuotedMarkdown(quote), Source: doctext.Stored, Place: doctext.Inside,
	}})
	return func(string) (*pmdoc.Node, error) {
		if err != nil {
			return nil, NoAnswer(artifactID, err)
		}
		read := readings[0]
		if read.Refused != nil || pmdoc.QuoteTooLarge(read.Counts.Elements, read.Counts.Cells) {
			return nil, nil
		}
		return &pmdoc.Node{Type: "doc", Children: read.Blocks}, nil
	}
}
