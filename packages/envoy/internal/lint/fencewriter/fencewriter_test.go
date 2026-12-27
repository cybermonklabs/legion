package fencewriter_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/fencewriter"
)

func TestAWriteOfTheFenceOutsideRaiseFenceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), fencewriter.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/legion")
}
