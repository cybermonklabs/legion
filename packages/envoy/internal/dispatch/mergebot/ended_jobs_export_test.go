package mergebot

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func landingRigOf(t *testing.T, tester *BuildTester) *buildRig {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	return rig.(*buildRig)
}

func fakeManagerOf(t *testing.T, tester *BuildTester) *fakeManager {
	t.Helper()
	m, ok := tester.Manager.(*fakeManager)
	if !ok {
		t.Fatal("the tester's manager is not a landing fixture's")
	}
	return m
}

func managerJob(t *testing.T, m *fakeManager, name string) BuildJob {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[name]
	if !ok {
		t.Fatalf("the manager holds no Job %s", name)
	}
	return j.job
}

func (m *fakeManager) freshUID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newUID()
}

// CompleteBuildPlanForTest has the manager of tester, which a landing fixture returned, admit and
// complete at the time at the plan Job of push of staging s, whose objects give the plan of the
// fixture's targets, and then reads the run once, a second after at: the read creates the part
// Jobs, which wait for admission. It gives the read's error.
func CompleteBuildPlanForTest(t *testing.T, tester *BuildTester, s Staging, push StagingPush, at time.Time) error {
	t.Helper()
	r := landingRigOf(t, tester)
	r.s, r.push, r.now = s, push, at
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("push %d has plan Jobs %v, want one", push.N, plans)
	}
	r.run(plans[0], jobRun{objects: r.planObjects()})
	_, err := tester.Read(t.Context(), s, push, at.Add(time.Second))
	return err
}

// BuildManagerJobsForTest gives the UID of each Job on the manager of tester, which a landing
// fixture returned, by the Job's name.
func BuildManagerJobsForTest(t *testing.T, tester *BuildTester) map[string]string {
	t.Helper()
	m := fakeManagerOf(t, tester)
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := make(map[string]string, len(m.jobs))
	for name, j := range m.jobs {
		jobs[name] = j.job.UID
	}
	return jobs
}

// BuildDeletesForTest gives each delete that the manager of tester, which a landing fixture
// returned, was sent, as the Job's name and the UID of its precondition, name/UID, in order.
func BuildDeletesForTest(t *testing.T, tester *BuildTester) []string {
	t.Helper()
	m := fakeManagerOf(t, tester)
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.deletes)
}

// FailBuildManagerDeletesForTest makes the manager of tester, which a landing fixture returned,
// answer each delete with err, and delete again where err is nil.
func FailBuildManagerDeletesForTest(t *testing.T, tester *BuildTester, err error) {
	t.Helper()
	m := fakeManagerOf(t, tester)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteError = err
}

// ReplaceBuildJobForTest replaces the Job name on the manager of tester, which a landing fixture
// returned, with a Job of the same name and labels and another UID, as another controller would,
// and gives the new UID.
func ReplaceBuildJobForTest(t *testing.T, tester *BuildTester, name string) string {
	t.Helper()
	m := fakeManagerOf(t, tester)
	job := managerJob(t, m, name)
	job.UID = m.freshUID()
	m.put(job)
	return job.UID
}

// AdmitBuildJobForTest has the manager of tester, which a landing fixture returned, admit the Job
// name on the rig's worker, at the time of the call.
func AdmitBuildJobForTest(t *testing.T, tester *BuildTester, name string) {
	t.Helper()
	m := fakeManagerOf(t, tester)
	managerJob(t, m, name)
	m.edit(name, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: time.Now().UTC(), Cluster: rigWorker}
	})
}

// AnswerNoBuildCreatesForTest makes the manager of tester, which a landing fixture returned, make
// the Job of each create and answer it with ErrBuildNoAnswer, while on is true.
func AnswerNoBuildCreatesForTest(t *testing.T, tester *BuildTester, on bool) {
	t.Helper()
	m := fakeManagerOf(t, tester)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noAnswer = on
}

// RemoveBuildJobForTest removes the Job name from the manager of tester, which a landing fixture
// returned, as a person or another controller would, and gives the removed Job.
func RemoveBuildJobForTest(t *testing.T, tester *BuildTester, name string) BuildJob {
	t.Helper()
	m := fakeManagerOf(t, tester)
	job := managerJob(t, m, name)
	m.remove(name)
	return job
}

// PutBuildJobForTest puts job on the manager of tester, which a landing fixture returned, as the
// API server makes a Job.
func PutBuildJobForTest(t *testing.T, tester *BuildTester, job BuildJob) {
	t.Helper()
	fakeManagerOf(t, tester).put(job)
}

// CopyBuildJobForTest puts on the manager of tester, which a landing fixture returned, a Job named
// name with the labels of the Job from and another UID, as a person who copies a Job would, and
// gives the copy's UID.
func CopyBuildJobForTest(t *testing.T, tester *BuildTester, from, name string) string {
	t.Helper()
	m := fakeManagerOf(t, tester)
	job := BuildJob{Name: name, UID: m.freshUID(), Labels: maps.Clone(managerJob(t, m, from).Labels)}
	m.put(job)
	return job.UID
}

// LimitEndedJobsForTest sets the most Jobs of ended build runs that one staging step of tester
// checks, and the time after which it checks no further one, in place of EndedJobDeletesPerStep and
// EndedJobsStepBudget where each is not zero.
func LimitEndedJobsForTest(t *testing.T, tester *BuildTester, perStep int, budget time.Duration) {
	t.Helper()
	tester.endedJobsPerStep, tester.endedJobsBudget = perStep, budget
}

// FailBuildManagerDeletesOfForTest makes the manager of tester, which a landing fixture returned,
// answer each delete of the Job name with err, and delete it again where err is nil.
func FailBuildManagerDeletesOfForTest(t *testing.T, tester *BuildTester, name string, err error) {
	t.Helper()
	m := fakeManagerOf(t, tester)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErrorOf == nil {
		m.deleteErrorOf = map[string]error{}
	}
	m.deleteErrorOf[name] = err
}
