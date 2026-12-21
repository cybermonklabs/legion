package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
)

// Two ordinary passes can both read a CI record that still shows run 701 in
// progress. The completed settlement of that same run must still take effect,
// and another pass with the old record must not undo it.
func TestACompletedSettlementWinsOverRepeatedRunningCIReads(t *testing.T) {
	t.Parallel()
	ci := &windowTestCI{}
	ci.set(cistore.State{Generation: 2, Checks: map[string]cistore.Check{
		"ci-ok": {Name: "ci-ok", CheckRunID: 701, Status: "in_progress"},
	}}, true, nil)
	r, fake := newWindowTestReconcile(t, ci)
	fake.pulls[0]["reviewDecision"] = "APPROVED"
	ctx := t.Context()
	pass := func() {
		t.Helper()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertChecks := func(step, want string) {
		t.Helper()
		if got := windowCurrentChecks(t, ctx, r.pool); got != want {
			t.Fatalf("%s: checks = %s, want %s", step, got, want)
		}
	}
	const running = "checks=head-7 failed=[] passed=[] running=[ci-ok] unread=false"
	pass()
	assertChecks("first pass", running)
	pass()
	assertChecks("second pass", running)

	const failed = "checks=head-7 failed=[ci-ok] passed=[] running=[] unread=false"
	recordWindowSettlement(t, ctx, r.pool, windowSettlement("head-7", 3, []windowSettledRun{{"ci-ok", 701, "failure"}}))
	assertChecks("completion of the same run", failed)
	pass()
	assertChecks("pass still reading the old in-progress record", failed)

	const passed = "checks=head-7 failed=[] passed=[ci-ok] running=[] unread=false"
	recordWindowSettlement(t, ctx, r.pool, windowSettlement("head-7", 4, []windowSettledRun{{"ci-ok", 701, "success"}}))
	assertChecks("later conclusion of the same run", passed)
	pass()
	assertChecks("pass still reading the old in-progress record after the correction", passed)
}
