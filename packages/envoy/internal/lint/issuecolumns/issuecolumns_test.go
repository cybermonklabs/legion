package issuecolumns_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

// The rule of the deleted TestOnlyTheJudgedWritersWriteAnIssuesStatusLabelsOrParent, with the
// rows of its control TestTheJudgedWriterGuardSeesAPlantedWriter: a write of an issue's status,
// labels or parent outside the named writers, in each shape the rule reads (the plant in
// readHandoffBodies, updates, an insert, a copy, two CopyFroms, a set call and a fragment of an
// update), in api beside the judged writer, in a directory named as the seeding tool's is, and
// beside each fixture writer's file, is reported; the named writers' writes, code that writes
// none of the three, a test file and the rule's own pattern are not.
func TestAWriteOutsideTheJudgedWritersIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), issuecolumns.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/cmd/dispatch-seeder",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed",
		"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest")
}

// A named writer in which the rule finds no write (a file, a directory, a file gone), a judged
// writer that names the plan's check in no call of it, and a check whose first statement is
// another check, are reported.
func TestAWriterThatWritesNothingOrSkipsTheGuardIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), issuecolumns.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest")
}

// Each shape of refuseIssueWritePlan the deleted control held to not opening with R26's guard is
// reported: the guard as a statement with no if, its refusal dropped, another error returned,
// another function called first, an empty body, and the guard first in another function.
func TestACheckThatDoesNotOpenWithTheGuardIsReported(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"noif", "dropped", "othererror", "otherfunction", "empty", "elsewhere"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), "guard", shape), issuecolumns.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
	}
}

// A call of refuseIssueWritePlan as a function is a call of the check, as a method's is.
func TestAPlainCallOfTheCheckIsACall(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "plaincall"), issuecolumns.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

// Each writer issuecolumns.Writers names is a file or a directory of the module, packages/envoy,
// so an entry whose file was moved or deleted fails here rather than leaving the rule a writer it
// never reads.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, writer := range issuecolumns.Writers {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(strings.TrimSuffix(writer.Path, "/")))); err != nil {
			t.Errorf("issuecolumns.Writers names %s, which is no file of the module: %v", writer.Path, err)
		}
	}
}
