package headsreads_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headsreads"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// deliveryPackage is the package the rule reads.
const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// A type that holds an answer shape (directly, and through another such type), a function taking
// one as a parameter and a method taking one as its receiver, a field of a process-held type that
// processHolds does not name (lastAnswers on Branches), a name processHolds holds that is no
// field, no type or no struct, a function and a method taking HeadAnswers that the registry does
// not name, a stale name of answeredReads and of each field of a read's row, a row the rule cannot
// read, a read whose function does not reach its statement, and an exported function that reaches
// a read's statement directly or through a helper, are reported; the registered reads, a read
// whose function reaches its statement through an interface's method, read as every method of
// that name, a shape that holds answers, a constructor that stores a statement into a
// headsStatement field, a caller that reaches a statement through its read's own function, an
// unexported helper that reaches one, an embedded field named by its type, a file go build does
// not select, and a test file's types and functions are not.
func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), headsreads.Analyzer, deliveryPackage)
}

// A test pass of package delivery whose test files declare no processHolds reports the absence
// at the package clause of the first file.
func TestAGoneCensusIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), "nocensus"), headsreads.Analyzer, deliveryPackage)
}
