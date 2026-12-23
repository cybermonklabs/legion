package reviewwrite_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/reviewwrite"
)

func TestAWriteOfTheReviewsOutsideQueueReviewIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), reviewwrite.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}
