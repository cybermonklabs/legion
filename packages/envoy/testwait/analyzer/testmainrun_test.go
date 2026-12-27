package analyzer

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestReportsOnlyGoTestRun(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "bypass", "github.com/sjawhar/envoy/testwait")
}

// Attempt 1 of one measurement.
