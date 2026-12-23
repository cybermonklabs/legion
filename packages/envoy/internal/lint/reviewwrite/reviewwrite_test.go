package reviewwrite_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/reviewwrite"
)

// A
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
