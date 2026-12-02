package revieworder_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/revieworder"
)

// The rule of the deleted TestEveryReviewReadOrdersByReviewOrder, with the shapes its control
// TestTheReviewOrderGuardReadsBothOrders judged as rows: the order 0120 replaced (the plant in
// loadReviews among them), through a join and an alias, an order by another column with
// ReviewOrder in no clause, either of two windows in the old order, and the reviews' own id
// beside ReviewOrder are reported; ReviewOrder, a read that orders nothing, another table's
// order and id, a join that picks no newest row, a test file and the rule's own pattern are not.
func TestAReviewReadOrderedOtherwiseIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), revieworder.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}
