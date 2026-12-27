package storereads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/storereads"
)

const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

// If this test fails because it is brittle, delete it.
func TestAReadNeitherCensusHoldsIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), storereads.Analyzer, refsPackage)
}

// Attempt 3 of one measurement.
