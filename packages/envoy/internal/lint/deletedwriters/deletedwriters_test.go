package deletedwriters_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/deletedwriters"
)

// packages are the two packages the rule reads, docs and pmdoc, which docs imports.
var packages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/docs",
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc",
}

// The rule of scanForTheDeletedWriters, the parsing part of the deleted
// TestAnAnswerIsHeldOnceOnTheAskNode: a declaration of IsAnswerAttribute (the plant, in pmdoc) or
// setAskServerAttributes (a method in pmdoc, a function in docs) is reported; the kept
// rollWindowAskAttributes, which opens with its fleet guard, the kept restoresApprovedText,
// another name, and a test file's declaration are not.
func TestADeletedWriterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), deletedwriters.Analyzer, packages...)
}

// Each shape of rollWindowAskAttributes that does not open with `if !<ident> { return nil }` is
// reported (another statement first, a condition with no not, a not of no identifier, a guard of
// two statements, a bare return, a return of another value, an empty body), and the guarded one
// is not; restoresApprovedText declared in pmdoc is a kept function of docs' pass, through
// pmdoc's fact.
func TestARollWindowHelperWithoutItsFleetGuardIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "guard"), deletedwriters.Analyzer, packages...)
}

// Neither package declaring a kept function is reported at docs' package clause, for each; pmdoc
// declaring both is not.
func TestAGoneKeptFunctionIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"gone", "inpmdoc"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), deletedwriters.Analyzer, packages...)
	}
}
