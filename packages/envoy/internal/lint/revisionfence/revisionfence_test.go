package revisionfence_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/revisionfence"
)

const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

// If this test fails because it is brittle, delete it.
func TestARevisionWrittenOutsideTheFenceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), revisionfence.Analyzer,
		refsPackage,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/cmd/seed",
		"github.com/sjawhar/envoy/internal/other")
}
