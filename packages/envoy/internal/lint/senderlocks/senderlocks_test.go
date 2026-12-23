package senderlocks_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/senderlocks"
)

const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// If this test fails because it is brittle, delete it.
func TestALockSiteTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), senderlocks.Analyzer, apiPackage)
}
