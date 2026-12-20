package goingauthorrule_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/goingauthorrule"
)

const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

func TestACopyOfTheAuthorRuleIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), goingauthorrule.Analyzer, apiPackage)
}

func TestAMissingCallIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "missing"), goingauthorrule.Analyzer, apiPackage)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nofile"), goingauthorrule.Analyzer, apiPackage)
}
