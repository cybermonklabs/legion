package evalsimports_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/evalsimports"
)

// The rule of the deleted TestTheReadingImportsNothingItIsComparedWith: an import of a package of
// this module by a non-test file of the reading or its command is reported, named as the
// computation the reading is compared with where it is one of them or below one (the plant,
// legion/metrics, among them), and as a package of this module otherwise, in any form of import
// (named, blank, dot); the reading itself, the standard library, a module whose path only starts
// like this one's, a test file's import, and a package below the reading that is neither it nor
// its command are not.
func TestAnImportOfTheModuleByTheReadingIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), evalsimports.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/evals/independent",
		"github.com/sjawhar/envoy/internal/dispatch/evals/independent/cmd",
		"github.com/sjawhar/envoy/internal/dispatch/evals/independent/internal/sidecar")
}
