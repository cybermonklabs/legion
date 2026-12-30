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

// A history preview whose runs an install overtakes between its two versions' reads compares both versions
// under the last installed schema, as a preview made after the installs does, so a callout that only
// an install respells is not named as changed.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAHistoryPreviewInstallsOvertakeComparesUnderOneSchema(t *testing.T) {
	before := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph.\n"}
	after := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph, changed.\n"}
	uncreatable := pmdoc.BuiltSchemaVersion() + 1
	for name, installs := range map[string][]int{"one install": {1}, "two installs": {1, uncreatable}} {
		t.Run(name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, uncreatable))
			reads, made := 0, 0
			changes, err := api.CompareVersionsForTest(t.Context(), before, after, func(int) {
				if reads++; reads%2 == 1 && made < len(installs) {
					made++
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, installs[made-1])); err != nil {
						t.Fatalf("install %d during the preview: %v", made, err)
					}
				}
			})
			if err != nil || made != len(installs) {
				t.Fatalf("the preview across %d installs answered %v after %d of them", len(installs), err, made)
			}
			want, err := api.CompareVersionsForTest(t.Context(), before, after, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(changes, want) {
				t.Errorf("the preview across the installs answered\n  %+v\nwant the last schema's\n  %+v", changes, want)
			}
		})
	}
}
