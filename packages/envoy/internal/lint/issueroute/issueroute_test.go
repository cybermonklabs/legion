package issueroute_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/issueroute"
)

// The Go half of the deleted TestOnlyTheIssuePatchWritesTheRoute, with the rows of its control
// TestTheRouteWriterGuardSeesAPlantedWriter: a statement that writes an issue's route (the plant
// in lockCommentOwner, an update over several lines, an insert, a copy and updates under an alias,
// only and a schema, one built from a constant and one around a call) and a set("route", ...)
// call outside the PATCH, in api or another package, are reported; the PATCH's one call, another
// column, a read of the route, a test file, a method named set and the rule's own pattern are not.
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

// issueroute.Writer is a file of the module, packages/envoy, so a PATCH that was moved or renamed
// fails here rather than leaving the rule a file it never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(issueroute.Writer))); err != nil {
		t.Errorf("issueroute.Writer names %s, which is no file of the module: %v", issueroute.Writer, err)
	}
}
