package searchvector

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	apiTestPackage   = "github.com/sjawhar/envoy/internal/dispatch/api"
	storeTestPackage = "github.com/sjawhar/envoy/internal/dispatch/store"
)

// testAllowed is the allowed list of the tree at testdata: a function, a package-level value and
// the function that names it.
var testAllowed = map[string]string{
	"internal/dispatch/api/search.go: rowArm":  "a GIN arm, named by its function",
	"internal/dispatch/store/items.go: upsert": "a writer, named by its package-level value",
	"internal/dispatch/store/items.go: write":  "the function that runs upsert",
}

// A read of the search column of search_items is reported: by an alias of the table, in capitals
// across lines with a schema and an as, by the table's name, beside a join of another table, in a
// fragment of package api that binds s to no relation, in a using list, and outside any function.
// The vector a row is read by, the column of another table or of a subquery or of a relation built
// at run time named s, a longer column, another table's column, a write of the column, a fragment
// outside package api, an allowed reader and a test file's read are not.
func TestAReadOfTheSearchColumnOfSearchItemsIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed), apiTestPackage, storeTestPackage)
}

// An entry of Allowed whose reader reads the column no longer is reported at its declaration.
func TestAnAllowedReaderThatReadsNothingIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(testAllowed), apiTestPackage)
}

// Each file Allowed names is a file of the module, so an entry whose file was moved or deleted
// fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for where := range Allowed {
		file, _, _ := strings.Cut(where, ": ")
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of searchvector.Allowed", where), file)
	}
}
