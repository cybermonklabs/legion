package changelocktakers_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/changelocktakers"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// deliveryPackage is the package the rule reads.
const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// A function whose body names queueLockChanges or lockChangesStatement and that changeLockGoTakers
// does not name is reported (plantedLockTaker; one in a function literal of its body; one naming
// both, whose census entry names the queue alone; one handing the queue on as a value), and so
// are a key of the census whose function is gone, one that names a taker's function under another
// file, one whose function names the queue only in a comment, and a key the rule cannot read;
// takers the census names (a function naming the queue twice, a method by its own name), a name
// outside every function's body and a test file's taker are not.
func TestATakerTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), changelocktakers.Analyzer, deliveryPackage)
}

// A test pass with no census is reported at the package clause of delivery's first file, and a
// census that is no composite literal at its value.
func TestAGoneCensusIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "notliteral"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), changelocktakers.Analyzer, deliveryPackage)
	}
}
