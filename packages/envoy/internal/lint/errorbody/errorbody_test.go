package errorbody_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/errorbody"
)

func TestOnlyAnEmptyRouteBodyMarkerSitsOutsideTheWriter(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), errorbody.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}
