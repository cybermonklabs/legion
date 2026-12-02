package reviewwrite_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/reviewwrite"
)

// The rule of the deleted TestOnlyQueueReviewWritesReviews, with the rows of its two controls: a
// write of artifact_reviews under each name a statement gives it, outside the writer's file (the
// plant in loadReviews among them), and a pgx.Identifier naming the table there, are reported;
// the writer's one insert, two updates and identifier, another table's name, a read, a test file
// and the rule's own pattern are not.
func TestAWriteOfTheReviewsOutsideQueueReviewIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), reviewwrite.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// A writer that holds another number of inserts and updates than the rule's, and a package whose
// writer's file is gone, are reported at the package clause.
func TestAWriterOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"counts", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), reviewwrite.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/docs")
	}
}

// reviewwrite.Writer is a file of the module, packages/envoy, so a writer that was moved or
// renamed fails here rather than leaving the rule a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(reviewwrite.Writer))); err != nil {
		t.Errorf("reviewwrite.Writer names %s, which is no file of the module: %v", reviewwrite.Writer, err)
	}
}
