//go:build go1.21

package lib

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/faults/dep"
)

func stdversionL(s []dep.Pair) []dep.Pair { return slices.Collect(slices.Values(s)) }

func loopclosureL(t *testing.T, s []dep.Pair) {
	for _, p := range s {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			_ = p
		})
	}
}
