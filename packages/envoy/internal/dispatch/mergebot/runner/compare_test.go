package runner

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	greenStaging = "50503770135"
	redGroup     = "50559890508"
	greenBrowser = "50554931514"
)

func load(t *testing.T, run string) NativeEvidence {
	t.Helper()
	n, err := LoadNative(filepath.Join("testdata", "native", run))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func ciOkConclusion(t *testing.T, n NativeEvidence) string {
	t.Helper()
	for _, job := range n.Jobs {
		if job.Job == "ci-ok" {
			return job.Conclusion
		}
	}
	t.Fatalf("run %d has no ci-ok job", n.RunID)
	return ""
}

func runnerFromNative(n NativeEvidence) RunnerEvidence {
	checks := maps.Clone(nativeCheckOutcomes(n))
	r := RunnerEvidence{Verdict: "red", Selection: n.Selection, Checks: checks}
	if NativeVerdict(n).Green {
		r.Verdict = "green"
	}
	r.Targets = NativeTargets(n)
	status := map[Outcome]string{Passed: "PASSED", Failed: "FAILED"}
	if s, ok := status[checks["ci-step"]]; ok {
		for _, arch := range n.Selection.dockerArches() {
			r.Targets = append(r.Targets, TargetResult{Label: DockerCanary, Arch: arch, Status: s})
		}
	}
	if s, ok := status[checks["service-settings"]]; ok {
		r.Targets = append(r.Targets, TargetResult{Label: PostgresContract, Arch: "x86_64", Status: s})
	}
	return r
}

func TestNativeVerdictReproducesCiOk(t *testing.T) {
	for run, wantGreen := range map[string]bool{greenStaging: true, redGroup: false, greenBrowser: true} {
		t.Run(run, func(t *testing.T) {
			n := load(t, run)
			if got := ciOkConclusion(t, n) == "success"; got != wantGreen {
				t.Fatalf("captured ci-ok concluded %q; the fixture is not the run it names", ciOkConclusion(t, n))
			}
			v := NativeVerdict(n)
			if v.Green != wantGreen {
				t.Fatalf("NativeVerdict green=%v, GitHub's ci-ok concluded %s; reasons:\n%s", v.Green, ciOkConclusion(t, n), strings.Join(v.Reasons, "\n"))
			}
			if !wantGreen && !slices.ContainsFunc(v.Reasons, func(r string) bool {
				return strings.Contains(r, "test-x86_64 (12)") || strings.Contains(r, "ci-ok: test-x86_64 ended failure")
			}) {
				t.Fatalf("the red run's reasons do not name its failed leg:\n%s", strings.Join(v.Reasons, "\n"))
			}
		})
	}
}

func TestNativeLoadsCapturedSingleJobCI(t *testing.T) {
	dir := filepath.Join("testdata", "native", "50944622511")
	if raw := os.Getenv("LEGION_NATIVE_CI_BEP"); raw != "" {
		info, err := os.Stat(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Size() != 140011873 || !filepath.IsAbs(raw) {
			t.Fatal("LEGION_NATIVE_CI_BEP must name the unpacked bep.json from run 50944622511 by absolute path")
		}
		capture := dir
		dir = t.TempDir()
		for _, name := range []string{"run.json", "ci.yaml", "jobs.json"} {
			writeNativeFixtureFile(t, dir, name, readNativeFixtureFile(t, capture, name))
		}
		artifact := filepath.Join(dir, "bazel-bep")
		if err := os.Mkdir(artifact, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(raw, filepath.Join(artifact, "bep.json")); err != nil {
			t.Fatal(err)
		}
	}
	n, err := LoadNative(dir)
	if err != nil {
		t.Fatal(err)
	}
	if n.RunID != 50944622511 || n.Attempt != 1 || n.Event != "pull_request" ||
		len(n.Jobs) != 1 || n.Jobs[0].Job != "ci" || n.Jobs[0].Conclusion != "failure" {
		t.Fatalf("did not load the captured CI job: %+v", n)
	}
	v := NativeVerdict(n)
	reasons := strings.Join(v.Reasons, "\n")
	if v.Green || !strings.Contains(reasons, "Build and test") ||
		!strings.Contains(reasons, "bazel-bep") || !strings.Contains(reasons, "Bazel event stream is incomplete") {
		t.Fatalf("want the failed Bazel step and the incomplete artifact, got %+v", v)
	}
	if n.Selection.Complete || len(n.Legs) != 0 || n.Untouched != "" || len(n.CiOkNeeds) != 0 || len(NativeTargets(n)) != 0 {
		t.Fatalf("the run did not produce any per-leg evidence: %+v", n)
	}
	r := RunnerEvidence{Verdict: "red", Checks: map[string]Outcome{"browser-rows": Passed},
		Targets: []TargetResult{{Label: "//:runner_only_test", Arch: "x86_64", Status: "PASSED"}}}
	c := CompareGroup(n, r)
	if !c.Agree || len(c.Checks) != 1 || c.Checks[0].Native != Failed || c.Checks[0].Runner != Failed || len(c.Targets) != 0 {
		t.Fatalf("only the red job verdict is comparable, got %+v", c)
	}
	r.Verdict = "green"
	if c := CompareGroup(n, r); c.Agree || len(c.Disagreements()) == 0 {
		t.Fatalf("a green runner agreed with the captured failed job: %+v", c)
	}
}

func TestNativeBindsGitHubWaitStep(t *testing.T) {
	const workflow = `jobs:
  ci:
    steps:
      - name: Free disk space
        id: free-disk
        background: true
        run: 'true'
      - `
	for _, row := range []struct {
		name, declared, recorded string
		wantLoad                 bool
	}{
		{"anonymous wait", "wait: free-disk", "Wait", true},
		{"unexpected name at the wait position", "wait: free-disk", "Other step", false},
		{"named run cannot take a wait response", "name: wait free-disk\n        run: 'true'", "Wait", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			writeNativeFixtureFile(t, dir, "ci.yaml", workflow+row.declared+"\n")
			writeNativeFixtureFile(t, dir, "run.json", `{"event":"pull_request","conclusion":"failure"}`)
			writeNativeFixtureFile(t, dir, "jobs.json", `[{"name":"ci","status":"completed","conclusion":"failure","steps":[
				{"name":"Free disk space","conclusion":"success"},
				{"name":"`+row.recorded+`","conclusion":"failure"}
			]}]`)
			n, err := LoadNative(dir)
			if !row.wantLoad {
				if err == nil {
					t.Fatal("accepted a step name that disagrees with the workflow")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(n.Jobs) != 1 || n.Jobs[0].Conclusion != "failure" || len(n.Jobs[0].Steps) != 2 ||
				n.Jobs[0].Steps[1] != (NativeStep{Label: "wait free-disk", Conclusion: "failure"}) {
				t.Fatalf("did not bind the failed wait to its workflow identity: %+v", n.Jobs)
			}
		})
	}
}

func TestRecordedSingleJobInventory(t *testing.T) {
	text := readNativeFixtureFile(t, filepath.Join("testdata", "native", "50944622511"), "ci.yaml")
	checks := append(slices.Clone(commonSingleJobChecks()),
		notNeeded("failed-targets", "ci", "Collect failed test reports", singleJobReason, true))
	for _, row := range []struct {
		name, text string
		want       []string
	}{
		{"added step", text + "      - name: Check something new\n", []string{
			`ci: step "Check something new" has no RequiredChecks entry`,
		}},
		{"renamed step", strings.Replace(text, "name: Build and test", "name: Replacement build", 1), []string{
			`ci: step "Replacement build" has no RequiredChecks entry`,
			`ci: RequiredChecks entry build-and-test names absent step "Build and test"`,
		}},
		{"selection continues", strings.Replace(text, "name: Select affected targets with bazel-diff", "name: Select affected targets with bazel-diff\n        continue-on-error: true", 1), []string{
			`ci: RequiredChecks entry selection fails the group but step "Select affected targets with bazel-diff" continues on error`,
		}},
		{"build continues", strings.Replace(text, "name: Build and test", "name: Build and test\n        continue-on-error: true", 1), []string{
			`ci: RequiredChecks entry build-and-test fails the group but step "Build and test" continues on error`,
		}},
		{"unmodified", text, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if problems := singleJobInventoryProblems(t, row.text, checks); !slices.Equal(problems, row.want) {
				t.Fatalf("inventory problems %q, want %q", problems, row.want)
			}
		})
	}
}

func TestCurrentSingleJobInventory(t *testing.T) {
	text := readNativeFixtureFile(t, "../../../../../..", ".github/workflows/ci.yaml")
	for _, row := range []struct {
		name, text string
		want       []string
	}{
		{"unmodified", text, nil},
		{"another wait", text + "      - wait: another-setup\n", []string{
			`ci: step "wait another-setup" has no RequiredChecks entry`,
		}},
		{"empty step", text + "      - {}\n", []string{
			`ci: step "run " has no RequiredChecks entry`,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if problems := singleJobInventoryProblems(t, row.text, RequiredChecks()); !slices.Equal(problems, row.want) {
				t.Fatalf("inventory problems %q, want %q", problems, row.want)
			}
		})
	}
	const oomCheck = "name: Check for runner out-of-memory kills"
	for _, row := range []struct {
		name, old, replacement string
		want                   []string
	}{
		{"wait for a different step", "wait: free-disk", "wait: never-started", []string{
			`ci: step "wait never-started" has no RequiredChecks entry`,
			`ci: RequiredChecks entry setup names absent step "wait free-disk"`,
		}},
		{"ignore a runner OOM", oomCheck, oomCheck + "\n        continue-on-error: true", []string{
			`ci: RequiredChecks entry oom fails the group but step "Check for runner out-of-memory kills" continues on error`,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := strings.Replace(text, row.old, row.replacement, 1)
			if changed == text {
				t.Fatalf("control could not find %q in the current workflow", row.old)
			}
			if problems := singleJobInventoryProblems(t, changed, RequiredChecks()); !slices.Equal(problems, row.want) {
				t.Fatalf("inventory problems %q, want %q", problems, row.want)
			}
		})
	}
}

func singleJobInventoryProblems(t *testing.T, text string, checks []Check) []string {
	t.Helper()
	workflow, err := ParseWorkflow([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	jobs := workflow.GroupJobs()
	if len(jobs) != 1 || jobs[0].Key != "ci" || len(jobs[0].Steps) == 0 {
		t.Fatalf("the group route has no sole ci job with steps: %+v", jobs)
	}
	entries := map[string]Check{}
	var problems []string
	for _, check := range checks {
		if check.Job != "ci" {
			continue
		}
		if _, duplicate := entries[check.Step]; duplicate {
			problems = append(problems, "ci: duplicate RequiredChecks entry for "+check.Step)
		}
		if (check.Runner == nil) == (check.NotNeeded == "") {
			problems = append(problems, "ci: RequiredChecks entry "+check.ID+" needs exactly one runner or reason")
		}
		entries[check.Step] = check
	}
	for _, step := range jobs[0].Steps {
		check, found := entries[step.Label]
		delete(entries, step.Label)
		switch {
		case !found && !step.ContinueOnError:
			problems = append(problems, `ci: step "`+step.Label+`" has no RequiredChecks entry`)
		case step.ContinueOnError && check.FailsGroup:
			problems = append(problems, `ci: RequiredChecks entry `+check.ID+` fails the group but step "`+step.Label+`" continues on error`)
		}
	}
	for _, step := range slices.Sorted(maps.Keys(entries)) {
		problems = append(problems, `ci: RequiredChecks entry `+entries[step].ID+` names absent step "`+step+`"`)
	}
	return problems
}

func TestPrivateNamesIsNotNeededForTheLegacyComparison(t *testing.T) {
	found := false
	for _, check := range RequiredChecks() {
		if check.Job != "private-names" {
			continue
		}
		found = true
		if check.Runner != nil || check.NotNeeded == "" {
			t.Errorf("private-names step %q: want NotNeeded with a reason, got %+v", check.Step, check)
		}
	}
	if !found {
		t.Fatal("the legacy workflow has private-names but the inventory does not")
	}
}

func TestNativeSingleJobCIRequiresCompleteEvidence(t *testing.T) {
	capture := filepath.Join("testdata", "native", "50944622511")
	workflow := readNativeFixtureFile(t, capture, "ci.yaml")
	jobs := strings.ReplaceAll(readNativeFixtureFile(t, capture, "jobs.json"), `"failure"`, `"success"`)
	run := strings.ReplaceAll(readNativeFixtureFile(t, capture, "run.json"), `"failure"`, `"success"`)
	const start = `{"id":{"started":{}},"children":[{"buildFinished":{}}],"started":{"command":"test"}}` + "\n"
	const finish = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}` + "\n"
	const complete = start + finish
	const failedSummary = `{"id":{"testSummary":{"label":"//:example_test"}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	const startWithSummary = `{"id":{"started":{}},"children":[{"buildFinished":{}},{"testSummary":{"label":"//:example_test"}}],"started":{"command":"test"}}` + "\n"
	for _, row := range []struct {
		name, jobs, bep string
		green           bool
	}{
		{"complete", jobs, complete, true},
		{"missing job", "[]", complete, false},
		{"matrix alias is not ci", strings.Replace(jobs, `"name": "ci"`, `"name": "ci (1)"`, 1), complete, false},
		{"pending job", strings.Replace(jobs, `"conclusion": "success"`, `"conclusion": null`, 1), complete, false},
		{"job failed even though the workflow passed", strings.Replace(jobs, `"conclusion": "success"`, `"conclusion": "failure"`, 1), complete, false},
		{"running job with a conclusion", strings.Replace(jobs, `"status": "completed"`, `"status": "in_progress"`, 1), complete, false},
		{"missing steps", `[{"name":"ci","status":"completed","conclusion":"success","steps":[]}]`, complete, false},
		{"skipped build", strings.Replace(jobs, `"Build and test", "status": "completed", "conclusion": "success"`,
			`"Build and test", "status": "completed", "conclusion": "skipped"`, 1), complete, false},
		{"missing setup conclusion", strings.Replace(jobs, `"Find the comparison base", "status": "completed", "conclusion": "success"`,
			`"Find the comparison base", "status": "completed", "conclusion": null`, 1), complete, false},
		{"missing artifact", jobs, "", false},
		{"no finish", jobs, start, false},
		{"no last marker", jobs, start + strings.Replace(finish, `,"lastMessage":true`, "", 1), false},
		{"malformed suffix", jobs, complete + "{", false},
		{"build-only artifact", jobs, strings.Replace(complete, `"command":"test"`, `"command":"build"`, 1), false},
		{"nonzero Bazel exit", jobs, start + strings.Replace(finish, `"name":"SUCCESS"`, `"name":"BUILD_FAILURE","code":1`, 1), false},
		{"no tests is not success for the recorded job", jobs, start + strings.Replace(finish, `"name":"SUCCESS"`, `"name":"NO_TESTS_FOUND","code":4`, 1), false},
		{"failure name without exit code", jobs, start + strings.Replace(finish, `"name":"SUCCESS"`, `"name":"BUILD_FAILURE"`, 1), false},
		{"failed summary despite recorded success", jobs, startWithSummary + failedSummary + finish, false},
		{"zero exit with a flaky test", jobs, startWithSummary + strings.Replace(failedSummary, `"FAILED"`, `"FLAKY"`, 1) + finish, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			writeNativeFixtureFile(t, dir, "ci.yaml", workflow)
			writeNativeFixtureFile(t, dir, "run.json", run)
			writeNativeFixtureFile(t, dir, "jobs.json", row.jobs)
			if row.bep != "" {
				writeNativeFixtureFile(t, dir, "bazel-bep/bep.json", row.bep)
			}
			n, err := LoadNative(dir)
			if err != nil {
				if row.green {
					t.Fatal(err)
				}
				return
			}
			if v := NativeVerdict(n); v.Green != row.green {
				t.Fatalf("green=%v, want %v: %v", v.Green, row.green, v.Reasons)
			}
			if c := CompareGroup(n, RunnerEvidence{Verdict: "green"}); c.Agree != row.green {
				t.Fatalf("agreement=%v, want %v: %+v", c.Agree, row.green, c)
			}
		})
	}
	for _, row := range []struct {
		name, step, reported, label, conclusion string
		loadError, green                        bool
	}{
		{"unnamed wait passed", "      - wait: free-disk\n", "Wait", "wait free-disk", "success", false, true},
		{"unnamed wait failed", "      - wait: free-disk\n", "Wait", "wait free-disk", "failure", false, false},
		{"unnamed wait unfinished", "      - wait: free-disk\n", "Wait", "wait free-disk", "", false, false},
		{"named wait passed", "      - name: Wait for disk space\n        wait: free-disk\n", "Wait for disk space", "Wait for disk space", "success", false, true},
		{"named wait mismatched", "      - name: Wait for disk space\n        wait: free-disk\n", "Unrelated step", "Wait for disk space", "success", true, false},
		{"named wait prefix mismatched", "      - name: wait free-disk\n        wait: free-disk\n", "Unrelated step", "wait free-disk", "success", true, false},
		{"named run prefix mismatched", "      - name: run setup\n        run: echo ready\n", "Unrelated step", "run setup", "success", true, false},
		{"named action prefix mismatched", "      - name: uses setup\n        uses: ./setup\n", "Unrelated step", "uses setup", "success", true, false},
		{"unsupported unnamed step", "      - unsupported: setup\n", "Unrelated step", "run ", "success", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			writeNativeFixtureFile(t, dir, "ci.yaml", strings.Replace(workflow, "      - name: Build and test\n", row.step+"      - name: Build and test\n", 1))
			wait := `{ "name": "` + row.reported + `", "status": "completed", "conclusion": "` + row.conclusion + `" },` + "\n"
			writeNativeFixtureFile(t, dir, "jobs.json", strings.Replace(jobs, `{ "name": "Build and test",`, wait+`      { "name": "Build and test",`, 1))
			writeNativeFixtureFile(t, dir, "run.json", run)
			writeNativeFixtureFile(t, dir, "bazel-bep/bep.json", complete)
			n, err := LoadNative(dir)
			if (err != nil) != row.loadError {
				t.Fatalf("LoadNative error = %v, want error %v", err, row.loadError)
			}
			if row.loadError {
				return
			}
			if step, ok := n.Jobs[0].step(row.label); !ok || step.Conclusion != row.conclusion {
				t.Fatalf("wait step = %+v, found %v; want conclusion %q", step, ok, row.conclusion)
			}
			if v := NativeVerdict(n); v.Green != row.green {
				t.Fatalf("green=%v, want %v: %v", v.Green, row.green, v.Reasons)
			}
			if c := CompareGroup(n, RunnerEvidence{Verdict: "green"}); c.Agree != row.green {
				t.Fatalf("agreement=%v, want %v: %+v", c.Agree, row.green, c)
			}
		})
	}
}

func TestNativeReadsAffectedChecksForTheirOwnEvent(t *testing.T) {
	const workflow = `on:
  pull_request:
  push:
    branches: [main]
jobs:
  ci:
    if: github.event_name == 'pull_request'
    steps: &affected-checks
      - name: Build and test
  main-cache:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    steps: *affected-checks
`
	const ci = `{"name":"ci","status":"completed","conclusion":"success","steps":[{"name":"Build and test","status":"completed","conclusion":"success"}]}`
	const mainCache = `{"name":"main-cache","status":"completed","conclusion":"success","steps":[{"name":"Build and test","status":"completed","conclusion":"success"}]}`
	const skippedCI = `{"name":"ci","status":"completed","conclusion":"skipped","steps":[]}`
	const skippedMainCache = `{"name":"main-cache","status":"completed","conclusion":"skipped","steps":[]}`
	const start = `{"started":{"command":"test"}}` + "\n"
	const success = `{"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}` + "\n"
	const noTests = `{"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}},"lastMessage":true}` + "\n"

	for _, row := range []struct {
		name, run, jobs, bep string
		wantJob              string
		want                 Outcome
	}{
		{"staging push refused", `{"event":"push","head_branch":"automation/merge-bot/test/1"}`, mainCache, start + success, "", Missing},
		{"wrong job refused", `{"event":"push","head_branch":"main"}`, ci + "," + skippedMainCache, start + success, "", Missing},
		{"both jobs ran", `{"event":"pull_request"}`, ci + "," + mainCache, start + success, "", Missing},
		{"no artifact", `{"event":"push","head_branch":"main"}`, skippedCI + "," + mainCache, "", "main-cache", Missing},
		{"build-only artifact", `{"event":"push","head_branch":"main"}`, mainCache, strings.Replace(start, `"test"`, `"build"`, 1) + success, "main-cache", Missing},
		{"failed main job", `{"event":"push","head_branch":"main"}`, strings.Replace(mainCache, `"success"`, `"failure"`, 1), start + success, "main-cache", Failed},
		{"pull request", `{"event":"pull_request"}`, ci + "," + skippedMainCache, start + success, "ci", Passed},
		{"main push", `{"event":"push","head_branch":"main"}`, skippedCI + "," + mainCache, start + success, "main-cache", Passed},
		{"unlisted skipped job and no affected tests", `{"event":"push","head_branch":"main"}`, mainCache, start + noTests, "main-cache", Passed},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			writeNativeFixtureFile(t, dir, "ci.yaml", workflow)
			writeNativeFixtureFile(t, dir, "run.json", row.run)
			writeNativeFixtureFile(t, dir, "jobs.json", "["+row.jobs+"]")
			if row.bep != "" {
				writeNativeFixtureFile(t, dir, "bazel-bep/bep.json", row.bep)
			}
			n, err := LoadNative(dir)
			if row.wantJob == "" {
				if err == nil {
					t.Fatalf("loaded a job that does not belong to this event: %+v", n.Jobs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c := CompareGroup(n, RunnerEvidence{Verdict: "green"})
			if c.Native.Green != (row.want == Passed) || c.Agree != (row.want == Passed) ||
				len(c.Checks) != 1 || c.Checks[0].ID != row.wantJob || c.Checks[0].Native != row.want {
				t.Fatalf("want %s %s, got %+v", row.wantJob, row.want, c)
			}
		})
	}
}

func readNativeFixtureFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeNativeFixtureFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNativeVerdictJudgesEachGroupRouteAsCiOkDoes(t *testing.T) {
	asMergeGroup := func(n *NativeEvidence) {
		n.Event = "merge_group"
		n.HeadBranch = "gh-readonly-queue/main/pr-7055-b53a7a8d"
	}
	for _, row := range []struct {
		name   string
		mutate func(t *testing.T, n *NativeEvidence)
		reason string
	}{
		{
			name:   "a merge group's second attempt",
			mutate: func(t *testing.T, n *NativeEvidence) { asMergeGroup(n); n.Attempt = 2 },
		},
		{
			name:   "a staging push's second attempt",
			mutate: func(t *testing.T, n *NativeEvidence) { n.Attempt = 2 },
			reason: "ci-ok: attempt 2 of a merge-bot staging run",
		},
		{
			name: "a merge group whose private-names failed",
			mutate: func(t *testing.T, n *NativeEvidence) {
				asMergeGroup(n)
				jobLeg(t, n, "private-names", "").Conclusion = "failure"
			},
			reason: "ci-ok: private-names ended failure",
		},
		{
			name:   "a staging push whose private-names skipped",
			mutate: func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "private-names", "").Conclusion = "skipped" },
			reason: `ci-ok: private-names ended "skipped" on the merge bot's staging push`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			n := load(t, greenStaging)
			row.mutate(t, &n)
			v := NativeVerdict(n)
			if row.reason == "" {
				if !v.Green {
					t.Fatalf("want green; reasons:\n%s", strings.Join(v.Reasons, "\n"))
				}
				return
			}
			if v.Green || !slices.Equal(v.Reasons, []string{row.reason}) {
				t.Fatalf("want red for %q alone; green=%v, reasons:\n%s", row.reason, v.Green, strings.Join(v.Reasons, "\n"))
			}
		})
	}
}

func TestNativeVerdictAdmitsWhatCiOkAdmits(t *testing.T) {
	for _, row := range []struct {
		name      string
		untouched string
		mutate    func(t *testing.T, n *NativeEvidence)
		reason    string
	}{
		{name: "a failed leg the untouched step admitted", untouched: "pass"},
		{name: "a failed leg the untouched step did not admit", untouched: "fail", reason: "ci-ok: test-x86_64 ended failure"},
		{
			name:      "a cancelled leg beside the failed one",
			untouched: "pass",
			mutate:    func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "test-x86_64", "1").Conclusion = "cancelled" },
			reason:    "ci-ok: test-x86_64 ended failure",
		},
		{
			name:      "an unfinished leg beside the failed one",
			untouched: "pass",
			mutate:    func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "test-x86_64", "1").Conclusion = "" },
			reason:    "ci-ok: test-x86_64 ended failure",
		},
		{
			name:      "a docker leg GitHub passed whose canary was skipped",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				if !n.Selection.Legs["test-arm64"]["1"].Docker {
					t.Fatal("test-arm64 (1) is no docker leg in the capture")
				}
				concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the test Docker's contract", "skipped")
			},
			reason: "test-arm64 (1): check ci-step missing",
		},
		{
			name:      "a leg GitHub passed whose graph checks failed",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the graph, its inputs, the image triggers and the Go test name lists", "failure")
			},
			reason: "test-arm64 (1): check graph-checks failed",
		},
		{
			name:      "the failed leg's own canary left no result",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				leg := n.Selection.Legs["test-x86_64"]["12"]
				leg.Docker = true
				n.Selection.Legs["test-x86_64"]["12"] = leg
			},
			reason: "test-x86_64 (12): check ci-step missing",
		},
		{
			name:      "a docker leg GitHub passed whose canary was skipped, beside a failed leg of its job",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				if !n.Selection.Legs["test-arm64"]["1"].Docker {
					t.Fatal("test-arm64 (1) is no docker leg in the capture")
				}
				failed := jobLeg(t, n, "test-arm64", "2")
				concludeStep(t, failed, "Judge this leg", "failure")
				failed.Conclusion = "failure"
				concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the test Docker's contract", "skipped")
			},
			reason: "test-arm64 (1): check ci-step missing",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			n := load(t, redGroup)
			if n.Untouched != "fail" || jobLeg(t, &n, "test-x86_64", "12").Conclusion != "failure" {
				t.Fatalf("the red run's untouched step said %q; want fail, over a failed test-x86_64 (12)", n.Untouched)
			}
			ci := jobLeg(t, &n, "ci-ok", "")
			judge := slices.IndexFunc(ci.Steps, func(s NativeStep) bool { return s.Label == "Judge every job of this run" })
			if judge < 0 {
				t.Fatal("ci-ok has no step \"Judge every job of this run\"")
			}
			ci.Steps[judge].Conclusion = "success"
			ci.Conclusion = "success"
			n.Untouched = row.untouched
			if row.mutate != nil {
				row.mutate(t, &n)
			}
			v := NativeVerdict(n)
			if row.reason == "" {
				if !v.Green {
					t.Fatalf("want green; reasons:\n%s", strings.Join(v.Reasons, "\n"))
				}
				return
			}
			if v.Green || !slices.Contains(v.Reasons, row.reason) {
				t.Fatalf("want red for %q; green=%v, reasons:\n%s", row.reason, v.Green, strings.Join(v.Reasons, "\n"))
			}
		})
	}
}

func TestCompareGroupAgreesWithAFaithfulRunner(t *testing.T) {
	for _, run := range []string{greenStaging, redGroup, greenBrowser} {
		t.Run(run, func(t *testing.T) {
			n := load(t, run)
			c := CompareGroup(n, runnerFromNative(n))
			if !c.Agree {
				t.Fatalf("disagreements:\n%s", strings.Join(c.Disagreements(), "\n"))
			}
			ids := map[string]bool{}
			for _, check := range RequiredChecks() {
				if check.Job != "ci" {
					ids[check.ID] = true
				}
			}
			if len(c.Checks) != len(ids) {
				t.Fatalf("%d check rows, want one for each of the %d RequiredChecks IDs", len(c.Checks), len(ids))
			}
			if len(c.Targets) < 100 {
				t.Fatalf("only %d target rows: the comparison read too little of the run", len(c.Targets))
			}
			for _, row := range c.Targets {
				if row.Native == nil || row.Native.Arch == "" || row.Native.Status == "" || row.Native.Key != "" {
					t.Fatalf("target row %+v: want a native result with its architecture and status, and no key (the GitHub legs keep no execution log)", row)
				}
			}
			if run == redGroup {
				failed := slices.IndexFunc(c.Targets, func(row TargetComparison) bool {
					return row.Label == "//packages/daemon/internal/daemon:daemon_group5_test" && row.Arch == "x86_64"
				})
				if failed < 0 || c.Targets[failed].Native.Status != "FAILED" {
					t.Fatalf("the red run's failed target is not read FAILED on x86_64")
				}
			}
		})
	}
}

func TestCompareGroupKeepsCIOKWhenBothJobsArePresent(t *testing.T) {
	n := load(t, greenStaging)
	r := runnerFromNative(n)
	n.Jobs = append(n.Jobs, NativeJob{
		Job: "ci", Conclusion: "failure",
		Steps: []NativeStep{{Label: "Find the comparison base", Conclusion: "failure"}},
	})
	if c := CompareGroup(n, r); !c.Native.Green || !c.Agree {
		t.Fatalf("the extra job changed the ci-ok comparison: %v, %v", c.Native.Reasons, c.Disagreements())
	}
}

func jobLeg(t *testing.T, n *NativeEvidence, job, leg string) *NativeJob {
	t.Helper()
	for i := range n.Jobs {
		if n.Jobs[i].Job == job && n.Jobs[i].Leg == leg {
			return &n.Jobs[i]
		}
	}
	t.Fatalf("run %d has no %s (%s)", n.RunID, job, leg)
	return nil
}

func concludeStep(t *testing.T, job *NativeJob, label, conclusion string) {
	t.Helper()
	for i := range job.Steps {
		if job.Steps[i].Label == label {
			if job.Steps[i].Conclusion != "success" {
				t.Fatalf("%s's step %q concluded %q in the capture; the control needs a step that passed", job.name(), label, job.Steps[i].Conclusion)
			}
			job.Steps[i].Conclusion = conclusion
			return
		}
	}
	t.Fatalf("%s has no step %q", job.name(), label)
}

func firstLegLabel(t *testing.T, n NativeEvidence) string {
	labels := n.Selection.Legs["test-x86_64"]["1"].Labels
	if len(labels) == 0 {
		if t != nil {
			t.Fatal("test-x86_64 (1) requested no label in the capture")
		}
		return ""
	}
	return canonicalLabel(labels[0])
}

var controls = []struct {
	name     string
	run      string
	native   func(t *testing.T, n *NativeEvidence)
	runner   func(t *testing.T, r *RunnerEvidence)
	reason   string
	id       string
	label    func(n NativeEvidence) string
	absentOn string
}{
	{
		name: "the canary's result removed from a docker leg",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			if !n.Selection.Legs["test-arm64"]["1"].Docker {
				t.Fatal("test-arm64 (1) is no docker leg in the capture")
			}
			job := jobLeg(t, n, "test-arm64", "1")
			before := len(job.Steps)
			job.Steps = slices.DeleteFunc(job.Steps, func(s NativeStep) bool { return s.Label == "Check the test Docker's contract" })
			if len(job.Steps) != before-1 {
				t.Fatal("test-arm64 (1) has no canary step to remove")
			}
		},
		reason: "test-arm64 (1): check ci-step missing",
		id:     "ci-step",
	},
	{
		name: "graph-checks.sh's step concluded failure",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the graph, its inputs, the image triggers and the Go test name lists", "failure")
		},
		reason: "test-arm64 (1): check graph-checks failed",
		id:     "graph-checks",
	},
	{
		name: "ci-ok's browser-rows step concluded failure",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "ci-ok", ""), "Account for every browser target's rows", "failure")
		},
		reason: "ci-ok: browser rows failed",
		id:     "browser-rows",
	},
	{
		name: "one requested label without a judgment, and its leg's verdict step failed",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			label := firstLegLabel(t, *n)
			for _, leg := range n.Legs {
				if leg.Job == "test-x86_64" && leg.Leg == "1" {
					if _, ok := leg.Summaries[label]; !ok {
						t.Fatalf("%s has no judgment to remove", label)
					}
					delete(leg.Summaries, label)
				}
			}
			concludeStep(t, jobLeg(t, n, "test-x86_64", "1"), "Judge this leg", "failure")
		},
		reason:   "test-x86_64 (1): check verdict failed",
		id:       "verdict",
		label:    func(n NativeEvidence) string { return firstLegLabel(nil, n) },
		absentOn: "native",
	},
	{
		name: "a host leg's Postgres connection check concluded failure",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "test-x86_64", "1"), "Check the service allows the tests' Dispatch processes", "failure")
		},
		reason: "test-x86_64 (1): check service-settings failed",
		id:     "service-settings",
	},
	{
		name: "one requested test missing from the runner side while both verdicts are green",
		run:  greenStaging,
		runner: func(t *testing.T, r *RunnerEvidence) {
			if r.Verdict != "green" {
				t.Fatalf("the faithful runner run is %s, not green", r.Verdict)
			}
			labels := r.Selection.Requested()["x86_64"]
			i := slices.IndexFunc(r.Targets, func(t TargetResult) bool { return t.Arch == "x86_64" && t.Label == labels[0] })
			if i < 0 {
				t.Fatalf("the runner side has no result of %s to remove", labels[0])
			}
			r.Targets = slices.Delete(r.Targets, i, i+1)
		},
		id:       "verdict",
		label:    func(n NativeEvidence) string { return n.Selection.Requested()["x86_64"][0] },
		absentOn: "runner",
	},
	{
		name: "ci-ok failed at its checkout",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			job := jobLeg(t, n, "ci-ok", "")
			concludeStep(t, job, "uses actions/checkout", "failure")
			job.Conclusion = "failure"
		},
		reason: `ci-ok concluded "failure"`,
		id:     "judge",
	},
	{
		name: "the build graph's step concluded failure on a run whose ci.yaml has it",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			const read, write = "Read whether this leg runs a test that reads the build graph", "Write the build graph for this leg's tests that read it"
			legs := 0
			for i := range n.Jobs {
				job := &n.Jobs[i]
				if job.Job != "test-arm64" {
					continue
				}
				if slices.ContainsFunc(job.Steps, func(s NativeStep) bool { return s.Label == write }) {
					t.Fatalf("the capture's ci.yaml already has %q", write)
				}
				at := slices.IndexFunc(job.Steps, func(s NativeStep) bool { return s.Label == "Set up Bazel" })
				if at < 0 {
					t.Fatalf("%s has no step \"Set up Bazel\"", job.name())
				}
				conclusion := "skipped"
				if job.Leg == "1" {
					conclusion = "failure"
				}
				job.Steps = slices.Insert(job.Steps, at+1, NativeStep{Label: read, Conclusion: "success"}, NativeStep{Label: write, Conclusion: conclusion})
				legs++
			}
			if legs == 0 {
				t.Fatal("the capture has no test-arm64 leg")
			}
		},
		reason: "test-arm64 (1): check prepare failed",
		id:     "prepare",
	},
}

func TestMutatedRunsAreRedAndDisagree(t *testing.T) {
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			runner := runnerFromNative(load(t, control.run))
			native := load(t, control.run)
			if control.native != nil {
				control.native(t, &native)
			}
			if control.runner != nil {
				control.runner(t, &runner)
			}
			v := NativeVerdict(native)
			if control.runner == nil && v.Green {
				t.Fatalf("the mutated run's native verdict is green")
			}
			if control.reason != "" && !slices.Contains(v.Reasons, control.reason) {
				t.Fatalf("the native verdict does not give %q; reasons:\n%s", control.reason, strings.Join(v.Reasons, "\n"))
			}
			if control.runner != nil && (!v.Green || runner.Verdict != "green") {
				t.Fatalf("both aggregate verdicts must be green: native %v (%s), runner %s", v.Green, strings.Join(v.Reasons, "; "), runner.Verdict)
			}
			c := CompareGroup(native, runner)
			if c.Agree {
				t.Fatal("CompareGroup agrees with a runner run that omitted the broken result")
			}
			row := slices.IndexFunc(c.Checks, func(row CheckComparison) bool { return row.ID == control.id })
			if row < 0 || c.Checks[row].Agree {
				t.Fatalf("check %s agrees; disagreements:\n%s", control.id, strings.Join(c.Disagreements(), "\n"))
			}
			if control.label != nil {
				label := control.label(native)
				target := slices.IndexFunc(c.Targets, func(row TargetComparison) bool { return row.Label == label && row.Arch == "x86_64" })
				if target < 0 || c.Targets[target].Agree {
					t.Fatalf("target %s on x86_64 agrees or has no row", label)
				}
				if absent := map[string]*TargetResult{"native": c.Targets[target].Native, "runner": c.Targets[target].Runner}[control.absentOn]; absent != nil {
					t.Fatalf("target %s on x86_64 has a %s result, want none", label, control.absentOn)
				}
			}
			t.Logf("native: %s", strings.Join(v.Reasons, "; "))
			t.Logf("disagreements: %s", strings.Join(c.Disagreements(), "; "))
		})
	}
}
