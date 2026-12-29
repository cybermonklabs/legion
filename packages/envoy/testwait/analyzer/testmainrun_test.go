package analyzer

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestReportsOnlyGoTestRun(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "bypass", "github.com/cybermonklabs/legion/packages/envoy/testwait")
}
