package askedofexpr_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A read of the seven that spells the rule in place of the constant (the plant in handAskOn) is
// reported at its name and at its copy, and a copy of the rule outside inboxsql's asks.go in each
// spelling the needle reads (no qualifier, spaced, a quoted qualifier holding a doubled quote, one
// past ASCII, coalesce, a schema and a table in capitals, the column in capitals, quoted, and
// quoted with U&, a qualifier quoted with U&, with and without its UESCAPE clause, a comment) and a
// copy of its join are reported; the rule and its join in asks.go, the reads of both packages that
// name the constant, another column, a quoted column in capitals, an escaped quote, a coalesce with
// no asked_of, a test file and the rule's own pattern are not.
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
