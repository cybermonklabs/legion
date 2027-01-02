package mergebot

import (
	"testing"
	"time"
)

func admissionRig(t *testing.T, tester *BuildTester, s Staging) (*buildRig, string) {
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
	return r, plans[0]
}

// FailBuildPlanForTest has the manager of tester, which a landing fixture returned, end the plan Job
// of the first push of staging s Failed, as a pod failure policy does.
func FailBuildPlanForTest(t *testing.T, tester *BuildTester, s Staging) {
	t.Helper()
	r, plan := admissionRig(t, tester, s)
	r.finishJob(plan, jobRun{end: "failed:PodFailurePolicy"})
}

// FailBuildJobForTest is FailBuildPlanForTest for the Job of intent name job.
func FailBuildJobForTest(t *testing.T, tester *BuildTester, s Staging, job string) {
	t.Helper()
	r, _ := admissionRig(t, tester, s)
	r.finishJob(job, jobRun{end: "failed:PodFailurePolicy"})
}

// AdmitBuildPlanAfterForTest has the manager of tester, which a landing fixture returned, admit the
// plan Job of the first push of staging s on the rig's worker, after the Job's creation.
func AdmitBuildPlanAfterForTest(t *testing.T, tester *BuildTester, s Staging, after time.Duration) {
	t.Helper()
	r, plan := admissionRig(t, tester, s)
	at := r.jobEvent(plan, BuildJobCreated).At.Add(after)
	r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: at, Cluster: rigWorker}
	})
}

// StartBuildPartsForTest has the manager of tester, which a landing fixture returned, admit and
// complete the plan Job of the first push of staging s with its plan, and has tester read the run
// once, which records the plan Job's start and creates the part Jobs. It gives their names.
func StartBuildPartsForTest(t *testing.T, tester *BuildTester, s Staging) []string {
	t.Helper()
	r, plan := admissionRig(t, tester, s)
	r.run(plan, jobRun{objects: r.planObjects()})
	read := r.read()
	parts := r.jobsOf(BuildRolePart)
	if read.State != BuildPending || len(parts) == 0 || len(parts) != len(r.plan().Parts) {
		t.Fatalf("after the plan: state %v (%s), part Jobs %v", read.State, read.Reason, parts)
	}
	return parts
}
