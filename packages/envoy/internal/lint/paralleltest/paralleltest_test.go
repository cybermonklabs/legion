package paralleltest

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// If this test fails because it is brittle, delete it.
func TestATopLevelTestOfAListedPackageCallsParallelOrStatesWhyItRunsAlone(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/mergebot",
		"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner")
}
