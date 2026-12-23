package issuecolumns_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

// A write of an issue's status,
// labels or parent outside the named writers, in each shape the rule reads (the plant in
// readHandoffBodies, updates, an insert, a copy, two CopyFroms, a set call and a fragment of an
// update), in api beside the judged writer, in a directory named as the seeding tool's is, and
// beside each fixture writer's file, is reported; the named writers' writes, code that writes
// none of the three, a test file and the rule's own pattern are not.
func TestAWriteOutsideTheJudgedWritersIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), issuecolumns.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/cmd/dispatch-seeder",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed",
		"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest",
		"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest")
}
