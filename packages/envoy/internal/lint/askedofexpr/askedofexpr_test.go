package askedofexpr_test

import (
	"path/filepath"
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

// If this test fails because it is brittle, delete it.
func TestTheRuleFilesJoinThatIsNoLeftJoinIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "innerjoin"), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql")
}
