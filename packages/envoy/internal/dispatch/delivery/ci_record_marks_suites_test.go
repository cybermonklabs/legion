package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A record whose runs all ended but whose GitHub Actions suite the record does not hold whole marks
// nothing with the App key: the listener settles it once the missing fact arrives (cistore's
// suitesWhole), and that settlement marks the issue through the intake. Marking it now would have
// Dispatch's check states say yes from its runs before the listener's settlement, which GitHub's own
// order brings each time: a suite's completed delivery comes after its last run's. A record with a
// run still going marks, suite or no suite, and with no App key (markAll) a ready-but-unsettled
// write marks as before.
func TestARecordHeldOnlyForItsSuiteMarksNothingWithTheAppKey(t *testing.T) {
	t.Parallel()
	run := func(status, conclusion string) cistore.Check {
		return cistore.Check{Name: "acme-unit", CheckRunID: 19847404, AppID: contracts.GithubActionsAppID, SuiteID: "20847404", Status: status, Conclusion: conclusion}
	}
	held := cistore.State{Owner: "acme", Repo: "widgets", Number: "198475", SHA: sha("4d65"),
		Checks: map[string]cistore.Check{"acme-unit": run("completed", "success")}}
	if cistore.SettlementReady(held) {
		t.Fatal("the fixture is ready to settle; it must be held for its suite alone")
	}
	if recordOwesMark(held, false) {
		t.Error("a record held only for a suite the record lacks marked with the App key, want no mark: the listener's settlement marks it")
	}
	if !recordOwesMark(held, true) {
		t.Error("a record held only for its suite marked nothing with no App key, want a mark: no intake reads a settlement there")
	}
	running := held
	running.Checks = map[string]cistore.Check{"acme-unit": run("in_progress", "")}
	if !recordOwesMark(running, false) {
		t.Error("a record with a run going and a suite missing marked nothing, want a mark")
	}
}
