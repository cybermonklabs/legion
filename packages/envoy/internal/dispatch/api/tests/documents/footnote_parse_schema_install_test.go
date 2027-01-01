//go:build testhooks

package documents_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// A document's footnote parse read after a schema install that respells a nested callout answers
// the nested blocks the installed schema's rendering places, not the ones kept from before it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAFootnoteParseAfterASchemaInstallAnswersTheInstalledSchemasNesting(t *testing.T) {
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
		_, prefixes, err := graphkit.DocumentFootnoteContext(t.Context(), versions.Stored{Text: markdown}, drawn, true)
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
	want := graphkit.NestedBlocksForTest(markdown, installed)
	if slices.Equal(want, before.Nested) {
		t.Fatalf("the install leaves the nested blocks of %q as they were, %v, so the row proves nothing", markdown, want)
	}
	if got := graphkit.FootnoteParseOfForTest(t.Context(), markdown, "document", true).Nested; !slices.Equal(got, want) {
		t.Errorf("after the install the parse places the nested blocks %v, want the installed schema's %v", got, want)
	}
	if prefix, found := placed("after", callout); found != (len(want) > 0) {
		t.Errorf("after the install the context places the callout at %q (%t), want the installed schema's nesting %v", prefix, found, want)
	}
}
