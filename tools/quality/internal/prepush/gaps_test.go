package prepush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// A report-only step that could not run leaves the run incomplete: only a finding of one that
// ran is tolerated.
func TestAdvisoryIncompleteLeavesTheRunIncomplete(t *testing.T) {
	job := routerWorkflow + `  report:
    needs: changes
    runs-on: x
    continue-on-error: true
    steps:
      # prepush: check
      - name: Report with a missing tool
        run: quality-no-such-reporter --findings
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Report with a missing tool"); r.Status != run.StepIncomplete || !r.Advisory {
		t.Fatalf("the report is %+v, want incomplete and advisory", r)
	}
	if res.Verdict != run.StepIncomplete {
		t.Fatalf("verdict %s, want incomplete: a report-only step that never ran is no finding", res.Verdict)
	}
}

const compositeAction = `name: local
runs:
  using: composite
  steps:
    # prepush: prepare
    - name: Install
      if: env.FAIL_INSTALL == 'yes'
      shell: bash
      run: exit 3
    # prepush: check
    - name: First rule
      shell: bash
      run: test "${FAIL_FIRST:-}" != yes
    # prepush: check
    - name: Second rule
      shell: bash
      run: echo second
    # prepush: prepare
    - name: Tolerated fetch
      continue-on-error: ${{ env.TOLERATE == 'yes' }}
      shell: bash
      run: test "${TOLERATE:-}" != yes
    # prepush: check
    - name: Third rule
      shell: bash
      run: echo third
`

// A local composite action's children follow the job's rules: a failed check does not stop the
// checks after it, a failed preparation leaves the checks after it incomplete, and a child's
// continue-on-error is read as an expression.
func TestCompositeChildrenFollowTheJobRules(t *testing.T) {
	job := func(env string) string {
		return routerWorkflow + `  rules:
    needs: changes
    runs-on: x
    env:
` + env + `    steps:
      # prepush: check
      - uses: ./.github/actions/local
`
	}
	files := func(env string) map[string]string {
		return map[string]string{".github/workflows/ci.yaml": job(env), ".github/actions/local/action.yml": compositeAction}
	}
	root, plan := fixture(t, files("      FAIL_FIRST: yes\n      TOLERATE: yes\n"))
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "First rule"); r.Status != run.StepFailed {
		t.Fatalf("the failing rule is %+v", r)
	}
	for _, name := range []string{"Second rule", "Third rule"} {
		if r := result(t, res, name); r.Status != run.StepPassed {
			t.Errorf("%s after a failed check is %+v, want passed", name, r)
		}
	}
	if r := result(t, res, "Tolerated fetch"); r.Status != run.StepFailed || !r.Advisory {
		t.Errorf("the tolerated fetch is %+v, want failed and advisory", r)
	}
	if res.Verdict != run.StepFailed {
		t.Fatalf("verdict %s, want failed on the first rule: %v", res.Verdict, res.Reasons)
	}

	root, plan = fixture(t, files("      FAIL_INSTALL: yes\n"))
	res = execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	for _, name := range []string{"First rule", "Second rule", "Third rule"} {
		if r := result(t, res, name); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "preparation before it failed") {
			t.Errorf("%s after a failed preparation is %+v, want incomplete", name, r)
		}
	}
	// The preparation failed, as CI's step would: the run is failed, the checks after it unknown.
	if r := result(t, res, "Install"); r.Status != run.StepFailed || res.Verdict != run.StepFailed {
		t.Fatalf("the install is %+v and the verdict %s, want both failed", r, res.Verdict)
	}
}

// A tool a step could not provision (the image runner's refusal, a missing loader) says so in
// the file QUALITY_PREPUSH_INCOMPLETE names, and the step is incomplete whatever its exit: the
// ShellCheck gate's xargs turns the runner's 125 into 123.
func TestProvisioningRefusalIsIncompleteWhateverTheExit(t *testing.T) {
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: A gate whose tool could not run
        run: echo "the image runner refused" >> "$QUALITY_PREPUSH_INCOMPLETE"; exit 123
      # prepush: check
      - name: A gate that ran and failed
        run: exit 1
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "A gate whose tool could not run"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "the image runner refused") {
		t.Fatalf("the unprovisioned gate is %+v, want incomplete with the runner's words", r)
	}
	if r := result(t, res, "A gate that ran and failed"); r.Status != run.StepFailed {
		t.Fatalf("the gate that ran is %+v, want failed", r)
	}
}

// A line in the file QUALITY_PREPUSH_NOTES names is a part a step did not read that decides no
// verdict: the step's result keeps each line, and the summary prints them under the step, passed
// or not, so a passed check says what it left out.
func TestAStepsNotesReachItsResultAndTheSummary(t *testing.T) {
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: A gate that read part of its input
        run: |
          echo "the body is not read: no pull request is open" >> "$QUALITY_PREPUSH_NOTES"
          echo "the reviews are not read" >> "$QUALITY_PREPUSH_NOTES"
      # prepush: check
      - name: A gate that read all of it
        run: "true"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	want := []string{"the body is not read: no pull request is open", "the reviews are not read"}
	if r := result(t, res, "A gate that read part of its input"); r.Status != run.StepPassed || !slices.Equal(r.Notes, want) {
		t.Fatalf("the gate is %+v, want passed with notes %q", r, want)
	}
	if r := result(t, res, "A gate that read all of it"); len(r.Notes) != 0 {
		t.Fatalf("the gate with no notes is %+v", r)
	}
	var out bytes.Buffer
	summary(&out, res)
	for _, n := range want {
		if !strings.Contains(out.String(), "A gate that read part of its input\n               note: "+n) && !strings.Contains(out.String(), "               note: "+n+"\n") {
			t.Errorf("the summary does not print the note %q under its step:\n%s", n, out.String())
		}
	}
}

// A step the run must hold the machine for (one of several GiB, as the Go steps of the local
// memory table are) takes every slot: no other step runs beside it, so two of them never add up
// past a default pod's memory.
func TestAnExclusiveStepRunsAlone(t *testing.T) {
	job := routerWorkflow + `  heavy:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Heavy
        run: date +%s.%N > "$RUNNER_TEMP/../heavy.start"; sleep 1; date +%s.%N > "$RUNNER_TEMP/../heavy.end"
  light:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Light one
        run: sleep 0.4
      # prepush: check
      - name: Light two
        run: sleep 0.4
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, c *run.Contexts) {
		o.Exclusive = func(s *run.Step) bool { return s.Name == "Heavy" }
	})
	heavy := result(t, res, "Heavy")
	for _, name := range []string{"Light one", "Light two"} {
		r := result(t, res, name)
		if r.Status != run.StepPassed || heavy.Status != run.StepPassed {
			t.Fatalf("%s is %+v, Heavy %+v", name, r, heavy)
		}
		if r.Started.Before(heavy.Finished) && heavy.Started.Before(r.Finished) {
			t.Errorf("%s ran from %s to %s, beside Heavy (%s to %s)", name, r.Started.Format(time.StampMicro), r.Finished.Format(time.StampMicro), heavy.Started.Format(time.StampMicro), heavy.Finished.Format(time.StampMicro))
		}
	}
}

// The image runner's refusal reaches that file, and its tool is recorded.
func TestImageRunnerRefusalNamesItselfIncomplete(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "incomplete")
	t.Setenv("QUALITY_PREPUSH_INCOMPLETE", marker)
	t.Setenv("GITHUB_WORKSPACE", repoRoot(t))
	var stdout, stderr bytes.Buffer
	code := DockerMain([]string{"run", "--rm", "docker.io/library/alpine:3"}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("an unpinned image ran")
	}
	got, err := os.ReadFile(marker)
	if err != nil || !strings.Contains(string(got), "is not one .github/ci-images.yaml pins") {
		t.Fatalf("the incomplete file holds %q, %v", got, err)
	}
}

// The router's own preparation overlaps the preparation of a job that starts beside it.
func TestRouterPreparationOverlapsOtherPreparation(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", "    steps:\n      # prepush: prepare\n      - name: Generate the filters\n        run: sleep 1.5\n", 1) + `  lint:
    needs: changes
    if: ${{ !cancelled() }}
    runs-on: x
    steps:
      # prepush: prepare
      - name: Install the lint tools
        run: sleep 1.5 && echo installed
      # prepush: check
      - name: Lint
        run: echo lint
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 4)
	gen, inst := result(t, res, "Generate the filters"), result(t, res, "Install the lint tools")
	if !inst.Started.Before(gen.Finished) || !gen.Started.Before(inst.Finished) {
		t.Fatalf("the router's generation (%v-%v) and the lint job's install (%v-%v) did not overlap", gen.Started, gen.Finished, inst.Started, inst.Finished)
	}
}

// A failed filter generation selects every job and leaves the run incomplete.
func TestFailOpenGenerationIsIncomplete(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", "    steps:\n      # prepush: prepare\n      - id: generate\n        name: Generate the filters\n        run: echo every_filter=true >> \"$GITHUB_OUTPUT\"\n", 1) + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Lint
        run: echo lint
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "true"}, nil, 2)
	if res.Filters.Generation == "" || res.Verdict != run.StepIncomplete {
		t.Fatalf("generation %q verdict %s, want the fall-open named and incomplete", res.Filters.Generation, res.Verdict)
	}
	if !slices.ContainsFunc(res.Reasons, func(r string) bool { return strings.Contains(r, "fell open") }) {
		t.Fatalf("reasons %v name no fall-open", res.Reasons)
	}
}

// A setup action is preparation: an out-of-scope marker on one is refused.
func TestSetupActionUnderOutOfScopeIsRefused(t *testing.T) {
	root := tree(t, map[string]string{".github/workflows/ci.yaml": prWorkflow + "      # prepush: out-of-scope: transport\n      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e\n"})
	mustHave(t, problems(t, root), "actions/setup-go is tool setup, which only a prepare marker can name")
}

// A pull request the command could not read leaves the run incomplete: its number, labels and
// base decide what CI selects.
func TestUnreadPullRequestLeavesTheRunIncomplete(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n")
	for name, gh := range map[string]string{"no gh": "", "a refused read": fakeGH(t, map[string]string{})} {
		opts := runOptions(t, co, "")
		opts.GH = gh
		var stdout, stderr bytes.Buffer
		res, err := Run(context.Background(), opts, &stdout, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		if res.Verdict != run.StepIncomplete || !slices.ContainsFunc(res.Reasons, func(r string) bool { return strings.Contains(r, "pull request") }) {
			t.Errorf("%s: verdict %s reasons %v, want incomplete naming the pull request", name, res.Verdict, res.Reasons)
		}
	}
}

// A run that cannot start its checks still writes its result: incomplete, with the reason.
func TestOutIsWrittenWhenTheChecksCannotStart(t *testing.T) {
	co := newCheckout(t, map[string]string{"a.txt": "base\n", ".github/workflows/ci.yaml": routerWorkflow})
	testgit.Commit(t, co.caller, map[string]string{"a.txt": "head\n"}, nil, "the change")
	co.moveTarget(t, map[string]string{"a.txt": "target\n"})
	out := filepath.Join(t.TempDir(), "result.json")
	var stdout, stderr bytes.Buffer
	if _, err := Run(context.Background(), runOptions(t, co, out), &stdout, &stderr); err == nil {
		t.Fatal("a conflicting merge ran")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("no result was written: %v", err)
	}
	var res run.CIResult
	if err := json.Unmarshal(raw, &res); err != nil || res.Verdict != run.StepIncomplete || !strings.Contains(strings.Join(res.Reasons, "\n"), "conflicts") {
		t.Fatalf("the result is %+v, %v; want incomplete naming the conflict", res, err)
	}
}

// The command runs on Linux alone: the pinned images' tools are Linux programs.
func TestPrepushRefusesAHostThatIsNotLinux(t *testing.T) {
	saved := hostOS
	t.Cleanup(func() { hostOS = saved })
	hostOS = "darwin"
	co := runCheckout(t, "")
	var stdout, stderr bytes.Buffer
	if _, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "Linux") {
		t.Fatalf("Run on darwin = %v, want a refusal naming Linux", err)
	}
}

// Two jobs' preparations are one only when their whole environments agree.
func TestPreparationsOfDifferentJobEnvironmentsAreNotShared(t *testing.T) {
	step := "    steps:\n      # prepush: prepare\n      - name: Install\n        run: echo \"$MODE\" > \"$RUNNER_TEMP/mode\"\n      # prepush: check\n      - name: Check %s\n        run: test \"$(cat \"$RUNNER_TEMP/mode\")\" = %s\n"
	workflow := routerWorkflow +
		"  a:\n    needs: changes\n    runs-on: x\n    env:\n      MODE: a\n" + strings.ReplaceAll(step, "%s", "a") +
		"  b:\n    needs: changes\n    runs-on: x\n    env:\n      MODE: b\n" + strings.ReplaceAll(step, "%s", "b")
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	for _, name := range []string{"Check a", "Check b"} {
		if r := result(t, res, name); r.Status != run.StepPassed {
			t.Errorf("%s is %+v: its job took the other job's preparation", name, r)
		}
	}
}

// A run with a failed check and an incomplete one is failed: the failure is known whatever the
// incomplete step would have found, and both are listed.
func TestAFailureOutranksAnIncompleteStep(t *testing.T) {
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Fails
        run: exit 1
      # prepush: check
      - name: Has no tool
        run: quality-no-such-program
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if res.Verdict != run.StepFailed {
		t.Fatalf("verdict %s, want failed: %v", res.Verdict, res.Reasons)
	}
	joined := strings.Join(res.Reasons, "\n")
	if !strings.Contains(joined, "Fails failed") || !strings.Contains(joined, "Has no tool is incomplete") {
		t.Fatalf("reasons %v name not both", res.Reasons)
	}
}

// A run leaves its logs and result, and removes the bulk of what its steps wrote outside the tree.
func TestARunRemovesItsScratch(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Writes scratch\n        run: head -c 100000 /dev/zero > \"$RUNNER_TEMP/bulk\"\n")
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if res.Logs == "" {
		t.Fatal("the result names no logs")
	}
	var left []string
	_ = filepath.WalkDir(res.Logs, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(p, string(filepath.Separator)+"logs"+string(filepath.Separator)) {
			left = append(left, p)
		}
		return nil
	})
	if len(left) != 0 {
		t.Fatalf("the run left %v beside its logs", left)
	}
	if r := result(t, res, "Writes scratch"); r.Log == "" {
		t.Fatal("the step's log is gone")
	} else if _, err := os.Stat(r.Log); err != nil {
		t.Fatalf("the step's log %s is gone: %v", r.Log, err)
	}
}

// The reason a moved HEAD gives names the two heads and nothing more.
func TestMovedHeadReasonPrintsNoNil(t *testing.T) {
	if got := movedHead("aaa", "bbb", nil); strings.Contains(got, "<nil>") || !strings.Contains(got, "aaa") || !strings.Contains(got, "bbb") {
		t.Fatalf("the reason is %q", got)
	}
	if got := movedHead("aaa", "", errors.New("unreadable")); !strings.Contains(got, "unreadable") {
		t.Fatalf("the reason %q names no read error", got)
	}
}

// A run's logs and scratch, and its steps' TMPDIR, live beside its execution tree, on the tree's
// disk, not in the caller's TMPDIR: a pod's TMPDIR can be memory (gVisor's root filesystem), where
// a build's temporary files count against the pod's memory limit.
func TestARunKeepsItsFilesBesideTheTree(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: test \"${RUNNER_TEMP#$OUTER}\" = \"$RUNNER_TEMP\"\n        env:\n          OUTER: "+os.Getenv("TMPDIR")+"\n"+
		"      # prepush: check\n      - name: Temp\n        run: case \"$TMPDIR\" in */runs/run-*/tmp) touch \"$TMPDIR/x\" ;; *) exit 1 ;; esac\n")
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	state := os.Getenv("XDG_STATE_HOME")
	if !strings.HasPrefix(res.Logs, state+string(filepath.Separator)) {
		t.Fatalf("the run's files are at %s, not under the state home %s", res.Logs, state)
	}
	if r := result(t, res, "Lint"); r.Status != run.StepPassed {
		t.Fatalf("RUNNER_TEMP is under the caller's TMPDIR: %+v", r)
	}
	if r := result(t, res, "Temp"); r.Status != run.StepPassed {
		t.Fatalf("a step's TMPDIR is not the run's own, beside the tree: %+v", r)
	}
}

// A run that stops on an error before its jobs start leaves no directory of its own beside the
// tree, where a run that reaches its jobs keeps one, its logs.
func TestARunThatStopsEarlyLeavesNoRunDirectory(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n")
	opts := runOptions(t, co, "")
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), opts, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	runs := filepath.Dir(res.Logs)
	kept := entries(t, runs)
	if !slices.Contains(kept, filepath.Base(res.Logs)) {
		t.Fatalf("the run's directory %s is not in %s: %v", res.Logs, runs, kept)
	}
	opts.mutate = func(*run.CIPlan) error { return errors.New("a planted error") }
	if _, err := Run(context.Background(), opts, &stdout, &stderr); err == nil {
		t.Fatal("the planted error did not stop the run")
	}
	if after := entries(t, runs); !slices.Equal(after, kept) {
		t.Fatalf("the run that stopped early left %v beside the tree, where %v were", after, kept)
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// A run that was killed (OOM, SIGKILL) left its scratch; the next run of the checkout, holding the
// tree's lock, removes every earlier run's scratch and keeps the logs of the newest 20 runs only.
func TestARunRemovesEarlierRunsScratchAndKeepsTwentyRunsLogs(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n")
	opts := runOptions(t, co, "")
	var stdout, stderr bytes.Buffer
	first, err := Run(context.Background(), opts, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	runs := filepath.Dir(first.Logs)
	// A killed run's directory: its scratch and its logs.
	killed := filepath.Join(runs, "run-killed")
	for path, data := range map[string]string{"select.git/HEAD": "x", "jobs/lint/temp/cache.bin": "scratch", "jobs/lint/logs/000-step.log": "log"} {
		p := filepath.Join(killed, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for i := range 25 {
		dir := filepath.Join(runs, fmt.Sprintf("run-old-%02d", i))
		if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Run(context.Background(), opts, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"select.git", "jobs/lint/temp"} {
		if _, err := os.Stat(filepath.Join(killed, gone)); err == nil {
			t.Errorf("the killed run's %s is still there", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(killed, "jobs/lint/logs/000-step.log")); err != nil {
		t.Errorf("the killed run's log is gone: %v", err)
	}
	left := entries(t, runs)
	if len(left) != 20 {
		t.Fatalf("runs/ holds %d runs, want the newest 20: %v", len(left), left)
	}
	// The new run, the first, the killed one and the 17 newest of the 25 old ones.
	for i := range 25 {
		name := fmt.Sprintf("run-old-%02d", i)
		if kept := slices.Contains(left, name); kept != (i >= 8) {
			t.Errorf("%s kept is %v, want %v", name, kept, i >= 8)
		}
	}
}
