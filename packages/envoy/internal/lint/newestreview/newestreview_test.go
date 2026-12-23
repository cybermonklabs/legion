package newestreview_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/newestreview"
)

const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

// If this test fails because it is brittle, delete it.
func TestAnUnplannedNewestReviewQueryIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), newestreview.Analyzer, docsPackage)
}
