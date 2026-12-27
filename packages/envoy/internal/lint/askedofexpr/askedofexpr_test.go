package askedofexpr_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
)

// If this test fails because it is brittle, delete it.
func TestACopyOfTheRuleOutsideTheRuleFileIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// Attempt 3 of one measurement.
