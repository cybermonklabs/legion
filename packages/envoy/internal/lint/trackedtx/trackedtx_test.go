package trackedtx_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/trackedtx"
)

func TestATrackedTxBuiltOutsideItsConstructorIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), trackedtx.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/dispatch/api")
}
