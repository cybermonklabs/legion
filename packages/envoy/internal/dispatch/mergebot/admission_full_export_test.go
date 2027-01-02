package mergebot

import (
	"testing"
	"time"
)

// FailBuildPlanForTest has the manager of tester, which a landing fixture returned, end the plan Job
// of the first push of staging s Failed, as a pod failure policy does.
func FailBuildPlanForTest(t *testing.T, tester *BuildTester, s Staging) {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	r := rig.(*buildRig)
	r.s, r.push = s, s.Pushes[0]
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("the push has plan Jobs %v, want one", plans)
	}
	r.finishJob(plans[0], jobRun{end: "failed:PodFailurePolicy"})
}

// StartBuildPartsForTest has the manager of tester, which a landing fixture returned, admit and
// complete the plan Job of the first push of staging s with its plan, and has tester read the run
// once, which records the plan Job's start and creates the part Jobs. It gives their names.
func StartBuildPartsForTest(t *testing.T, tester *BuildTester, s Staging) []string {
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
	r.run(plans[0], jobRun{objects: r.planObjects()})
	read := r.read()
	parts := r.jobsOf(BuildRolePart)
	if read.State != BuildPending || len(parts) == 0 || len(parts) != len(r.plan().Parts) {
		t.Fatalf("after the plan: state %v (%s), part Jobs %v", read.State, read.Reason, parts)
	}
	return parts
}
