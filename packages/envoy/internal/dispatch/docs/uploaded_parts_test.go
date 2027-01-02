package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func editorsCode() doctext.Codec {
	return doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		EditFunc: func(context.Context, []byte) ([]byte, error) {
			return []byte(`{"paragraphs": [null]}`), nil
		},
	}
}

func TestAnUploadIsReadAlikeByItsParts(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			live, err := pmdoc.Parse(upload.Stored)
			if err != nil {
				t.Fatal(err)
			}
			markdown, offsets, layout, err := renderTreeWithLayout(live)
			if err != nil {
				t.Fatal(err)
			}
			was := &pmdoc.RenderedDocument{Tree: live, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: pmdoc.ServedSchema()}
			was.Layout = layout.WithReading(readingOf(t, was))
			t.Run("over the stored document", func(t *testing.T) {
				t.Parallel()
				sameUpload(t, was, live, upload.Uploaded)
			})
			t.Run("over a document that is repaired", func(t *testing.T) {
				t.Parallel()
				sameUpload(t, nil, nil, upload.Uploaded)
			})
		})
	}
}

func readingOf(t *testing.T, was *pmdoc.RenderedDocument) pmdoc.TextReading {
	t.Helper()
	readings, err := doctext.Go().Read(t.Context(), []doctext.Piece{{Markdown: was.Markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	counts, sum := readings[0].Counts, pmdoc.TextSum(was.Markdown)
	return pmdoc.ReadingRecord{
		TextSHA256: sum[:], SchemaDigest: was.Schema.Digest(), RendererVersion: pmdoc.RendererVersion,
		Elements: counts.Elements, Nodes: counts.Nodes, Cells: counts.Cells,
	}.Of(was.Markdown)
}

func sameUpload(t *testing.T, was *pmdoc.RenderedDocument, live *pmdoc.Node, markdown string) {
	t.Helper()
	read := func(codec doctext.Codec) (uploadReading, string) {
		read, err := (&Service{codec: codec}).readUploadOver(t.Context(), "", was, live, markdown)
		if err == nil && live != nil {
			err = refuseChangedAsks(live, read.stored.tree, readWrittenAskBlockStrictly, newAskMarkdown())
		} else if err == nil {
			err = validateWrittenAskBlocks(read.stored.tree)
		}
		if err != nil {
			return read, err.Error()
		}
		return read, ""
	}
	want, wantRefusal := read(doctext.Go())
	got, refusal := read(editorsCode())
	if refusal != wantRefusal {
		t.Fatalf("refuses with %q, want %q", refusal, wantRefusal)
	}
	if refusal != "" {
		return
	}
	if got.stored.markdown != want.stored.markdown || !got.stored.tree.Equal(want.stored.tree) {
		t.Errorf("stores %q, want %q", got.stored.markdown, want.stored.markdown)
	}
	held := map[string]bool{}
	if live != nil {
		pmdoc.Walk(live, func(node *pmdoc.Node) bool {
			held[node.ID()] = true
			return true
		})
		if _, err := got.stands.In(live, got.stored.tree); err != nil {
			t.Error(err)
		}
	}
	if a, b := heldIDs(got.stored.tree, held), heldIDs(want.stored.tree, held); a != b {
		t.Errorf("the blocks have the ids %s, want %s", a, b)
	}
	if got.read.Markdown != got.stored.markdown {
		t.Errorf("the record of the reading holds %q", got.read.Markdown)
	}
}

func heldIDs(tree *pmdoc.Node, held map[string]bool) string {
	ids := ""
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case node.ID() == "":
		case held[node.ID()]:
			ids += node.ID() + " "
		default:
			ids += "new "
		}
		return true
	})
	return ids
}
