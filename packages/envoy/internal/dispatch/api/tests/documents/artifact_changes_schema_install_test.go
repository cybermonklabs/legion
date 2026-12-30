//go:build testhooks

package documents_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// A history preview that an install overtakes between its two versions' reads compares both
// versions under the installed schema, as a preview made after the install does, so a callout
// that only the install respells is not named as changed.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAHistoryPreviewAnInstallOvertakesComparesUnderOneSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	before := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph.\n"}
	after := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph, changed.\n"}
	installed := false
	changes, err := api.CompareVersionsForTest(t.Context(), before, after, func(int) {
		if !installed {
			installed = true
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatalf("install the schema that makes a callout's kind creatable: %v", err)
			}
		}
	})
	if err != nil || !installed {
		t.Fatalf("the preview an install overtook answered %v, installed %t", err, installed)
	}
	want, err := api.CompareVersionsForTest(t.Context(), before, after, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("the preview an install overtook answered\n  %+v\nwant the installed schema's\n  %+v", changes, want)
	}
}
