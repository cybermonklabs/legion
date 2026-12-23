package regexguard_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/regexguard"
)

func TestAPatternBuiltOutsideTheGuardIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), regexguard.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/specform",
		"github.com/sjawhar/envoy/internal/dispatch/other")
}
