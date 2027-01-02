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
	r.s, r.push = s, s.Pushes[0]
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("the push has plan Jobs %v, want one", plans)
	}
	r.now = r.jobEvent(plans[0], BuildJobCreated).At
	if r.now.IsZero() {
		t.Fatal("the journal holds no creation of the plan Job")
	}
	return r, plans[0]
}

// CreateBuildPlanAfterForTest gives the plan Job of the first push of staging s, on the manager of
// tester, which a landing fixture returned, the creation time (BuildJob.CreatedAt) after, after the
// time that the journal records for its creation: the pass's clock, read before the create.
func CreateBuildPlanAfterForTest(t *testing.T, tester *BuildTester, s Staging, after time.Duration) {
	t.Helper()
	r, plan := admissionRig(t, tester, s)
	at := r.jobEvent(plan, BuildJobCreated).At.Add(after)
	r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.job.CreatedAt = at })
}

// MarkBuildPlanDeletedForTest marks the plan Job of the first push of staging s, on the manager of
// tester, which a landing fixture returned, for deletion before it completed.
func MarkBuildPlanDeletedForTest(t *testing.T, tester *BuildTester, s Staging) {
	t.Helper()
	r, plan := admissionRig(t, tester, s)
	at := r.now.Add(time.Minute)
	r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.job.DeletionAt = at })
}

// RefuseBuildDeletesForTest makes the manager of tester, which a landing fixture returned, refuse
// each delete of a Job with err, and delete again where err is nil.
func RefuseBuildDeletesForTest(t *testing.T, tester *BuildTester, err error) {
	t.Helper()
	m := tester.Manager.(*fakeManager)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteError = err
}

// FailNextBuildWorkloadReadForTest makes the manager of tester, which a landing fixture returned,
// answer its next read of a Workload with err, and the reads after it as before.
func FailNextBuildWorkloadReadForTest(t *testing.T, tester *BuildTester, err error) {
	t.Helper()
	m := tester.Manager.(*fakeManager)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workloadError = err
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
