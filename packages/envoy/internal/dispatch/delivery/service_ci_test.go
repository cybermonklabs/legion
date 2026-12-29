package delivery

import (
	"strings"
	"testing"
)

func TestServiceCIBindsTheOfficialMergeAndExactAttempt(t *testing.T) {
	t.Parallel()
	const source = "11e5e05fe42aa16e69420d0d7f4048a449414d60"
	const tested = "efa08b8ad04c4e0198b6272d7aa0661c1e44a7bc"
	const base = "525291ceabac97d6b71b123098119f4ad7dea733"
	const runID, attempt, jobID, repoID = 51692048607, 1, 159792594854, 1146927990
	request := serviceCIRequest{RepositoryID: repoID, PullRequest: 6800, RunID: runID,
		RunAttempt: attempt, Job: "ci", Mode: "pr", Ref: "refs/pull/6800/merge", BaseRef: "main", SourceSHA: source, TestedSHA: tested}
	run := serviceCIRun{ID: runID, WorkflowID: 397779729, RunAttempt: attempt, Status: "in_progress",
		Event: "pull_request", Path: ".github/workflows/ci.yaml", HeadSHA: tested}
	run.Repository.ID, run.HeadRepository.ID = repoID, repoID
	run.Repository.FullName = "cybermonklabs/legion"
	job := serviceCIJob{ID: jobID, RunID: runID, Attempt: attempt, Name: "ci", HeadSHA: tested, Status: "in_progress"}
	job.Steps = []serviceCIStep{{Name: "Publish the build service request", Conclusion: "success"}}
	pr := serviceCIPullRequest{Number: 6800, State: "open", MergeCommitSHA: tested}
	pr.Head.Repository.ID, pr.Base.Repository.ID = repoID, repoID
	pr.Head.SHA, pr.Base.Ref = source, "main"
	run.PullRequests = []serviceCIPullRequest{pr}
	merge := serviceCIMerge{SHA: tested, Parents: []struct{ SHA string }{{base}, {source}}}
	for _, apiHead := range []string{tested, source} {
		run.HeadSHA, job.HeadSHA = apiHead, apiHead
		out, err := admitServiceCI(request, run, job, pr, merge)
		if err != nil || out.BaseSHA != base || out.JobID != jobID || out.HeadRepositoryID != repoID || out.WorkflowID != 397779729 {
			t.Fatalf("admitServiceCI with API head %s: %#v, %v", apiHead, out, err)
		}
	}
	for _, check := range []struct {
		name   string
		mutate func(*serviceCIRequest, *serviceCIRun, *serviceCIJob, *serviceCIPullRequest, *serviceCIMerge)
	}{
		{"wrong attempt", func(_ *serviceCIRequest, _ *serviceCIRun, job *serviceCIJob, _ *serviceCIPullRequest, _ *serviceCIMerge) {
			job.Attempt--
		}},
		{"other workflow", func(_ *serviceCIRequest, run *serviceCIRun, _ *serviceCIJob, _ *serviceCIPullRequest, _ *serviceCIMerge) {
			run.WorkflowID++
		}},
		{"fork", func(_ *serviceCIRequest, _ *serviceCIRun, _ *serviceCIJob, pr *serviceCIPullRequest, _ *serviceCIMerge) {
			pr.Head.Repository.ID++
		}},
		{"draft", func(_ *serviceCIRequest, _ *serviceCIRun, _ *serviceCIJob, pr *serviceCIPullRequest, _ *serviceCIMerge) {
			pr.Draft = true
		}},
		{"stale merge", func(_ *serviceCIRequest, _ *serviceCIRun, _ *serviceCIJob, pr *serviceCIPullRequest, _ *serviceCIMerge) {
			pr.MergeCommitSHA = strings.Repeat("d", 40)
		}},
		{"wrong merge parent", func(_ *serviceCIRequest, _ *serviceCIRun, _ *serviceCIJob, _ *serviceCIPullRequest, merge *serviceCIMerge) {
			merge.Parents[1].SHA = base
		}},
		{"request upload incomplete", func(_ *serviceCIRequest, _ *serviceCIRun, job *serviceCIJob, _ *serviceCIPullRequest, _ *serviceCIMerge) {
			job.Steps = nil
		}},
		{"unassociated pull request", func(_ *serviceCIRequest, run *serviceCIRun, _ *serviceCIJob, _ *serviceCIPullRequest, _ *serviceCIMerge) {
			run.PullRequests = nil
		}},
		{"cancelled job", func(_ *serviceCIRequest, _ *serviceCIRun, job *serviceCIJob, _ *serviceCIPullRequest, _ *serviceCIMerge) {
			job.Status = "completed"
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			q, r, j, p, m := request, run, job, pr, merge
			m.Parents = append([]struct{ SHA string }(nil), m.Parents...)
			check.mutate(&q, &r, &j, &p, &m)
			if _, err := admitServiceCI(q, r, j, p, m); err == nil {
				t.Fatal("the service admitted a mismatched request")
			}
		})
	}
}

func TestServiceCIRedactsCommandsAndRejectsFailedOrUnrelatedExecution(t *testing.T) {
	t.Parallel()
	request := AdmittedServiceCIRequest{serviceCIRequest: serviceCIRequest{
		RepositoryID: serviceCIRepositoryID, RunID: 773, RunAttempt: 2, Mode: "pr", Ref: "refs/pull/15188/merge", BaseRef: "main", PullRequest: 15188,
		SourceSHA: strings.Repeat("a", 40), TestedSHA: strings.Repeat("b", 40),
	}, JobID: 162265753518, BaseSHA: strings.Repeat("c", 40)}
	digest := strings.Repeat("f", 64)
	success, failure := 0, 3
	smallTests := 1
	result := ServiceCIResult{
		Request: request, ManagerJobUID: "service-job", WorkerJobUID: "worker-job", EvidenceSHA256: strings.Repeat("d", 64),
		PodUID: "worker-pod", ObservedJobExitCode: &success, WorkerRecordSHA256: strings.Repeat("b", 64),
		ObservedSmallTests: &smallTests,
		ObservedTestedSHA:  request.TestedSHA, ObservedBaseSHA: request.BaseSHA, SelectionComplete: true,
		Inventory: true, SlowCases: true, WorkspaceGuard: true,
		Selection: ServiceCISelection{Patterns: 3, SmallTests: 1, SHA256: digest},
		Build: &ServiceCIPhase{ExitCode: &success, SelectionSHA256: digest, Command: []string{
			"bazel", "build", "--config=ci", "--target_pattern_file=/work/affected", "--build_tag_filters=-manual",
			"--remote_cache=https://example.invalid/"}},
		Test: &ServiceCIPhase{ExitCode: &success, SelectionSHA256: digest, Command: []string{
			"bazel", "test", "--config=ci", "--target_pattern_file=/work/affected", "--build_tests_only",
			"--test_tag_filters=-manual", "--test_size_filters=small"}},
	}
	if _, err := ServiceCICheck(request, "other-job", result); err == nil {
		t.Fatal("an unrelated manager Job authorized the check")
	}
	result.Test.ExitCode = &failure
	result.FailedTargets = []string{"//ci:planted_failure"}
	check, err := ServiceCICheck(request, "service-job", result)
	if err != nil || check.Conclusion != "failure" || !strings.Contains(check.Text, "//ci:planted_failure") {
		t.Fatalf("the selected failure was not reported: %#v, %v", check, err)
	}
	if strings.Contains(check.Text, "example.invalid") {
		t.Fatal("the private cache endpoint leaked into the public check")
	}
	result.Test.ExitCode = &success
	result.FailedTargets = nil
	badSelection := result
	wrongBuild := *result.Build
	wrongBuild.SelectionSHA256 = strings.Repeat("e", 64)
	badSelection.Build = &wrongBuild
	if check, err := ServiceCICheck(request, "service-job", badSelection); err != nil || check.Conclusion != "failure" {
		t.Fatalf("unexpected selection certified the result: %#v, %v", check, err)
	}
	absentExit := result
	noExit := *result.Test
	noExit.ExitCode = nil
	absentExit.Test = &noExit
	if check, err := ServiceCICheck(request, "service-job", absentExit); err != nil || check.Conclusion != "failure" {
		t.Fatalf("result without a terminal test exit passed: %#v, %v", check, err)
	}
	wrongRevision := result
	wrongRevision.ObservedTestedSHA = request.SourceSHA
	if _, err := ServiceCICheck(request, "service-job", wrongRevision); err == nil {
		t.Fatal("independently observed wrong revision authorized the check")
	}
	withoutEvidence := result
	withoutEvidence.EvidenceSHA256 = ""
	if check, err := ServiceCICheck(request, "service-job", withoutEvidence); err != nil || check.Conclusion != "failure" {
		t.Fatalf("result without private evidence passed: %#v, %v", check, err)
	}
	deadline := result
	expired := 124
	deadline.ObservedJobExitCode = &expired
	deadline.TimeoutSeconds = 60 * 60
	deadline.PrepareBudgetSeconds = 3590
	deadline.StopReason = "build-test-deadline"
	if check, err := ServiceCICheck(request, "service-job", deadline); err != nil || check.Conclusion != "timed_out" {
		t.Fatalf("deadline returned the wrong conclusion: %#v, %v", check, err)
	}
	terminated := 137
	deadline.ObservedJobExitCode = &terminated
	if check, err := ServiceCICheck(request, "service-job", deadline); err != nil || check.Conclusion != "failure" {
		t.Fatalf("unrelated container termination became a proven deadline: %#v, %v", check, err)
	}
	nonzero := result
	nonzero.ObservedJobExitCode = &failure
	if check, err := ServiceCICheck(request, "service-job", nonzero); err != nil || check.Conclusion != "failure" {
		t.Fatalf("successful phase data overruled the independent container exit: %#v, %v", check, err)
	}
	noTests, noTestExit := 0, 4
	emptySelection := result
	emptySelection.Selection.SmallTests = 0
	emptyPhase := *result.Test
	emptyPhase.ExitCode = &noTestExit
	emptySelection.Test = &emptyPhase
	if check, err := ServiceCICheck(request, "service-job", emptySelection); err != nil || check.Conclusion != "failure" {
		t.Fatalf("claimed empty selection overruled counted tests: %#v, %v", check, err)
	}
	emptySelection.ObservedSmallTests = &noTests
	if check, err := ServiceCICheck(request, "service-job", emptySelection); err != nil || check.Conclusion != "success" {
		t.Fatalf("independently verified empty selection failed: %#v, %v", check, err)
	}
	check, err = ServiceCICheck(request, "service-job", result)
	if err != nil || check.Conclusion != "success" || check.HeadSHA != request.SourceSHA ||
		check.ExternalID != "legion-ci:773:2:pr" || !strings.Contains(check.Text, request.TestedSHA) {
		t.Fatalf("the exact passed result did not attach to its attempt: %#v, %v", check, err)
	}
}
