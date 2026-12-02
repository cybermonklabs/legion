package querykeys_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/querykeys"
)

// The rule of the deleted TestEveryQueryKeyAHandlerReadsIsNamedByItsParameters, with the
// planted source of TestTheQueryKeyWalkSeesEveryFormThisPackageReadsAKeyIn as rows: a key read in
// each of the six forms that no struct names (Get and Has on a name holding the query, an index
// of it, an index and a Get of the r.URL.Query() call, FormValue), the plant in listIssues, a key
// only another file's route names, a Get of a multipart body's field, a FormValue no body names,
// an element of a ranged-over slice and of a ranged-over literal, a helper's key no route names,
// a read through a parameter no entry pins, and a declaration whose query the rule cannot read
// are reported; a key its route's query struct names, a key of querykeys.Exceptions, a header, a
// multipart body's fields read with FormValue and PostFormValue, a helper's key any route names,
// the pinned reads and a test file's read are not.
func TestAKeyNoParametersStructNamesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), querykeys.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

// An entry of querykeys.ReadsThroughAHelper whose file is gone is reported at the package clause
// of the first file, one whose file holds fewer such reads at that file's package clause, and a
// file that holds more at each of its reads.
func TestAStaleOrOutgrownEntryIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), querykeys.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

// Each entry of querykeys.ReadsThroughAHelper names a file of package api, so a file that was
// renamed fails here as well as in the rule.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, entry := range querykeys.ReadsThroughAHelper {
		file, _, _ := strings.Cut(entry, ": ")
		path := filepath.Join("..", "..", "dispatch", "api", file)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("querykeys.ReadsThroughAHelper's entry %q names %s, which is no file of package api: %v", entry, path, err)
		}
	}
}
