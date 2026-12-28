//go:build go1.21

package lib_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/faults/dep"
)

func stdversionE(s []dep.Pair) []dep.Pair { return slices.Collect(slices.Values(s)) }

func loopclosureE(t *testing.T, s []dep.Pair) {
	for _, p := range s {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			_ = p
		})
	}
}
