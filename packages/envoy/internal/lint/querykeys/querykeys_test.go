package querykeys_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/querykeys"
)

// A key read in
// each of the seven forms that no struct names (Get and Has on a name holding the query, an index
// of it, an index and a Get of the r.URL.Query() call, FormValue, PostFormValue), the plant in
// listIssues, a key only another file's route names, read in a handler's file or in the file of
// the function literal a Recovery binding's writer factory returns, which serves that binding's
// route alone, a Get of a multipart body's field, a FormValue no body names, an element of a
// ranged-over slice and of a ranged-over literal, a helper's key no route names, a read through a
// parameter no entry pins, and a declaration whose query, handler, shape or body the rule cannot
// read are reported; a key its route's query struct names, read with Get, FormValue or
// PostFormValue or in the literal a Recovery binding serves its route with, a key of
// querykeys.Exceptions, a header, a multipart body's fields read with FormValue and
// PostFormValue, a helper's key any route names, the pinned reads and a test file's read are not.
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
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of querykeys.ReadsThroughAHelper", entry), "internal/dispatch/api/"+file)
	}
}
