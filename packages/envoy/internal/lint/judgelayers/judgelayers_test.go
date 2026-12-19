package judgelayers

import (
	"maps"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A judgeStep that calls each wrapper's predicate in the order a request meets the wrappers, a stop
// passed over and then the judge, is not reported.
func TestAJudgeStepThatFollowsRouteLayersIsNotReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "follows"), Analyzer, apiPackage)
}

// A wrapper the census holds no row for, a stop of it with no reason, a predicate judgeStep calls
// that it holds no row for, and two predicates called in the other order are each reported.
func TestAJudgeStepThatSwapsOrSkipsALayerIsReported(t *testing.T) {
	t.Parallel()
	census := maps.Clone(LayerPredicates)
	census["varyOnAsks"] = LayerPredicate{}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "swapped"), newAnalyzer(census), apiPackage)
}
