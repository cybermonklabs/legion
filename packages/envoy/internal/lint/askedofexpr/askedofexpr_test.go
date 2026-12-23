package askedofexpr_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A reader that copies the rule (handAskOn) is reported at its name and its copy. A reader
// that drops the shared constant (AskWaitsOn) is reported too. The other fixture cases cover
// the distinct SQL spellings, allowed references in both packages, and ignored test files.
func TestACopyOfTheRuleOutsideTheRuleFileIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// asks.go gone from inboxsql, with the reads of both packages, and asks.go spelling the rule twice
// and its join never, are each reported.
func TestTheRuleFileSpellingTheRuleOtherThanOnceIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql",
		"github.com/sjawhar/envoy/internal/dispatch/api")
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "twice"), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql")
}

// askedofexpr.RuleFile is a file of the module, packages/envoy, so a rule that was moved fails
// here rather than leaving the analyzer a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequireFiles(t, "askedofexpr.RuleFile", askedofexpr.RuleFile)
}
