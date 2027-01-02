package docs

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func scratchCodec(given doctext.Codec) doctext.Codec {
	if os.Getenv("DOCS_AS_EDITOR") == "" {
		return given
	}
	return doctexttest.Codec{WriterNumber: doctext.EditorWriter, EditFunc: func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"paragraphs": [null]}`), nil
	}}
}

func scratchProved(was *pmdoc.RenderedDocument) *pmdoc.RenderedDocument {
	if was.Layout.Reading().Known() {
		return was
	}
	readings, err := doctext.Go().Read(context.Background(), []doctext.Piece{{Markdown: was.Markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		return was
	}
	counts, sum := readings[0].Counts, pmdoc.TextSum(was.Markdown)
	kept, ok := pmdoc.BlocksAsRead(was.Tree)
	if !ok || readings[0].Refused != nil || !(&pmdoc.Node{Type: "doc", Children: readings[0].Blocks}).Equal(&pmdoc.Node{Type: "doc", Children: kept}) {
		return was
	}
	out := *was
	out.Layout = was.Layout.WithReading(pmdoc.ReadingRecord{
		TextSHA256: sum[:], SchemaDigest: was.Schema.Digest(), RendererVersion: pmdoc.RendererVersion,
		Elements: counts.Elements, Nodes: counts.Nodes, Cells: counts.Cells,
	}.Of(was.Markdown))
	return &out
}
