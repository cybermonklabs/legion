package program_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestAFunctionHandedToAnInterfaceMethodFillsNoField(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/flows")
}
