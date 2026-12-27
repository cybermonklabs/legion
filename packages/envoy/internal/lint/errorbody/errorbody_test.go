package errorbody_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/errorbody"
)

func TestRefusalsMustUseTheSharedWriter(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), errorbody.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/...")
}

func TestAWriterOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "counts"), errorbody.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/apirefusal")
}
