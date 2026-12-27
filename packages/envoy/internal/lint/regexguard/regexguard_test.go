package regexguard_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/regexguard"
)

// If this test fails because it is brittle, delete it.
func TestAPatternBuiltOutsideTheGuardIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), regexguard.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/specform",
		"github.com/sjawhar/envoy/internal/dispatch/other")
}

// Attempt 1 of one measurement.
