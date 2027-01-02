package routes

import (
	"slices"
	"testing"
)

func TestPasskeyOriginsUseTheRoutersOriginTable(t *testing.T) {
	t.Parallel()
	for _, serverURL := range []string{tableCanonical, tableCanonical + "/", tableCanonical + "//", tableCanonical + "/base"} {
		t.Run(serverURL, func(t *testing.T) {
			origins, err := PasskeyOrigins(serverURL, []string{tableServed})
			if err != nil || !slices.Equal(origins, []string{tableCanonical, tableServed}) {
				t.Fatalf("passkey origins for %q = %q (%v), want canonical and served origins without a base path", serverURL, origins, err)
			}
		})
	}
	t.Run("canonical_only", func(t *testing.T) {
		origins, err := PasskeyOrigins(tableCanonical+"//", nil)
		if err != nil || !slices.Equal(origins, []string{tableCanonical}) {
			t.Fatalf("canonical-only passkey origins = %q (%v), want %q", origins, err, tableCanonical)
		}
	})
	t.Run("unconfigured_uses_the_request_origin", func(t *testing.T) {
		origins, err := PasskeyOrigins("", nil)
		if err != nil || len(origins) != 0 {
			t.Fatalf("unconfigured passkey origins = %q (%v), want none so the request supplies it", origins, err)
		}
	})
	t.Run("a_served_address_needs_a_canonical_origin", func(t *testing.T) {
		if origins, err := PasskeyOrigins("", []string{tableServed}); err == nil {
			t.Fatalf("served address without a canonical origin = %q, want an error", origins)
		}
	})
}
