package copylockorder_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/copylockorder"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The rule in the roots that hold each shape: the // want rows of the two main packages cmd/server
// and cmd/dispatch read the order through an if, a switch, a loop, a deferred call, a go
// statement, a function passed to a call, to time.AfterFunc, to the AfterFunc of the module's
// clock and of its fake, to the AfterFunc of a package AfterFuncPackages does not list and to a Go
// method, an interface call, a call of a method made through an interface that embeds the one
// declaring it, which reaches the types that implement the embedding interface and no other
// implementation of the declaring one, a call through an interface that an instance of a generic
// type implements, a call through a variable and through a field, a literal, a branch that ends at
// its panic, an update of a pending row and a function that runs in a transaction of its own. The
// plant, a pending row cleared before the copy lock in docs' copiedAskSources, is reported by each
// of the three roots that hold docs, at docs' own line; a helper package no main package imports
// is reported by the test package that imports it, at the helper's line; and the same shape in
// that test's own _test.go file is not reported.
func TestEachRootReportsTheCopyLockTakenAfterAPendingRowOrAnEvent(t *testing.T) {
	t.Parallel()
	plant := "copylockorder: docs.copiedAskSources calls docs.lockProjectCopies, which takes the copy lock, after docs.clearSettlementPending, which takes a pending row (internal/dispatch/docs/docs.go:78:12)."
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), copylockorder.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/internal/tested"),
		"cmd/dispatch: internal/dispatch/docs/docs.go:81: "+plant,
		"cmd/server: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/helper/helper.go:10: copylockorder: helper.Settle calls docs.TakeCopyLock, which takes the copy lock, after docs.MarkPending, which takes a pending row (internal/helper/helper.go:9:6).",
	)
}

// The censuses' stale entries: lockProjectCopies renamed (the plant) and Ledger.Commit taking
// nothing are lock takers the rule finds no more, settleRoomWithin no longer appends the event it
// is listed as appending, and settleOwedNow, of OwnTransactionFunctions, is one the rule finds no
// more. Each is reported at the function's declaration, or at the package's clause where the rule
// finds no function of the name.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	gone := "cmd/server: internal/dispatch/docs/docs.go:3: copylockorder: "
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), copylockorder.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/docs/docs.go:28: copylockorder: the rule sees docs.Service.settleRoomWithin take the copy lock, a pending row, and copylockorder.LockTakers says it takes the copy lock, a pending row, an event append",
		gone+"the rule finds no function docs.Ledger.Commit, which copylockorder.LockTakers names as taking a pending row",
		gone+"the rule finds no function docs.Service.settleOwedNow, which copylockorder.OwnTransactionFunctions lists as running in a transaction of its own",
		gone+"the rule finds no function docs.lockProjectCopies, which copylockorder.LockTakers names as taking the copy lock",
	)
}

// A docs that declares no projectCopiesLock gives the rule no copy lock to tell, and is reported
// at its package clause; one whose copy lock is no advisory lock's statement, whose text the
// program summary does not keep, is reported at the constant.
func TestACopyLockTheRuleCannotTellIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nolock"), copylockorder.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/docs/docs.go:2: copylockorder: docs.projectCopiesLock, the statement the copy lock is taken with, is gone")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "noadvisory"), copylockorder.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/server"),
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
		linttest.RequireFiles(t, entry.Name, entry.File)
	}
}
