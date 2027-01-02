//go:build testhooks

package documents_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// A document's footnote parse places a nested callout where the stored text holds it, also after a
// schema install with which the server would write that callout otherwise.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAFootnoteParseAfterASchemaInstallPlacesTheBlocksOfTheStoredText(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	tree, err := pmdoc.ParseRendering("- An item.\n\n  :::callout{#c1}\n  Inside the callout.\n  :::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	placed := func(when, block string) (string, bool) {
		drawn := map[int]graphkit.DrawnText{0: {Block: refs.DocumentBlock{ArtifactID: "document", BlockID: "c1"}, Text: block, Ambiguous: true}}
		_, prefixes, err := graphkit.DocumentFootnoteContext(t.Context(), doctext.Go(), versions.Stored{Text: markdown}, drawn, true)
		if err != nil {
			t.Fatalf("read the footnote context of the document %s the install: %v", when, err)
		}
		prefix, found := prefixes[0]
		return prefix, found
	}
	before := graphkit.FootnoteParseOfForTest(t.Context(), markdown, "document", true)
	if len(before.Nested) == 0 {
		t.Fatalf("before the install the parse of %q places no nested block, so the row proves nothing", markdown)
	}
	callout := markdown[before.Nested[0][0]:before.Nested[0][1]]
	if prefix, found := placed("before", callout); !found {
		t.Fatalf("before the install the context of %q places the callout at %q (%t), want it inside its list item", markdown, prefix, found)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes callout's kind creatable: %v", err)
	}
	installed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if respelled, err := pmdoc.Render(installed); err != nil || respelled == markdown {
		t.Fatalf("the install leaves %q as the server writes it (%v), so the row proves nothing", markdown, err)
	}
	if got := graphkit.FootnoteParseOfForTest(t.Context(), markdown, "document", true).Nested; !slices.Equal(got, before.Nested) {
		t.Errorf("after the install the parse places the nested blocks %v, want the places in the stored text, %v", got, before.Nested)
	}
	if prefix, found := placed("after", callout); !found {
		t.Errorf("after the install the context of %q places the callout at %q (%t), want it inside its list item", markdown, prefix, found)
	}
}
