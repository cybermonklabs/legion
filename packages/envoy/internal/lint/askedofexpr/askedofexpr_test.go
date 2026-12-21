package askedofexpr_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The analyzer reports both a copied expression (handAskOn) and a read that no longer uses it
// (AskWaitsOn). Neither declaration can disappear from the nine-read census without a diagnostic.
func TestACopyOfTheRuleOutsideAskRowsIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), askedofexpr.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// ask_rows.go gone, with the reads, and ask_rows.go spelling the rule twice and its join never,
// are each reported.
func TestAskRowsSpellingTheRuleOtherThanOnceIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"gone", "twice"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), askedofexpr.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
	}
}

// askedofexpr.RuleFile is a file of the module, packages/envoy, so a rule that was moved fails
// here rather than leaving the analyzer a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequireFiles(t, "askedofexpr.RuleFile", askedofexpr.RuleFile)
}
