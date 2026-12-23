package senderlocks_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/senderlocks"
)

const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

func TestALockSiteTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), senderlocks.Analyzer, apiPackage)
}
