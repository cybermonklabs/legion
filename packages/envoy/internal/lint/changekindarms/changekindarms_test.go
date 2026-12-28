package changekindarms_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/changekindarms"
)

var packages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/delivery",
}

// If this test fails because it is brittle, delete it.
func TestAKindWithNoArmIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), changekindarms.Analyzer, packages...)
}
