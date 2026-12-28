package headsreads_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headsreads"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// If this test fails because it is brittle, delete it.
func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []struct{ name, dir string }{
		{"inventory", ""},
		{"a snapshot reader that stopped running a statement", "stale"},
	} {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree.dir), headsreads.Analyzer, deliveryPackage)
		})
	}
}
