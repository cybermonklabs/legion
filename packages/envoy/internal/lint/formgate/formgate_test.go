package formgate_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/formgate"
)

// If this test fails because it is brittle, delete it.
func TestTheFormGateCensusesHoldTheCode(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), formgate.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}
