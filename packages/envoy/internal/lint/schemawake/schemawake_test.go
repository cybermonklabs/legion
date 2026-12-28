package schemawake_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/schemawake"
)

var packages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes",
	"github.com/sjawhar/envoy/cmd/dispatch",
}

// If this test fails because it is brittle, delete it.
func TestAHandleOfTheSchemaChannelIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), schemawake.Analyzer, packages...)
}

// If this test fails because it is brittle, delete it.
func TestEachOtherBranchIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"handles", "stale", "plant", "twice", "two"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), schemawake.Analyzer, packages...)
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), schemawake.Analyzer, packages[0])
}
