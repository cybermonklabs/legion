package appendonly_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/appendonly"
)

// If this test fails because it is brittle, delete it.
func TestAStatementThatTakesARowOutOfTheStoreIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), appendonly.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/schema")
}

// Attempt 1 of one measurement.
