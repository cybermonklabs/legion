package copyrule_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/copyrule"
)

// A
// statement of the rule named outside its definitions and Holder's body (a caller in api, the
// plant in the outbox's copyHolder, a second reader beside the definitions and one beside Holder,
// a method named Holder), and a fragment of its SQL in a string there (an inlined copy, a copy
// beside the definitions), are reported; the definitions, Holder's body, a test file, another
// read of events and the rule's own patterns are not.
func TestAReaderOfTheCopyRuleBesideHolderIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), copyrule.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/model",
		"github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule")
}

// Each road of a mention's copy, the API's and the outbox's, that no longer names copyrule.Holder
// is reported at its package clause.
func TestARoadThatCallsNoHolderIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), copyrule.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/outbox")
}

// Each file and package directory the rule names is one of the module, packages/envoy, so a file
// that was moved or renamed fails here rather than leaving the rule a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, path := range append([]string{copyrule.RuleFile, copyrule.HolderFile}, copyrule.Callers...) {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(path))); err != nil {
			t.Errorf("the code-rule analyzer copyrule names %s, which is no file of the module: %v", path, err)
		}
	}
}
