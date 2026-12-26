package codeliterals

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAWireNameSpelledOutsideApicodeIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/...",
		"github.com/sjawhar/envoy/going/agentwire",
		"github.com/sjawhar/envoy/internal/other")
}
