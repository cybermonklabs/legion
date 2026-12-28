package issuecolumns_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/issuecolumns"
)

// If this test fails because it is brittle, delete it.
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
