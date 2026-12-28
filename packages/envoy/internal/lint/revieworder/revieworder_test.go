package revieworder_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/revieworder"
)

// If this test fails because it is brittle, delete it.
func TestAReviewReadOrderedOtherwiseIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), revieworder.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}
