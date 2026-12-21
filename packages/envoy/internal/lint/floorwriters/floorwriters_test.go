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

const (
	// docsPackage is the package whose test files hold the census of the writers.
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
	// docsTest is the ID of docs' test variant, the one pass that holds the census to the rule's
	// writers.
	docsTest = docsPackage + " [" + docsPackage + ".test]"
)

// A call of a writer of a document's history that floorwriters.Callers does not name is reported
// at its selector, in the pass of its own package: in docs (the plant plantedWrite; a listed
// declaration that calls a writer its entry does not name; a writer an embedded store promotes;
// ygo's prune through ygo's own interface; a method value; a method expression outside every
// function), in api (the plant plantedAPIWrite, through docs' store) and in a command
// (cmd/dispatch's main, through docs' Postgres store). So is an entry that names no such call (its
// declaration calls the writer no more, its declaration is gone, its file is gone), a key of the
// census the rule cannot read, and in docs' test pass a census that names a writer the rule's
// list does not, or leaves one of them out. The listed calls, a reader of the store, ygo's load, a
// method of a writer's name on another package's type, a function of another package or of this
// one, a field, a comment, a test file's call and a call in a package outside internal/dispatch
// and cmd are not.
func TestAnUnclassifiedCallerOfAHistoryWriterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), floorwriters.Analyzer,
		docsPackage,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/internal/outside")
}

// A test pass of docs whose files declare no census is reported at the package clause of its first
// file, and a census that is no composite literal at its value; either way every pass still judges
// the callers of the writers the rule lists. Each tree's docs package holds no file of the entries
// of floorwriters.Callers, so each pass also reports every entry of docs as calling nowhere, which
// TestAnUnclassifiedCallerOfAHistoryWriterIsReported holds, and which this test leaves out.
func TestAGoneOrUnreadableCensusIsReported(t *testing.T) {
	t.Parallel()
	const planted = "internal/dispatch/docs/service.go:11: floorwriters: docs/service.go#plantedWrite calls AppendUpdateTx, a writer of a document's history (historyWriters), and floorwriters.Callers does not name it: "
	for tree, want := range map[string][]string{
		"nocensus": {
			docsPackage + " " + planted,
			docsTest + " internal/dispatch/docs/service.go:2: floorwriters: no test file of package docs declares historyWriters with a value, so nothing holds floorwriters' list of writers to the methods of VersionedStore that store to a document's history",
			docsTest + " " + planted,
		},
		"notliteral": {
			docsPackage + " " + planted,
			docsTest + " internal/dispatch/docs/read_floor_test.go:9: floorwriters: historyWriters is no composite literal, so the rule cannot read the writers of a document's history it names",
			docsTest + " " + planted,
		},
	} {
		got, _ := linttest.Diagnostics(t, filepath.Join(analysistest.TestData(), tree), floorwriters.Analyzer, docsPackage)
		got = slices.DeleteFunc(got, func(line string) bool {
			return strings.Contains(line, ": floorwriters: floorwriters.Callers names docs/")
		})
		slices.Sort(want)
		if len(got) != len(want) || !slices.EqualFunc(got, want, strings.HasPrefix) {
			t.Errorf("%s: the diagnostics are\n\t%s\nwant lines starting\n\t%s", tree, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
		}
	}
}

// A raise of a document's read floor (RaiseReadFloorTx) is refused unless its entry is of
// HoldBeforeFloor and names a declaration of its file whose creationhold.Read comes first: a
// raise in a declaration that names itself as the hold read and reads no hold (SeedText), one
// that reads the hold only after its raise (RebuildDocument), and one no entry names
// (plantedRaise) are each reported at the raise; a raise whose entry names the declaration that
// reads the hold and then calls it (recordLiveOperation, read by applyLiveOperation) is not.
func TestAFloorWriterWithoutTheHoldReadIsRefused(t *testing.T) {
	t.Parallel()
	got, _ := linttest.Diagnostics(t, filepath.Join(analysistest.TestData(), "holdread"), floorwriters.Analyzer, docsPackage)
	got = slices.DeleteFunc(got, func(line string) bool {
		return strings.Contains(line, ": floorwriters: floorwriters.Callers names docs/")
	})
	const noHoldRead = " raises a document's read floor (RaiseReadFloorTx) with no creation hold read before it"
	want := []string{
		docsPackage + " internal/dispatch/docs/mutation.go:24: floorwriters: docs/mutation.go#Service.SeedText" + noHoldRead,
		docsPackage + " internal/dispatch/docs/rebuild.go:7: floorwriters: docs/rebuild.go#Service.RebuildDocument" + noHoldRead,
		docsPackage + " internal/dispatch/docs/rebuild.go:18: floorwriters: docs/rebuild.go#Service.plantedRaise calls RaiseReadFloorTx, which raises a document's read floor, and floorwriters.Callers does not name it",
	}
	slices.Sort(want)
	if len(got) != len(want) || !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("the diagnostics are\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// Each entry of floorwriters.Callers names a file of the module, so an entry whose file or package
// was moved or deleted fails here as well as in the pass of its package, which a package that is
// gone no longer has, and has one of the classes and a reason, so no caller is waved through
// unexplained.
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
