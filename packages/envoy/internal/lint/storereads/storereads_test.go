package storereads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/storereads"
)

const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

// A viewer read no record call of graphReads names (Closure, whose one record call names its read
// at run time, and whose writerSigned name is no constant, each itself reported) is reported, and
// so are a read taking no acting person that readsWithoutAViewer does not name (PlantedRead, one
// through a batch, and SignedRemovals, a read writerSigned names), and an entry of the census that
// names a viewer read, one that names a read that is gone, and one an init of a test file adds
// that names a read that is gone; viewer reads the census records (through a model.Actor, a
// *model.Actor and a batch), reads the census names (a function, a method by its receiver's type,
// a pointer receiver without its star, one an init adds, one writerSigned names), an unexported
// read, a function that reads nothing, one whose Queryer is spelled through an alias and a test
// file's read are not.
func TestAReadNeitherCensusHoldsIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), storereads.Analyzer, refsPackage)
}
