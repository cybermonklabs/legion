package compare_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestControlTexts(t *testing.T) {
	editor := doctext.NewTexts(editorcode.New(doctexttest.StartPeer(t), pmdoc.ServedSchema))
	for _, markdown := range []string{
		"CORE-1\n\n::leaf{#x}\n\n:::ask{#q1}\nWhich?\n:::\n",
		"CORE-1\n::leaf{#x}\n:::ask{#q1}\nWhich?\n:::\n",
		"CORE-1\n\n::leaf{#x}\n:::ask{#q1}\nWhich?\n:::\n",
		"CORE-1\n::leaf{#x}\n\n:::ask{#q1}\nWhich?\n:::\n",
		"words\n| a | b |\n| - | - |\n| 1 | 2 |\n",
	} {
		server, err := itemblocks.Split(t.Context(), doctext.NewTexts(doctext.Go()), markdown)
		if err != nil {
			t.Fatal(err)
		}
		other, err := itemblocks.Split(t.Context(), editor, markdown)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%q\n  server %+v\n  editor %+v", markdown, server, other)
	}
}
