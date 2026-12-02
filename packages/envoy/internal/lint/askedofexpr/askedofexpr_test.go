package askedofexpr_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
)

// The Go half of the deleted TestOneExpressionDecidesWhoWaitsInOneSpelling, with its planted Go
// rows: a read of the six that spells the rule in place of the constant (the plant in handAskOn)
// is reported at its name and at its copy, and a copy of the rule outside ask_rows.go in each
// spelling the needle reads (no qualifier, spaced, a quoted qualifier holding a doubled quote, one
// past ASCII, a schema and a table in capitals, a comment) and a copy of its join are reported;
// the rule and its join in ask_rows.go, the reads that name the constant, another column, an
// escaped quote, a coalesce with no asked_of, a test file and the rule's own pattern are not.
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
	if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(askedofexpr.RuleFile))); err != nil {
		t.Errorf("askedofexpr.RuleFile names %s, which is no file of the module: %v", askedofexpr.RuleFile, err)
	}
}
