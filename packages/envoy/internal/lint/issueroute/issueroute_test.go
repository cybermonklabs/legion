package issueroute_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/issueroute"
)

// A statement that writes an issue's route (the plant in lockCommentOwner, an update over several
// lines, an insert, a copy and updates under an alias, only and a schema, one built from a
// constant and one around a call), in api, in the PATCH's own file and in another package, and a
// set("route", ...) call outside the PATCH are reported; the PATCH's one call, another column, a
// read of the route, a test file, a method named set and the rule's own pattern are not.
func TestAWriteOfTheRouteOutsideThePatchIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), issueroute.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// The PATCH holding another number of set("route", ...) calls than the rule's, and the PATCH's
// file gone, are each reported at the package clause.
func TestAPatchOfAnotherCountIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"counts", "gone"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), issueroute.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
	}
}

func TestOnlyOneInsertMaySetTheOfflineSeedsRoute(t *testing.T) {
	t.Parallel()
	const seed = "github.com/sjawhar/envoy/going/eval"
	analysistest.Run(t, analysistest.TestData(), issueroute.Analyzer, seed)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), issueroute.Analyzer, seed)
}

// issueroute.Writer is a file of the module, packages/envoy, so a PATCH that was moved or renamed
// fails here rather than leaving the rule a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequireFiles(t, "issueroute.Writer", issueroute.Writer)
	linttest.RequireFiles(t, "issueroute.SeedWriter", issueroute.SeedWriter)
}
