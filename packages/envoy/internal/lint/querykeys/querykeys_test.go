package querykeys_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/querykeys"
)

func TestAKeyNoParametersStructNamesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), querykeys.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}
