package decisionsdoc_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/decisionsdoc"
)

// apiPackage is the package the rule reads.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A method (the plant's shape) or a function named issueDecisionsDocument in api is reported;
// keepDecision, another name, a function value under the reader's name and a declaration in
// another package are not.
func TestAReaderOfTheDecisionsDocumentIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), decisionsdoc.Analyzer, apiPackage,
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// An api whose non-test files declare no keepDecision is reported at its first file's package
// clause, though a test file declares one; that test file's issueDecisionsDocument is not.
func TestAGoneKeepIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), decisionsdoc.Analyzer, apiPackage)
}

// An api whose non-test files declare keepDecision as a function, not a method, is not reported.
func TestAKeepDeclaredAsAFunctionIsKept(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "function"), decisionsdoc.Analyzer, apiPackage)
}
