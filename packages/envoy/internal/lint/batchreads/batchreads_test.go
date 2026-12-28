package batchreads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/batchreads"
)

func TestAReadOfTheBatchesWithoutItsReadersConditionIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), batchreads.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore")
}
