package flusherror_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/flusherror"
)

// A Flush() of a type under internal/dispatch with no FlushError() error is reported, and so is
// one whose FlushError answers no error; a type whose FlushError is declared beside it or in
// another file of the package, a Flush that takes an argument, a test file's writer and a writer
// outside internal/dispatch are not.
func TestAFlushWithNoFlushErrorIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), flusherror.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/cmd/other")
}
