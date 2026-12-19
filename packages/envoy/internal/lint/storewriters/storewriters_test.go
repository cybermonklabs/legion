package storewriters_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/storewriters"
)

// Over the register it imports (graphstoretest.StoreWriteCallSites): a site that names a writer
// and the register does not list is reported (the plant plantedStoreWrite, a writer passed on as a
// value, one named bare in the store's own package and through a dot import, one outside any
// function, and one in a file outside internal/dispatch, named from the module), and so are a
// listed site that names no writer any more (its function, its function gone from its file, its
// file gone from its package), a driver whose test no file a build with no tag selects declares (a
// method of its name, one in a file only a tagged build compiles, one in the external test package
// of a package that has internal test files, one of a directory outside internal/dispatch), a
// malformed driver in graphstoretest's register, a statement of a non-test file outside the
// store's own package and graphseedtest that writes the store's tables (in any case, over a line
// break, under the schema's name, outside any function, in a package below the store's directory),
// and a prior-lock site (graphstoretest.PlanBeforeWrite) that writes before it registers its plan
// (WriteRun, with no Register before its Write); a prior-lock site whose function is gone is
// reported only as a stale entry;
// the listed sites (a function, a method by its own name, a writer named bare in the store's
// package or through another name of it, a file outside internal/dispatch), a method of another
// type of a writer's name, a writer a comment names, a blank import, a test file, a read of the
// tables, the statements of the store's own package and of graphseedtest, and a driver an external
// test file declares where the package has no internal test file are not.
func TestAStoreWriterOffTheRegisterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), storewriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest",
		"github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/cmd/dispatch-seed")
}

// In a run built with a tag, a driver declared in a test file the tag leaves out and a build with
// no tag selects is read and counts, and one declared in a test file only the tag compiles does
// not.
func TestADriverIsReadAsABuildWithNoTagSelectsIt(t *testing.T) {
	// Not parallel: it sets GOFLAGS, which the package loader passes to go list (t.Setenv).
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -tags=basebuild"))
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "tagged"), storewriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/outbox")
}

// Each site storewriters.CallSites lists names a file of the module, and each driver a directory
// of the module that holds a _test.go file, so an entry whose file or package was moved or deleted
// fails here rather than in the pass of a package that is gone. It reads names, never content.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for site, driver := range storewriters.CallSites {
		file, _, _ := strings.Cut(site, "#")
		linttest.RequireFiles(t, fmt.Sprintf("the site %q of storewriters.CallSites", site), linttest.DispatchOrModule(file))
		directory, _, ok := strings.Cut(driver, "#")
		if !ok {
			continue
		}
		entries, err := os.ReadDir(linttest.FromTest(linttest.DispatchOrModule(directory)))
		if err != nil {
			t.Errorf("storewriters.CallSites names %s beside %s, whose directory is no directory of the module: %v", driver, site, err)
			continue
		}
		if !slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return strings.HasSuffix(entry.Name(), "_test.go") }) {
			t.Errorf("storewriters.CallSites names %s beside %s, whose directory holds no _test.go file", driver, site)
		}
	}
}
