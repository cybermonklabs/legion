package revieworder_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/revieworder"
)

// The order 0120 replaced (the plant in
// loadReviews among them), through a join and an alias, an order by another column with
// ReviewOrder in no clause, either of two windows in the old order, and the reviews' own id
// beside ReviewOrder are reported; ReviewOrder, a read that orders nothing, another table's
// order and id, a join that picks no newest row, a test file and the rule's own pattern are not.
// readMyReviews in reviews_mine.go, the one history across owners, passes in its own order and is
// reported in a timestamp-only order and in ReviewOrder; the same order is reported in another
// reader of its file and in a readMyReviews of another file.
func TestAReviewReadOrderedOtherwiseIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), revieworder.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// A readMyReviews in reviews_mine.go that reads artifact_reviews nowhere is reported at its
// declaration, so the exception goes with the read it was made for.
func TestAnExceptionThatSeesNoReadIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "noexception"), revieworder.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api")
}

// revieworder.MyReviewsFile is a file of the module, packages/envoy, so an exception whose file
// was moved fails here rather than in a pass that no longer holds it.
func TestTheExceptionNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(revieworder.MyReviewsFile))); err != nil {
		t.Errorf("revieworder.MyReviewsFile names %s, which is no file of the module: %v", revieworder.MyReviewsFile, err)
	}
}
