package querykeys_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/querykeys"
)

// If this test fails because it is brittle, delete it.
func TestAKeyNoParametersStructNamesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), querykeys.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}
