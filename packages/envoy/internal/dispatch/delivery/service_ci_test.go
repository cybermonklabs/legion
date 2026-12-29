package delivery

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServiceCIBindsTheOfficialMergeAndExactAttempt(t *testing.T) {
	t.Parallel()
	const source = "16d30d6a34930b8641e90920512082c5f9aba73e"
	const tested = "9f096458cb5ff8b1f29e77b688d35dc7d21df236"
	const base = "cbde685b2c033fb8dfb840edae7c4ba996afaac3"
	const recipe = "24e56009c6b9d008a196f9ae5245cb58108f8003"
	const baseRef = "plugins-name-transcript-source"
	const runID, attempt, jobID, repoID = 52465150975, 1, 162303229430, 1146927990
	request := serviceCIRequest{RepositoryID: repoID, PullRequest: 16064, RunID: runID,
		RunAttempt: attempt, Job: "ci", Mode: "pr", Ref: "refs/pull/16064/merge", BaseRef: baseRef,
		SourceSHA: source, TestedSHA: tested, RecipeSHA: recipe}
	run := serviceCIRun{ID: runID, WorkflowID: 397779729, RunAttempt: attempt, Status: "in_progress",
		Event: "pull_request", Path: ".github/workflows/ci.yaml", HeadSHA: tested}
	run.Repository.ID, run.HeadRepository.ID = repoID, repoID
	run.Repository.FullName = "cybermonklabs/legion"
	job := serviceCIJob{ID: jobID, RunID: runID, Attempt: attempt, Name: "ci", HeadSHA: tested, Status: "in_progress"}
	job.Steps = []serviceCIStep{{Name: "Publish the build service request", Conclusion: "success"}}
	pr := serviceCIPullRequest{Number: 16064, State: "open", MergeCommitSHA: tested}
	pr.Head.Repository.ID, pr.Base.Repository.ID = repoID, repoID
	pr.Head.SHA, pr.Base.Ref = source, baseRef
	run.PullRequests = []serviceCIPullRequest{pr}
	merge := serviceCIMerge{SHA: tested, Parents: []struct{ SHA string }{{base}, {source}}}
	for _, apiHead := range []string{tested, source} {
		run.HeadSHA, job.HeadSHA = apiHead, apiHead
		out, err := admitServiceCI(request, run, job, pr, merge)
		if err != nil || out.BaseSHA != base || out.RecipeSHA != recipe ||
			out.JobID != jobID || out.HeadRepositoryID != repoID || out.WorkflowID != 397779729 {
			t.Fatalf("admitServiceCI with API head %s: %#v, %v", apiHead, out, err)
		}
		rerun := run
		rerun.RunAttempt++
		if !serviceCIRerun(out, rerun) {
			t.Fatalf("refused the original pull request with API head %s", apiHead)
		}
		rerun.Event = "push"
		if serviceCIRerun(out, rerun) {
			t.Fatal("a push kept the original pull-request execution active")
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

func TestServiceCIRequestArtifactMustBeCreatedDuringItsUploadStep(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0).UTC()
	job := serviceCIJob{StartedAt: start, Steps: []serviceCIStep{{
		Name: "Publish the build service request", Conclusion: "success",
		StartedAt: start.Add(time.Minute), CompletedAt: start.Add(2 * time.Minute),
	}}}
	for _, tc := range []struct {
		at time.Duration
		ok bool
	}{{30 * time.Second, false}, {time.Minute, true}, {90 * time.Second, true},
		{2 * time.Minute, true}, {3 * time.Minute, false}} {
		if got := serviceCIRequestUploadedAt(job, start.Add(tc.at)); got != tc.ok {
			t.Fatalf("artifact creation at offset %v: got %t, want %t", tc.at, got, tc.ok)
		}
	}
	job.Steps = append(job.Steps, job.Steps[0])
	if serviceCIRequestUploadedAt(job, start.Add(90*time.Second)) {
		t.Fatal("ambiguous upload steps authenticated a request artifact")
	}
}

func TestServiceCIProtectedRequestsBindTheProducerFacts(t *testing.T) {
	t.Parallel()
	head, base, before := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	cases := []struct {
		name, event, workflow, job string
		workflowID                 int64
		source                     ProtectedServiceCISource
	}{
		{"staging", "push", ".github/workflows/ci.yaml", "ci", 397779729,
			ProtectedServiceCISource{Mode: "staging", Ref: "refs/heads/automation/merge-bot/group/1",
				SourceSHA: head, TestedSHA: head, BaseSHA: base}},
		{"main-cache", "push", ".github/workflows/main-cache.yaml", "main-cache-service", 467777670,
			ProtectedServiceCISource{Mode: "main-cache", Ref: "refs/heads/main",
				SourceSHA: head, TestedSHA: head, BaseSHA: before, PushBefore: before, SelectAll: true}},
		{"exact-target", "workflow_dispatch", ".github/workflows/test-target.yaml", "exact-target-service", 468904044,
			ProtectedServiceCISource{Mode: "exact-target", Ref: "refs/heads/main", ActorID: 42, SourceSHA: head,
				TestedSHA: base, Evidence: "go-cases", RequestID: "case-91", Labels: []string{"//pkg:one", "//pkg:two"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admitted, err := protectedServiceCIIdentity(tc.source, 19, 2, 25)
			if err != nil {
				t.Fatal(err)
			}
			run := serviceCIRun{ID: 19, RunAttempt: 2, WorkflowID: tc.workflowID, Path: tc.workflow,
				Event: tc.event, HeadSHA: head, HeadBranch: strings.TrimPrefix(tc.source.Ref, "refs/heads/"), Status: "in_progress"}
			run.Repository.ID, run.HeadRepository.ID = 1146927990, 1146927990
			run.Repository.FullName = "cybermonklabs/legion"
			run.Actor.ID = tc.source.ActorID
			job := serviceCIJob{ID: 25, RunID: 19, Attempt: 2, HeadSHA: head, Name: tc.job,
				Status: "in_progress", StartedAt: time.Unix(1, 0),
				Steps: []serviceCIStep{{Name: "Publish the build service request", Conclusion: "success"}}}
			if err := checkActiveProtectedServiceCI(admitted, run, job); err != nil {
				t.Fatal(err)
			}
			rerun := run
			rerun.RunAttempt++
			if !serviceCIRerun(admitted, rerun) {
				t.Fatalf("refused the original %s workflow on a newer attempt", tc.name)
			}
			wrongRef := rerun
			wrongRef.HeadBranch = "other"
			completed := rerun
			completed.Status = "completed"
			if serviceCIRerun(admitted, wrongRef) || serviceCIRerun(admitted, completed) {
				t.Fatalf("an unrelated or completed %s run kept the original execution active", tc.name)
			}
			fork := run
			fork.HeadRepository.ID++
			if err := checkActiveProtectedServiceCI(admitted, fork, job); err == nil {
				t.Fatal("a fork run could reuse the enrolled protected request")
			}
			if tc.source.ActorID != 0 {
				wrongActor := run
				wrongActor.Actor.ID++
				if err := checkActiveProtectedServiceCI(admitted, wrongActor, job); err == nil {
					t.Fatal("an unrelated actor could reuse the protected dispatch")
				}
			}
			payload := map[string]any{
				"repository_id": 1146927990, "run_id": 19, "run_attempt": 2, "job": tc.job, "pull_request": 0,
				"ref": tc.source.Ref, "base_ref": "main", "source_sha": head, "tested_sha": tc.source.TestedSHA,
				"base_sha": tc.source.BaseSHA, "mode": tc.name,
			}
			invalidField, invalid := "base_sha", any(strings.Repeat("d", 40))
			switch tc.name {
			case "main-cache":
				payload["push_before"], payload["select_all"] = before, true
				invalidField, invalid = "select_all", false
			case "exact-target":
				payload["request_id"], payload["evidence"] = "case-91", "go-cases"
				payload["labels"], payload["labels_sha256"] = tc.source.Labels, admitted.LabelsSHA256
				invalidField, invalid = "labels", []string{"//pkg:two", "//pkg:one"}
			}
			check := func() error {
				data, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				return bindProtectedServiceCIArtifact(admitted, data)
			}
			if err := check(); err != nil {
				t.Fatal(err)
			}
			payload[invalidField] = invalid
			if err := check(); err == nil {
				t.Fatalf("the request changed %s without the protected producer", invalidField)
			}
		})
	}
}

func TestServiceCIExactTargetResultNeedsTheObservedLabelDigestAndCoverage(t *testing.T) {
	t.Parallel()
	sourceSHA, testedSHA := strings.Repeat("a", 40), strings.Repeat("b", 40)
	request, err := protectedServiceCIIdentity(ProtectedServiceCISource{
		Mode: "exact-target", Ref: "refs/heads/main", SourceSHA: sourceSHA, TestedSHA: testedSHA,
		ActorID: 42, Evidence: "go-cases", Labels: []string{"//pkg:one"}, RequestID: "case-91",
	}, 19, 2, 25)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, labelDigest, want string
		covered                 bool
	}{
		{"unrelated labels", strings.Repeat("0", 64), "failure", true},
		{"unverified cases", request.LabelsSHA256, "failure", false},
		{"exact case evidence", request.LabelsSHA256, "success", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			success := 0
			result := ServiceCIResult{
				Request: request, ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod",
				ObservedJobExitCode: &success, ObservedTestedSHA: testedSHA,
				ObservedLabelsSHA256: tc.labelDigest, ExactTargetsVerified: tc.covered,
				EvidenceSHA256: strings.Repeat("d", 64), WorkerRecordSHA256: strings.Repeat("e", 64),
				Selection: ServiceCISelection{Patterns: 1, SmallTests: 1, SHA256: strings.Repeat("c", 64), DockerTests: new(1)},
				Runtime: &ServiceCIRuntime{BazelSandbox: "linux-sandbox", SandboxOptionsSHA256: strings.Repeat("f", 64),
					UserNamespaceExit: &success, Docker: &ServiceCIDockerRuntime{Start: "passed", Isolation: "passed", Stop: "passed"}},
			}
			check, err := ServiceCICheck(request, "manager", result)
			if err != nil || check.Conclusion != tc.want || check.HeadSHA != sourceSHA ||
				check.ExternalID != "legion-ci:19:2:exact-target" {
				t.Fatalf("wrong exact-target receipt: %#v, %v", check, err)
			}
			var payload struct {
				Evidence     string `json:"evidence"`
				RequestID    string `json:"request_id"`
				LabelsSHA256 string `json:"labels_sha256"`
				Covered      bool   `json:"exact_targets_verified"`
				Selection    struct {
					SHA256      string          `json:"sha256"`
					DockerTests json.RawMessage `json:"docker_tests"`
				} `json:"selection"`
			}
			if err := json.Unmarshal([]byte(check.Text), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Evidence != "go-cases" || payload.RequestID != "case-91" ||
				payload.LabelsSHA256 != request.LabelsSHA256 || payload.Covered != (tc.want == "success") {
				t.Fatalf("wrong exact-target evidence projection: %#v", payload)
			}
			if payload.Selection.SHA256 != result.Selection.SHA256 || payload.Selection.DockerTests != nil {
				t.Fatalf("wrong exact-target selection projection: %#v", payload.Selection)
			}
		})
	}
}

func TestServiceCIRequiredSelectorOnlyAllowsConcreteCanonicalLabels(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"//pkg:a-test", "//:local", "//pkg/...:all", "//pkg:all", "//pkg:t/../test",
		"//pkg//child:test", "//../pkg:test", "//pkg:../test", "//pkg:test\x00"} {
		t.Run(label, func(t *testing.T) {
			want := label == "//pkg:a-test" || label == "//:local"
			selected := []byte(label + "\n")
			selection := ServiceCISelection{
				Patterns: 1, SmallTests: 1, SHA256: fmt.Sprintf("%x", sha256.Sum256(selected)),
			}
			if err := json.Unmarshal([]byte(`{"scope":"required"}`), &selection); err != nil {
				t.Fatal(err)
			}
			if selection.MatchesRequiredLabels(selected) != want {
				t.Fatalf("exact labels %q accepted = %t, want %t", selected, !want, want)
			}
			if selection.MatchesRequiredLabels([]byte("//pkg:substituted\n")) {
				t.Fatal("a different concrete label at the same count matched the original selector")
			}
		})
	}
}

func TestServiceCIRedactsCommandsAndRejectsFailedOrUnrelatedExecution(t *testing.T) {
	t.Parallel()
	request := AdmittedServiceCIRequest{serviceCIRequest: serviceCIRequest{
		RepositoryID: serviceCIRepositoryID, RunID: 773, RunAttempt: 2, Mode: "pr", Ref: "refs/pull/15188/merge", BaseRef: "main", PullRequest: 15188,
		SourceSHA: strings.Repeat("a", 40), TestedSHA: strings.Repeat("b", 40), RecipeSHA: strings.Repeat("9", 40),
	}, JobID: 162265753518, BaseSHA: strings.Repeat("c", 40)}
	digest := strings.Repeat("f", 64)
	success, failure := 0, 3
	workerFailed, smallTests := 1, 1
	bazel := "/work/bazel-" + strings.Repeat("8", 64)
	const selectionFile = "/work/selected.targets"
	const guardLabel = "//bazel/go:check_go_work_sum"
	command := func(verb string, flags ...string) []string {
		return append([]string{bazel, verb, "--config=ci", "--nobuild_runfile_links", "--skip_incompatible_explicit_targets",
			"--jobs=16", "--repo_env=LEGION_BASE_SHA=" + request.BaseSHA, "--repo_env=LEGION_BASE_KIND=pull-request",
			"--repo_env=REGISTRY_MODE=head", "--repo_env=REGISTRY_BASE_SHA=" + request.BaseSHA,
			"--repo_env=REGISTRY_HEAD_SHA=" + request.TestedSHA, "--build_metadata=COMMIT_SHA=" + request.TestedSHA,
			"--remote_cache=", "--remote_executor=", "--experimental_remote_downloader=", "--bes_backend=", "--disk_cache=",
			"--noremote_upload_local_results"}, flags...)
	}
	result := ServiceCIResult{
		Request: request, ManagerJobUID: "service-job", WorkerJobUID: "worker-job", EvidenceSHA256: strings.Repeat("d", 64),
		PodUID: "worker-pod", ObservedJobExitCode: &success, WorkerRecordSHA256: strings.Repeat("b", 64),
		ObservedSmallTests: &smallTests,
		ObservedTestedSHA:  request.TestedSHA, ObservedBaseSHA: request.BaseSHA, SelectionComplete: true,
		ObservedRecipeSHA: request.RecipeSHA,
		BazelBinary:       bazel, SelectionFile: selectionFile,
		Inventory: true, SlowCases: true, WorkspaceGuard: true,
		Runtime: &ServiceCIRuntime{BazelSandbox: "linux-sandbox", SandboxOptionsSHA256: strings.Repeat("7", 64),
			UserNamespaceExit: &success, Docker: &ServiceCIDockerRuntime{Start: "passed", Isolation: "passed", Stop: "passed"}},
		Selection: ServiceCISelection{Patterns: 3, SmallTests: 1, SHA256: digest, DockerTests: new(1)},
		Build: &ServiceCIPhase{ExitCode: &success, SelectionSHA256: digest, Command: command("build",
			"--target_pattern_file="+selectionFile, "--build_tag_filters=-manual", "--build_event_json_file=/work/example.invalid")},
		TestBuild: &ServiceCIPhase{ExitCode: &success, SelectionSHA256: digest, Command: command("build",
			"--target_pattern_file="+selectionFile, "--build_tests_only", "--test_tag_filters=-manual", "--test_size_filters=small",
			"--nokeep_going")},
		Test: &ServiceCIPhase{ExitCode: &success, SelectionSHA256: digest, Command: command("test",
			"--target_pattern_file="+selectionFile, "--build_tests_only", "--test_tag_filters=-manual", "--test_size_filters=small",
			"--flaky_test_attempts=1", "--runs_per_test=1")},
	}
	if _, err := ServiceCICheck(request, "other-job", result); err == nil {
		t.Fatal("an unrelated manager Job authorized the check")
	}
	t.Run("required-ci-needs-the-explicit-package-selection", func(t *testing.T) {
		required := result
		required.Request.Job = "ci"
		required.Request.WorkflowID = 397779729
		required.Request.StartedAt = time.Date(2026, time.December, 29, 9, 59, 57, 0, time.UTC)
		publish := func(want string) string {
			t.Helper()
			check, err := ServiceCICheck(required.Request, required.ManagerJobUID, required)
			if err != nil || check.Conclusion != want || check.ExternalID != "legion-ci:773:2:pr" {
				t.Fatalf("required job receipt = %#v, %v, want %s", check, err, want)
			}
			return check.Text
		}
		publish("failure")
		if err := json.Unmarshal([]byte(`{"scope":"required","patterns":1}`), &required.Selection); err != nil {
			t.Fatal(err)
		}
		required.ObservedLabelsSHA256 = strings.Repeat("e", 64)
		required.Build, required.TestBuild = nil, nil
		required.Inventory, required.SlowCases, required.WorkspaceGuard = false, false, false
		publish("failure")
		required.ObservedLabelsSHA256 = digest
		if text := publish("success"); !strings.Contains(text, `"scope":"required"`) ||
			!strings.Contains(text, `"workflow_id":397779729`) {
			t.Fatalf("required job lost its selection and workflow identity: %s", text)
		}
		originalTest := required.Test
		for _, tc := range []struct {
			options []string
			want    string
		}{
			{[]string{"--package_path=%workspace%"}, "success"},
			{[]string{"--package_path=/example/alternate"}, "failure"},
			{[]string{"--package_path=%workspace%", "--package_path=%workspace%"}, "failure"},
		} {
			test := *originalTest
			test.Command = append(slices.Clone(test.Command), tc.options...)
			required.Test = &test
			if text := publish(tc.want); strings.Contains(text, "--package_path") || strings.Contains(text, "/example/alternate") {
				t.Fatal("the native package path leaked into the public command")
			}
		}
		required.BazelBinary = "/work/private/required-tested-bazel"
		wrapped := *originalTest
		wrapped.Command = slices.Clone(originalTest.Command)
		wrapped.Command[0] = required.BazelBinary
		wrapped.Command = append(wrapped.Command, "--package_path=%workspace%")
		const runUnder = "--run_under=/work/private/required-test-run-under"
		for _, tc := range []struct {
			options []string
			want    string
		}{
			{[]string{runUnder}, "success"},
			{[]string{runUnder, runUnder}, "failure"},
			{[]string{"--run_under=/example/other/required-test-run-under"}, "failure"},
		} {
			test := wrapped
			test.Command = append(slices.Clone(wrapped.Command), tc.options...)
			required.Test = &test
			if text := publish(tc.want); strings.Contains(text, "--run_under") || strings.Contains(text, "/work/private/") {
				t.Fatal("the supervisor's wrapper path leaked into the public command")
			}
		}
		required.BazelBinary = result.BazelBinary
		required.Test = originalTest
		failed := *required.Test
		failed.ExitCode, failed.FailedTargets = &failure, []string{"//pkg:planted_failure"}
		required.ObservedJobExitCode, required.Test = &workerFailed, &failed
		required.ObservedLabelsSHA256 = ""
		if text := publish("failure"); !strings.Contains(text, `"first_failed_phase":"test"`) ||
			!strings.Contains(text, `"failed_targets":["//pkg:planted_failure"]`) {
			t.Fatalf("required job lost its planted test failure: %s", text)
		}
		stopped := 124
		required.ObservedJobExitCode = &stopped
		required.TimeoutSeconds, required.PrepareBudgetSeconds = 3600, 3590
		required.StopReason = "build-test-deadline"
		required.SelectionComplete = false
		failed.ExitCode, failed.FailedTargets = &stopped, nil
		publish("failure")
		required.Selection, required.Test = ServiceCISelection{}, nil
		publish("timed_out")
	})
	guard := ServiceCIPhase{ExitCode: &failure, SelectionSHA256: digest, FailedTargets: []string{guardLabel},
		Command: command("test", guardLabel, "--build_tests_only", "--test_tag_filters=-manual",
			"--test_timeout=60,300,900,4200", "--flaky_test_attempts=1", "--runs_per_test=1",
			"--build_event_json_file=/work/private/guard.json")}
	guardFailure := result
	guardFailure.ObservedJobExitCode = &workerFailed
	guardFailure.WorkspaceGuardRequired = true
	guardFailure.WorkspaceGuardPhase = &guard
	guardFailure.WorkspaceGuard = false
	check, err := ServiceCICheck(request, "service-job", guardFailure)
	if err != nil || check.Conclusion != "failure" ||
		!strings.Contains(check.Text, `"first_failed_phase":"workspace_guard"`) ||
		!strings.Contains(check.Text, `"workspace_guard_phase":{"exit_code":3`) ||
		!strings.Contains(check.Text, `"failed_targets":["//bazel/go:check_go_work_sum"]`) ||
		strings.Contains(check.Text, "/work/private/guard.json") {
		t.Fatalf("the standalone workspace guard failure was not reported safely: %#v, %v", check, err)
	}
	stopped := guardFailure
	stoppedExit, stoppedBytes := 124, int64(54159)
	stoppedGuard := guard
	stoppedGuard.ExitCode = &stoppedExit
	stoppedGuard.StoppedBEPBytes = &stoppedBytes
	stopped.WorkspaceGuardPhase = &stoppedGuard
	stopped.ObservedJobExitCode = &stoppedExit
	stopped.TimeoutSeconds = 3600
	stopped.PrepareBudgetSeconds = 3590
	stopped.StopReason = "build-test-deadline"
	check, err = ServiceCICheck(request, "service-job", stopped)
	if err != nil || check.Conclusion != "failure" ||
		!strings.Contains(check.Text, `"stopped_bep_bytes":54159`) ||
		!strings.Contains(check.Text, `"failed_targets":["//bazel/go:check_go_work_sum"]`) {
		t.Fatalf("a workspace guard failure inside the cutoff was lost: %#v, %v", check, err)
	}
	stoppedGuard.StoppedBEPBytes = nil
	check, err = ServiceCICheck(request, "service-job", stopped)
	if err != nil || check.Conclusion == "success" || strings.Contains(check.Text, `"failed_targets"`) {
		t.Fatalf("a workspace guard result without its cutoff supplied failed labels: %#v, %v", check, err)
	}
	signalExit := -15
	stoppedGuard.ExitCode = &signalExit
	check, err = ServiceCICheck(request, "service-job", stopped)
	if err != nil || check.Conclusion == "success" || strings.Contains(check.Text, `"failed_targets"`) {
		t.Fatalf("a signal exit without cutoff supplied failed labels: %#v, %v", check, err)
	}
	stoppedGuard.StoppedBEPBytes = &stoppedBytes
	check, err = ServiceCICheck(request, "service-job", stopped)
	if err != nil || check.Conclusion != "failure" ||
		!strings.Contains(check.Text, `"workspace_guard_phase":{"exit_code":143`) ||
		!strings.Contains(check.Text, `"failed_targets":["//bazel/go:check_go_work_sum"]`) {
		t.Fatalf("a signal exit lost its failure evidence at the observed cutoff: %#v, %v", check, err)
	}
	firstBuild := *result.TestBuild
	firstBuild.ExitCode = &workerFailed
	firstBuild.FailedTargets = []string{"//test:cannot_compile"}
	failedPrerequisite := result
	failedPrerequisite.TestBuild = &firstBuild
	failedPrerequisite.ObservedJobExitCode = &workerFailed
	check, err = ServiceCICheck(request, "service-job", failedPrerequisite)
	if err != nil || check.Conclusion != "failure" ||
		!strings.Contains(check.Text, `"first_failed_phase":"test_build"`) ||
		!strings.Contains(check.Text, `"failed_targets":["//test:cannot_compile"]`) ||
		!strings.Contains(check.Text, `"test":{"exit_code":0`) {
		t.Fatalf("the passing selected tests erased the prerequisite failure: %#v, %v", check, err)
	}
	failedPrerequisite.ObservedJobExitCode, failedPrerequisite.TimeoutSeconds = &stoppedExit, 3600
	failedPrerequisite.PrepareBudgetSeconds, failedPrerequisite.StopReason = 3590, "build-test-deadline"
	check, err = ServiceCICheck(request, "service-job", failedPrerequisite)
	if err != nil || check.Conclusion != "failure" || !strings.Contains(check.Text, `"first_failed_phase":"test_build"`) {
		t.Fatalf("the deadline erased the prerequisite failure: %#v, %v", check, err)
	}
	unverifiedPrerequisite := firstBuild
	unverifiedPrerequisite.Command = slices.DeleteFunc(slices.Clone(firstBuild.Command), func(arg string) bool {
		return arg == "--nokeep_going"
	})
	failedPrerequisite.TestBuild = &unverifiedPrerequisite
	check, err = ServiceCICheck(request, "service-job", failedPrerequisite)
	if err != nil || check.Conclusion != "failure" || strings.Contains(check.Text, `"timeout_seconds"`) {
		t.Fatalf("a rejected prerequisite phase certified a deadline-only result: %#v, %v", check, err)
	}
	guardFailure.TestBuild = &firstBuild
	check, err = ServiceCICheck(request, "service-job", guardFailure)
	if err != nil || check.Conclusion != "failure" ||
		!strings.Contains(check.Text, `"first_failed_phase":"test_build"`) ||
		!strings.Contains(check.Text, `"failed_targets":["//test:cannot_compile"]`) {
		t.Fatalf("the later workspace guard failure covered up the earlier build failure: %#v, %v", check, err)
	}
	missingGuard := result
	missingGuard.WorkspaceGuardRequired = true
	if check, err := ServiceCICheck(request, "service-job", missingGuard); err != nil || check.Conclusion != "failure" {
		t.Fatalf("the claimed workspace guard pass had no command evidence: %#v, %v", check, err)
	}
	buildWithoutWork := result
	skipped := *result.Build
	skipped.Command = append(slices.Clone(skipped.Command), "--nobuild")
	buildWithoutWork.Build = &skipped
	if check, err := ServiceCICheck(request, "service-job", buildWithoutWork); err != nil || check.Conclusion != "failure" {
		t.Fatalf("a no-op build certified success: %#v, %v", check, err)
	}
	for old, replacement := range map[string]string{
		bazel:                                    "/work/not-the-observed-bazel",
		"--target_pattern_file=" + selectionFile: "--target_pattern_file=/work/other.targets",
		"--repo_env=LEGION_BASE_SHA=" + request.BaseSHA:    "--repo_env=LEGION_BASE_SHA=" + request.SourceSHA,
		"--build_metadata=COMMIT_SHA=" + request.TestedSHA: "--build_metadata=COMMIT_SHA=" + request.SourceSHA,
		"--experimental_remote_downloader=":                "--experimental_remote_downloader=grpcs://example.invalid",
	} {
		bad := result
		build := *result.Build
		build.Command = slices.Clone(result.Build.Command)
		build.Command[slices.Index(build.Command, old)] = replacement
		bad.Build = &build
		if check, err := ServiceCICheck(request, "service-job", bad); err != nil || check.Conclusion != "failure" ||
			strings.Contains(check.Text, replacement) {
			t.Fatalf("a substituted worker argument certified or leaked the result: %#v, %v", check, err)
		}
	}
	for _, flags := range [][]string{nil, {"--keep_going=false"}, {"--nokeep_going", "--nokeep_going"}, {"--nokeep_going", "--keep_going=true"}} {
		bad := result
		testBuild := *result.TestBuild
		testBuild.Command = append(slices.Clone(testBuild.Command[:len(testBuild.Command)-1]), flags...)
		bad.TestBuild = &testBuild
		if check, err := ServiceCICheck(request, "service-job", bad); err != nil || check.Conclusion != "failure" {
			t.Fatalf("changed prerequisite build flags %v certified success: %#v, %v", flags, check, err)
		}
	}
	misordered := result
	testBuild := *result.TestBuild
	testBuild.Command = slices.Insert(slices.Clone(testBuild.Command[:len(testBuild.Command)-1]), 2, "--nokeep_going")
	misordered.TestBuild = &testBuild
	if check, err := ServiceCICheck(request, "service-job", misordered); err != nil || check.Conclusion != "failure" {
		t.Fatalf("a config following fail-fast certified success: %#v, %v", check, err)
	}
	wrongTest := result
	test := *result.Test
	test.Command = append(slices.Clone(test.Command), "--nokeep_going")
	wrongTest.Test = &test
	if check, err := ServiceCICheck(request, "service-job", wrongTest); err != nil || check.Conclusion != "failure" {
		t.Fatalf("a fail-fast test phase certified success: %#v, %v", check, err)
	}
	result.Test.ExitCode = &failure
	result.Test.FailedTargets = []string{"//ci:planted_failure"}
	result.ObservedJobExitCode = &workerFailed
	check, err = ServiceCICheck(request, "service-job", result)
	if err != nil || check.Conclusion != "failure" || !strings.Contains(check.Text, "//ci:planted_failure") {
		t.Fatalf("the selected failure was not reported: %#v, %v", check, err)
	}
	if strings.Contains(check.Text, "example.invalid") {
		t.Fatal("the private build event path leaked into the public check")
	}
	result.Test.ExitCode = &success
	result.ObservedJobExitCode = &success
	result.Test.FailedTargets = nil
	for _, enforced := range []string{"--flaky_test_attempts=1", "--runs_per_test=1"} {
		withoutFlag := result
		test := *result.Test
		test.Command = slices.DeleteFunc(slices.Clone(test.Command), func(arg string) bool { return arg == enforced })
		withoutFlag.Test = &test
		if check, err := ServiceCICheck(request, "service-job", withoutFlag); err != nil || check.Conclusion != "failure" {
			t.Fatalf("test invocation without %s certified success: %#v, %v", enforced, check, err)
		}
	}
	badSelection := result
	wrongBuild := *result.Build
	wrongBuild.SelectionSHA256 = strings.Repeat("e", 64)
	badSelection.Build = &wrongBuild
	if check, err := ServiceCICheck(request, "service-job", badSelection); err != nil || check.Conclusion != "failure" {
		t.Fatalf("unexpected selection certified the result: %#v, %v", check, err)
	}
	const privateMarker = "private-selection-should-never-reach-github"
	badSelection.Selection.SHA256, wrongBuild.SelectionSHA256 = privateMarker, privateMarker
	if check, err := ServiceCICheck(request, "service-job", badSelection); err != nil || check.Conclusion != "failure" ||
		strings.Contains(check.Text, privateMarker) {
		t.Fatalf("a malformed digest was accepted or leaked: %#v, %v", check, err)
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
	missingTest := result
	missingTest.ObservedSmallTests = new(0)
	if check, err := ServiceCICheck(request, "service-job", missingTest); err != nil || check.Conclusion != "failure" {
		t.Fatalf("a successful Bazel exit with a missing configured test passed: %#v, %v", check, err)
	}
	t.Run("configured Docker requirements", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			docker    string
			runtime   *ServiceCIRuntime
			completed bool
			want      string
		}{
			{"no Docker consumers", `,"docker_tests":0`, &ServiceCIRuntime{
				BazelSandbox: "linux-sandbox", SandboxOptionsSHA256: strings.Repeat("7", 64), UserNamespaceExit: &success,
			}, true, "success"},
			{"missing Linux isolation with zero Docker consumers", `,"docker_tests":0`, nil, true, "failure"},
			{"negative Docker count", `,"docker_tests":-1`, result.Runtime, true, "failure"},
			{"missing configured Docker count", "", result.Runtime, true, "failure"},
			{"incomplete selection", `,"docker_tests":0`, result.Runtime, false, "failure"},
			{"impossible Docker count", `,"docker_tests":2`, result.Runtime, true, "failure"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				attempt := result
				attempt.Selection = ServiceCISelection{}
				raw := `{"patterns":3,"small_tests":1,"sha256":"` + digest + `"` + tc.docker + `}`
				if err := json.Unmarshal([]byte(raw), &attempt.Selection); err != nil {
					t.Fatal(err)
				}
				attempt.SelectionComplete, attempt.Runtime = tc.completed, tc.runtime
				check, err := ServiceCICheck(request, "service-job", attempt)
				if err != nil || check.Conclusion != tc.want {
					t.Fatalf("check = %q, want %q, err = %v", check.Conclusion, tc.want, err)
				}
				if tc.want == "success" && (!strings.Contains(check.Text, `"docker_tests":0`) ||
					strings.Contains(check.Text, `"docker":`)) {
					t.Fatalf("receipt did not project just the observed runtime and zero Docker tests: %s", check.Text)
				}
			})
		}
	})
	guarded := result
	passedGuard := guard
	passedGuard.ExitCode, passedGuard.FailedTargets = &success, nil
	guarded.WorkspaceGuardRequired, guarded.WorkspaceGuardPhase = true, &passedGuard
	guarded.Selection.DockerTests = new(2)
	if check, err := ServiceCICheck(request, "service-job", guarded); err != nil || check.Conclusion != "success" {
		t.Fatalf("the separate guard was not counted as a Docker test: %#v, %v", check, err)
	}
	for name, runtime := range map[string]*ServiceCIRuntime{
		"missing observations": nil,
		"wrong sandbox": {BazelSandbox: "processwrapper-sandbox", SandboxOptionsSHA256: strings.Repeat("7", 64),
			UserNamespaceExit: &success, Docker: result.Runtime.Docker},
		"namespace denied": {BazelSandbox: "linux-sandbox", SandboxOptionsSHA256: strings.Repeat("7", 64),
			UserNamespaceExit: &workerFailed, Docker: result.Runtime.Docker},
		"Docker unobserved": {BazelSandbox: "linux-sandbox", SandboxOptionsSHA256: strings.Repeat("7", 64),
			UserNamespaceExit: &success, Docker: &ServiceCIDockerRuntime{Start: "passed", Isolation: "not_observed", Stop: "passed"}},
	} {
		t.Run(name, func(t *testing.T) {
			attempt := result
			attempt.Runtime = runtime
			if check, err := ServiceCICheck(request, "service-job", attempt); err != nil || check.Conclusion != "failure" {
				t.Fatalf("unproved runtime certified success: %#v, %v", check, err)
			}
		})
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
	unexpectedGuard := deadline
	unexpectedGuard.WorkspaceGuardPhase = &guard
	if check, err := ServiceCICheck(request, "service-job", unexpectedGuard); err != nil || check.Conclusion != "failure" ||
		strings.Contains(check.Text, `"timeout_seconds"`) {
		t.Fatalf("an unexpected guard failure certified a deadline-only result: %#v, %v", check, err)
	}
	unstartedGuard := deadline
	unstartedGuard.WorkspaceGuardRequired = true
	unstartedGuard.Test, unstartedGuard.Build = nil, nil
	if check, err := ServiceCICheck(request, "service-job", unstartedGuard); err != nil || check.Conclusion != "timed_out" {
		t.Fatalf("an unstarted required tail prevented a proven deadline: %#v, %v", check, err)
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
	emptySelection.Selection.DockerTests = &noTests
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

func TestServiceCIKeepsAFailureBeforeTheFirstBazelPhase(t *testing.T) {
	t.Parallel()
	request := AdmittedServiceCIRequest{serviceCIRequest: serviceCIRequest{Mode: "pr", RecipeSHA: strings.Repeat("a", 40)}}
	exit := 1
	result := ServiceCIResult{
		Request: request, ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod",
		ObservedJobExitCode: &exit, ObservedRecipeSHA: request.RecipeSHA,
		EvidenceSHA256: strings.Repeat("b", 64), WorkerRecordSHA256: strings.Repeat("c", 64),
		ReportedFailure: &ServiceCIFailure{ExitCode: exit},
	}
	for _, archiveAvailable := range []bool{false, true} {
		check, err := serviceCICheck(request, "manager", result, archiveAvailable)
		if err != nil || check.Conclusion != "failure" ||
			!strings.Contains(check.Text, `"reported_failure":{"exit_code":1}`) ||
			strings.Contains(check.Text, `"first_failed_phase"`) {
			t.Fatalf("archive available %t: lost the original pre-Bazel failure: %#v, %v", archiveAvailable, check, err)
		}
		if strings.Contains(check.Text, `"archive_unavailable"`) == archiveAvailable ||
			strings.Contains(check.Text, `"evidence_sha256"`) != archiveAvailable ||
			strings.Contains(check.Text, `"worker_record_sha256"`) != archiveAvailable {
			t.Fatalf("archive available %t: report-only failure changed archive proof: %s", archiveAvailable, check.Text)
		}
	}
}

func TestServiceCIExactTargetKeepsItsNativeExitOutsideTheOrdinaryDeadline(t *testing.T) {
	t.Parallel()
	request := AdmittedServiceCIRequest{serviceCIRequest: serviceCIRequest{Mode: "exact-target"}}
	exit := 124
	result := ServiceCIResult{
		Request: request, ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod", ObservedJobExitCode: &exit,
		EvidenceSHA256: strings.Repeat("b", 64), WorkerRecordSHA256: strings.Repeat("c", 64),
		TimeoutSeconds: 3600, PrepareBudgetSeconds: 3590, StopReason: "build-test-deadline",
		ReportedFailure: &ServiceCIFailure{ExitCode: exit},
	}
	check, err := ServiceCICheck(request, "manager", result)
	if err != nil || check.Conclusion != "failure" || !strings.Contains(check.Text, `"reported_failure":{"exit_code":124}`) ||
		strings.Contains(check.Text, `"timeout_seconds"`) || strings.Contains(check.Text, `"archive_unavailable"`) {
		t.Fatalf("the ordinary deadline erased the exact-target native exit: %#v, %v", check, err)
	}
}
