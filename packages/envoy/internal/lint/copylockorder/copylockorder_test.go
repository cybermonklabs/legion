package copylockorder_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/copylockorder"
)

// The rule of the deleted TestCopyLockComesBeforeEveryPendingRowAndEvent, in the roots that hold
// each shape: the // want rows of the two main packages cmd/server and cmd/dispatch read the order
// through an if, a switch, a loop, a deferred call, a go statement, a function passed to a call, to
// time.AfterFunc and to a Go method, an interface call, a literal and a function that runs in a
// transaction of its own. The plant of the deleted guard's control, a pending row cleared before
// the copy lock in docs' copiedAskSources, is reported by each of the three roots that hold docs,
// at docs' own line; a helper package no main package imports is reported by the test package
// that imports it, at the helper's line; and the same shape in that test's own _test.go file is
// not reported.
func TestEachRootReportsTheCopyLockTakenAfterAPendingRowOrAnEvent(t *testing.T) {
	t.Parallel()
	plant := "copylockorder: docs.copiedAskSources calls docs.lockProjectCopies, which takes the copy lock, after docs.clearSettlementPending, which takes a pending row (internal/dispatch/docs/docs.go:78:12)."
	expect(t, reported(t, analysistest.TestData(), "github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/internal/tested"),
		"cmd/dispatch: internal/dispatch/docs/docs.go:81: "+plant,
		"cmd/server: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/helper/helper.go:10: copylockorder: helper.Settle calls docs.TakeCopyLock, which takes the copy lock, after docs.MarkPending, which takes a pending row (internal/helper/helper.go:9:6).",
	)
}

// The rows of the deleted control TestCopyLockOrderGuardFollowsTheLockTakers, and of the guard's
// own census checks: lockProjectCopies renamed (the control's plant) and Ledger.Commit taking
// nothing are lock takers the rule finds no more, settleRoomWithin no longer appends the event it
// is listed as appending, and settleOwedNow, of OwnTransactionFunctions, is gone. Each is reported
// at the function's declaration, or at the package's clause where it is gone.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	gone := "cmd/server: internal/dispatch/docs/docs.go:3: copylockorder: "
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "stale"), "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/docs/docs.go:28: copylockorder: the rule sees docs.Service.settleRoomWithin take the copy lock, a pending row, and copylockorder.LockTakers says it takes the copy lock, a pending row, an event append",
		gone+"docs.Service.settleOwedNow, which copylockorder.OwnTransactionFunctions lists as running in a transaction of its own, is gone",
		gone+"the rule finds no function docs.Ledger.Commit, which copylockorder.LockTakers names as taking a pending row",
		gone+"the rule finds no function docs.lockProjectCopies, which copylockorder.LockTakers names as taking the copy lock",
	)
}

// A docs that declares no projectCopiesLock gives the rule no copy lock to tell, and is reported
// at its package clause; one whose copy lock is no advisory lock's statement, whose text the
// program summary does not keep, is reported at the constant.
func TestACopyLockTheRuleCannotTellIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "nolock"), "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/docs/docs.go:2: copylockorder: docs.projectCopiesLock, the statement the copy lock is taken with, is gone")
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "noadvisory"), "github.com/sjawhar/envoy/cmd/server"),
		`cmd/server: internal/dispatch/docs/docs.go:5: copylockorder: docs.projectCopiesLock, "select lock_project_copies($1)", holds no pg_advisory`)
}

// Each function the censuses name is in a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than in no root at all.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	var entries []copylockorder.Function
	entries = append(entries, copylockorder.OwnTransactionFunctions...)
	for _, taker := range copylockorder.LockTakers {
		entries = append(entries, taker.Function)
	}
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(entry.File))); err != nil {
			t.Errorf("%s names %s, which is no file of the module: %v", entry.Name, entry.File, err)
		}
	}
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs the analyzer over patterns of dir, holding each // want row of a pass's own files
// as analysistest holds it, and returns each diagnostic a pass reports in a file of another
// package as "<pass>: <file>:<line>: <message>", the pass named by its package's ID and the file
// by its path in the module, each less the module's path, sorted.
func reported(t *testing.T, dir string, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, copylockorder.Analyzer, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	var got, elsewhere []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		own := map[string]bool{}
		for _, file := range result.Pass.Files {
			own[result.Pass.Fset.File(file.Pos()).Name()] = true
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			if own[at.Filename] {
				continue
			}
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
			elsewhere = append(elsewhere, fmt.Sprintf(":%d:%d: unexpected diagnostic: %s", at.Line, at.Column, diagnostic.Message))
		}
	}
	// analysistest matches a diagnostic to the // want rows of the reporting pass's own files
	// alone, so it takes each of those for unexpected. Anything else it says is a fault.
	for _, complaint := range complaints.complaints {
		if !slices.ContainsFunc(elsewhere, func(suffix string) bool { return strings.HasSuffix(complaint, suffix) }) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	slices.Sort(got)
	return got
}

// expect holds got to want, line by line, each line of want the start of its line of got.
func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	matches := len(got) == len(want)
	for index := range want {
		if !matches {
			break
		}
		matches = strings.HasPrefix(got[index], want[index])
	}
	if !matches {
		t.Errorf("the roots report in other packages' files\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}
