//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// A reader that gets no answer from its codec says so, and takes that neither for an empty document
// nor for a refused text. The same reader answers once the codec does.
func TestAReaderWithoutAnAnswerSaysSo(t *testing.T) {
	t.Parallel()
	const document = ":::check{#k1}\nThe words of a reader without an answer.[^a]\n:::\n\n[^a]: A note.\n"
	tree, err := pmdoc.Parse(document)
	if err != nil {
		t.Fatal(err)
	}
	parse, err := graphkit.ReadFootnoteParseForTest(t.Context(), doctext.Go(), "Text[^a].\n\n[^a]: A note.\n", true, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name string
		read func(context.Context, doctext.Codec) error
	}{
		{"the blocks of a document", func(ctx context.Context, codec doctext.Codec) error {
			read, err := documentkit.ReadDocumentText(ctx, codec, "document", "check", document)
			if err == nil && read.Texts("check")["k1"] == "" {
				return errors.New("no text of check k1")
			}
			return err
		}},
		{"what stands inside a block", func(ctx context.Context, codec doctext.Codec) error {
			_, err := core.BlockTextContentsForTest(ctx, codec, []core.BlockText{{Text: ":::check{#k1}\nWords.\n:::", Document: true}})
			return err
		}},
		{"a version that is compared", func(ctx context.Context, codec doctext.Codec) error {
			_, err := documents.ReadCutVersionForTest(ctx, codec, "document", versions.Stored{Text: document}, nil)
			return err
		}},
		{"the footnotes of a document", func(ctx context.Context, codec doctext.Codec) error {
			_, err := graphkit.ReadFootnoteParseForTest(ctx, codec, document, true, false)
			return err
		}},
		{"the footnotes of a block", func(ctx context.Context, codec doctext.Codec) error {
			_, err := graphkit.FootnotesCalledInForTest(ctx, codec, parse, map[int]graphkit.DrawnText{
				0: {Block: refs.DocumentBlock{BlockID: "absent"}, Text: "Text[^a]."},
			})
			return err
		}},
		{"a text that is compared with other issues", func(ctx context.Context, codec doctext.Codec) error {
			_, err := graphkit.StoredMarkdownForTest(ctx, codec, document)
			return err
		}},
		{"the words of a decision", func(ctx context.Context, codec doctext.Codec) error {
			_, err := refs.DecisionWords(ctx, codec, tree.Children[0])
			return err
		}},
		{"two texts of a check", func(ctx context.Context, codec doctext.Codec) error {
			_, err := checkkit.EqualCheckWordsForTest(ctx, codec, ":::check{#k1}\nWords.\n:::", ":::check{#k1}\nOther words.\n:::")
			return err
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			if err := reader.read(t.Context(), doctexttest.Failing(doctext.ErrUnavailable)); !errors.Is(err, doctext.ErrNoAnswer) {
				t.Errorf("without an answer the error is %v, want %v", err, doctext.ErrNoAnswer)
			}
			if err := reader.read(t.Context(), doctexttest.Renumbered(doctext.EditorWriter)); err != nil {
				t.Errorf("with an answer after it the error is %v, want none", err)
			}
		})
	}
}
