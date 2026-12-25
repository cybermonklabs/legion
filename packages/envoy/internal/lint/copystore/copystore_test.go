package copystore_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/copystore"
)

func TestOnlyTheOneEndReadsASizeRefusalOnACopyPath(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), copystore.Analyzer,
		"github.com/sjawhar/envoy/cmd/listener", "github.com/sjawhar/envoy/internal/other")
}

func TestACopyPathTheListNamesAndThePackageNoLongerDeclaresFailsTheRule(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "renamed"), copystore.Analyzer, "github.com/sjawhar/envoy/cmd/listener")
}
