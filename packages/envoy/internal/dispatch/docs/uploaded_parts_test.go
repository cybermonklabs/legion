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
			return []byte(`{"parts": [{"same": false}]}`), nil
		},
	}
}

func TestAnUploadIsReadAlikeByItsParts(t *testing.T) {
	t.Parallel()
	byParts := &Service{codec: editorsCode()}
	byGo := &Service{codec: doctext.Go()}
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
			read := func(service *Service) (uploadReading, string) {
				read, err := service.readUploadOver(t.Context(), was, live, upload.Uploaded)
				if err == nil {
					err = refuseChangedAsks(live, read.stored.tree, readWrittenAskBlockStrictly, newAskMarkdown())
				}
				if err != nil {
					return read, err.Error()
				}
				return read, ""
			}
			want, wantRefusal := read(byGo)
			got, refusal := read(byParts)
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
			pmdoc.Walk(live, func(node *pmdoc.Node) bool {
				held[node.ID()] = true
				return true
			})
			if a, b := heldIDs(got.stored.tree, held), heldIDs(want.stored.tree, held); a != b {
				t.Errorf("the blocks have the ids %s, want %s", a, b)
			}
			if _, err := got.stands.In(live, got.stored.tree); err != nil {
				t.Error(err)
			}
			if got.read.Markdown != got.stored.markdown {
				t.Errorf("the record of the reading holds %q", got.read.Markdown)
			}
		})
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
