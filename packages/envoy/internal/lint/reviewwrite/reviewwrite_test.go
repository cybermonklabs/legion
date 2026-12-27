package reviewwrite_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/reviewwrite"
)

// If this test fails because it is brittle, delete it.
func TestAWriteOfTheReviewsOutsideQueueReviewIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), reviewwrite.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/loadtest")
}
