package docupload_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func storedText(t testing.TB, markdown string) *pmdoc.RenderedDocument {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read the stored text: %v", err)
	}
	text, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("write the stored text: %v", err)
	}
	if text != markdown {
		t.Fatalf("the stored text %q is written %q", markdown, text)
	}
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: text, Offsets: offsets, Layout: layout}
}

func blockText(stored *pmdoc.RenderedDocument, block *pmdoc.Node) string {
	for _, offset := range stored.Offsets {
		if offset.ID == block.ID() {
			return strings.TrimRight(stored.Markdown[offset.From:offset.To], "\n")
		}
	}
	return ""
}

func assemble(stored *pmdoc.RenderedDocument, reading docupload.Reading) (*pmdoc.Node, string) {
	if reading.Whole != nil {
		return &pmdoc.Node{Type: "doc", Children: reading.Whole.Blocks}, strings.TrimRight(reading.Whole.Written.Markdown, "\n") + "\n"
	}
	tree := &pmdoc.Node{Type: "doc"}
	var texts []string
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			tree.Children = append(tree.Children, stored.Tree.Children[at])
			texts = append(texts, blockText(stored, stored.Tree.Children[at]))
		}
	}
	for index := 0; index < len(reading.Changes); {
		change := reading.Changes[index]
		keep(change.From)
		tree.Children = append(tree.Children, change.Blocks...)
		if change.Inside == nil {
			if len(change.Blocks) > 0 {
				texts = append(texts, change.Written.Markdown)
			}
			index++
		} else {
			old, next, from := blockText(stored, stored.Tree.Children[at]), "", 0
			for index < len(reading.Changes) && reading.Changes[index].From == change.From && reading.Changes[index].Inside != nil {
				one := reading.Changes[index]
				next += old[from:one.Inside.From] + one.Written.Markdown
				from = one.Inside.To
				index++
			}
			texts = append(texts, next+old[from:])
		}
		at = change.To
	}
	keep(len(stored.Tree.Children))
	return tree, strings.Join(texts, "\n\n") + "\n"
}

type counted struct {
	doctext.Codec
	pieces []doctext.Piece
}

func (c *counted) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	c.pieces = append(c.pieces, pieces...)
	return c.Codec.Read(ctx, pieces)
}

func (c *counted) bytes() int {
	bytes := 0
	for _, piece := range c.pieces {
		bytes += len(piece.Markdown)
	}
	return bytes
}

func TestAnUploadStoresTheDocumentOfItsWholeText(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			stored := storedText(t, upload.Stored)
			reading, err := docupload.Read(t.Context(), doctext.Go(), stored, upload.Uploaded)
			if err != nil {
				t.Fatal(err)
			}
			if upload.Needs != uploadtest.More && reading.Whole != nil {
				t.Errorf("the whole text was read, since %s; the upload needs %s", reading.Why, upload.Needs)
			}
			if reading.Whole != nil && reading.Whole.Refused != nil {
				if got := reading.Whole.Refused.Error(); got != upload.Refusal {
					t.Errorf("refused with %q, want %q", got, upload.Refusal)
				}
				return
			}
			tree, text := assemble(stored, reading)
			if text != upload.Document {
				t.Errorf("stores %q, want %q", text, upload.Document)
			}
			if want, err := pmdoc.Parse(upload.Uploaded); err != nil || !want.Equal(tree) {
				t.Errorf("the blocks are not those of the whole text (%v)", err)
			}
		})
	}
}

func TestAChangeInsideATypedBlockReadsTheBlocksBesideItAlone(t *testing.T) {
	t.Parallel()
	var inside []string
	for index := range 400 {
		inside = append(inside, fmt.Sprintf("Paragraph %d of the callout has a few words in it.", index))
	}
	callout := func(first, last string) string {
		lines := append([]string(nil), inside...)
		lines[7], lines[300] = first, last
		return "Before.\n\n:::callout{#c1 kind=\"note\"}\n" + strings.Join(lines, "\n\n") + "\n:::\n\nAfter.\n"
	}
	stored := storedText(t, callout(inside[7], inside[300]))
	text := callout("Another seventh.", inside[300]+"\n\n- and a list")
	codec := &counted{Codec: doctext.Go()}
	reading, err := docupload.Read(t.Context(), codec, stored, text)
	if err != nil {
		t.Fatal(err)
	}
	if got := codec.bytes(); len(codec.pieces) != 4 || got > 1200 {
		t.Errorf("read %d pieces with %d bytes for two changed places, each before and after (the whole text: %q)", len(codec.pieces), got, reading.Why)
	}
	if _, got := assemble(stored, reading); got != text {
		t.Error("the text put together is not the uploaded text")
	}
}
