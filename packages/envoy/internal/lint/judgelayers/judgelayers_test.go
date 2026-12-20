package judgelayers

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A routeLayers that wraps a route's handler from routeLayerTable's loop alone, and a judgeStep
// that calls nothing but the table's applies and judge in its loop and the calls JudgeStepCalls
// names, are not reported.
func TestLayersWrappedAndJudgedFromTheTableAloneAreNotReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "table"), Analyzer, apiPackage)
}

// A layer routeLayers wraps the handler in after the table's loop, by an assignment of handler or
// in its return, and a predicate judgeStep calls outside the table's loop, are each reported.
func TestALayerOrAPredicateOutsideTheTableIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "outside"), Analyzer, apiPackage)
}
