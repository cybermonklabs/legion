package mergebot

import "testing"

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
