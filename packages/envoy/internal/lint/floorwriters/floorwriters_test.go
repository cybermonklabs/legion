package floorwriters_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/floorwriters"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// docsPackage is the package the rule reads.
const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

// A call of a writer of a document's history that floorwriters.Callers does not name is reported
// at its selector (the plant plantedWrite; a listed declaration that calls a writer its entry does
// not name; a writer an embedded store promotes; ygo's prune through ygo's own interface; a method
// value; a method expression outside every function), and so is an entry that names no such call
// (its declaration calls the writer no more, its declaration is gone, its file is gone) and a key
// of the census the rule cannot read; the listed calls, a reader of the store, ygo's load, a
// method of a writer's name on another package's type, a function of another package or of this
// one, a field, a comment and a test file's call are not.
func TestAnUnclassifiedCallerOfAHistoryWriterIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), floorwriters.Analyzer, docsPackage)
}

// A test pass with no census is reported at the package clause of docs' first file, and a census
// that is no composite literal at its value; neither reads a caller.
func TestAGoneOrUnreadableCensusIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "notliteral"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), floorwriters.Analyzer, docsPackage)
	}
}

// Each entry of floorwriters.Callers names a file of the module, so an entry whose file was moved
// or deleted fails here as well as in the pass of its package, and has one of the classes and a
// reason, so no caller is waved through unexplained.
func TestEveryEntryNamesAFileOfTheModuleWithItsClassAndReason(t *testing.T) {
	t.Parallel()
	for caller, decision := range floorwriters.Callers {
		entry := fmt.Sprintf("the entry %s#%s calling %s of floorwriters.Callers", caller.File, caller.Declaration, caller.Writer)
		linttest.RequireFiles(t, entry, linttest.DispatchOrModule(caller.File))
		if !slices.Contains(floorwriters.Classes, decision.Class) {
			t.Errorf("%s has the class %q, which is none of floorwriters.Classes", entry, decision.Class)
		}
		if strings.TrimSpace(decision.Reason) == "" {
			t.Errorf("%s gives no reason", entry)
		}
	}
}
