package newestreview_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/newestreview"
)

const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

// A package-level constant of approval_review.go whose literals read one row of artifact_reviews
// and that newestReviewQueries does not name (oldestReviewQuery among them, and one of a
// declaration of two) is reported, and a row of the census the rule cannot read is too; the
// planned reads, positional and keyed, a read of every review, another table's, one whose table
// its literals do not name, a variable, a constant declared in a function, and a test file's
// constant are not.
func TestAnUnplannedNewestReviewQueryIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), newestreview.Analyzer, docsPackage)
}
