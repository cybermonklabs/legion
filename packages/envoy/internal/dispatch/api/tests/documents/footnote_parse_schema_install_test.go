//go:build testhooks

package documents_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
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
	before := core.FootnoteParseOfForTest(markdown, "document", true)
	if len(before.Nested) == 0 {
		t.Fatalf("before the install the parse of %q places no nested block, so the row proves nothing", markdown)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes callout's kind creatable: %v", err)
	}
	installed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want := core.NestedBlocksForTest(markdown, installed)
	if slices.Equal(want, before.Nested) {
		t.Fatalf("the install leaves the nested blocks of %q as they were, %v, so the row proves nothing", markdown, want)
	}
	if got := core.FootnoteParseOfForTest(markdown, "document", true).Nested; !slices.Equal(got, want) {
		t.Errorf("after the install the parse places the nested blocks %v, want the installed schema's %v", got, want)
	}
}
