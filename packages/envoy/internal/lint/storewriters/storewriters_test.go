package storewriters_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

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
// malformed driver in graphstoretest's register, and a statement of a non-test file outside the
// store's own package and graphseedtest that writes the store's tables (in any case, over a line
// break, under the schema's name, outside any function, in a package below the store's directory);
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
