package headsreads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/headsreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/linttest"
)

const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// If this test fails because it is brittle, delete it.
func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), headsreads.Analyzer, deliveryPackage)
}
