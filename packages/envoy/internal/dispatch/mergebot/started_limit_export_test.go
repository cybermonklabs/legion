package mergebot

import (
	"testing"
	"time"
)

// RestartBuildTesterWithForTest is RestartBuildTesterForTest with edit applied to the new
// process's tester before its watches start.
func RestartBuildTesterWithForTest(t *testing.T, tester *BuildTester, edit func(*BuildTester)) *BuildTester {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	r := rig.(*buildRig)
	r.restart(edit)
	landingRigs.Store(r.tester, r)
	return r.tester
}

// FailBuildManagerGetsForTest makes the manager of tester, which a landing fixture returned, answer
// each read of a Job with err, and answer again where err is nil.
func FailBuildManagerGetsForTest(t *testing.T, tester *BuildTester, err error) {
	t.Helper()
	m := tester.Manager.(*fakeManager)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getError = err
}

// AdmitBuildPlanForTest has the manager of tester, which a landing fixture returned, admit the plan
// Job of the first push of staging s on the rig's worker, at the time of the call.
func AdmitBuildPlanForTest(t *testing.T, tester *BuildTester, s Staging) {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	r := rig.(*buildRig)
	r.s, r.push, r.now = s, s.Pushes[0], time.Now().UTC()
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("the push has plan Jobs %v, want one", plans)
	}
	r.admit(plans[0])
}
