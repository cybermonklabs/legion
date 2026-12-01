package prepush

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// A run from a git hook, where git exports GIT_DIR, leaves the caller's HEAD on its branch.
func TestGitFromAHookLeavesTheCallersHEAD(t *testing.T) {
	co := newCheckout(t, map[string]string{"a.txt": "a\n"})
	head := testgit.Commit(t, co.caller, map[string]string{"b.txt": "b\n"}, nil, "the change")
	t.Setenv("GIT_DIR", filepath.Join(co.caller, ".git"))
	t.Setenv("GIT_WORK_TREE", co.caller)
	sel := filepath.Join(t.TempDir(), "select.git")
	if err := SelectionRepo(context.Background(), co.caller, sel, head); err != nil {
		t.Fatal(err)
	}
	if _, err := ChangedFiles(context.Background(), co.caller, "HEAD~1", head); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_WORK_TREE")
	if ref := testgit.Git(t, co.caller, "symbolic-ref", "HEAD"); ref != "refs/heads/feat/x" {
		t.Fatalf("the caller's HEAD is %s, want refs/heads/feat/x", ref)
	}
	if got := testgit.Git(t, sel, "rev-parse", "HEAD"); got != head {
		t.Fatalf("the selection repository's HEAD is %s, want %s", got, head)
	}
}

// Two composite checks of one job, each with a setup child, each run their own tool.
func TestCompositesInOneJobKeepTheirOwnPath(t *testing.T) {
	action := func(version, wait string) string {
		return `name: setup-and-check
runs:
  using: composite
  steps:
    # prepush: prepare
    - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
      with:
        go-version: ` + version + `
    # prepush: check
    - name: Uses its own tool
      shell: bash
      run: sleep ` + wait + `; test "$(tool)" = ` + version + `
`
	}
	job := routerWorkflow + `  build:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - uses: ./.github/actions/a
      # prepush: check
      - uses: ./.github/actions/b
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job, ".github/actions/a/action.yml": action("1.0.1", "1"), ".github/actions/b/action.yml": action("1.0.2", "0.2")})
	tools := map[string]string{}
	for _, v := range []string{"1.0.1", "1.0.2"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\necho "+v+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		tools[v] = dir
	}
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
		o.Actions["actions/setup-go"] = func(_ context.Context, call run.ActionCall) (run.ActionEffect, error) {
			return run.ActionEffect{Path: []string{tools[call.With["go-version"]]}}, nil
		}
	})
	for _, r := range res.Steps {
		if r.Name == "Uses its own tool" && r.Status != run.StepPassed {
			t.Errorf("a composite's check ran another composite's tool: %+v", r)
		}
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
}

// A job CI selects runs even when the lane rewrite reads its condition as false.
func TestAJobCISelectsRunsWhenTheRewriteDropsIt(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "      matched:", "      browser: ${{ contains(github.event.pull_request.labels.*.name, 'lane:browser') && steps.filter.outputs.browser || 'false' }}\n      matched:", 1) + `  references:
    needs: changes
    if: needs.changes.outputs.browser != 'true'
    runs-on: x
    steps:
      # prepush: check
      - name: Check the references
        run: echo references
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false", "browser": "true"}, nil, 2)
	if r := result(t, res, "Check the references"); r.Status != run.StepPassed || r.SelectedBy != "ci" {
		t.Fatalf("the job CI runs is %+v, want passed and selected by CI", r)
	}
}

// A job that needs a reusable workflow's call reads the call's result once its called jobs end.
func TestACallJobEndsWithItsCalledJobs(t *testing.T) {
	workflow := routerWorkflow + `  call:
    needs: changes
    uses: ./.github/workflows/called.yaml
  after:
    needs: call
    if: always()
    runs-on: x
    steps:
      # prepush: check
      - name: Reads the call's result
        run: test "${{ needs.call.result }}" = failure
`
	called := "on:\n  workflow_call:\njobs:\n  inner:\n    runs-on: x\n    steps:\n      # prepush: prepare\n      - name: Fails\n        run: sleep 0.5; exit 1\n      # prepush: check\n      - name: Inner check\n        run: echo inner\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/called.yaml": called})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Reads the call's result"); r.Status != run.StepPassed {
		t.Fatalf("the dependent's check is %+v, want passed on the call's failure", r)
	}
}

// Identical preparations of two jobs whose environments differ do not run at once in the tree,
// the router's among them: two installs into one tree at once race on its files.
func TestIdenticalPreparationsDoNotOverlap(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", "    env:\n      MODE: router\n    steps:\n      # prepush: prepare\n      - name: Install router\n        run: sleep 0.5; echo installed\n", 1) +
		"  a:\n    needs: changes\n    if: ${{ !cancelled() }}\n    runs-on: x\n    env:\n      MODE: a\n    steps:\n      # prepush: prepare\n      - name: Install a\n        run: sleep 0.5; echo installed\n      # prepush: check\n      - name: Check a\n        run: echo ok\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 4)
	a, b := result(t, res, "Install a"), result(t, res, "Install router")
	if a.Started.Before(b.Finished) && b.Started.Before(a.Finished) {
		t.Fatalf("the two identical installs overlapped: a %v-%v router %v-%v", a.Started, a.Finished, b.Started, b.Finished)
	}
}

// A host prerequisite this machine lacks gets a shim, so a step that runs it is incomplete.
func TestMissingHostToolIsShimmed(t *testing.T) {
	dir, err := missingShims(t.TempDir(), []string{t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"jq", "python3", "tmux"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("no shim for %s: %v", name, err)
		}
	}
	if !IsMissingShim("jq") {
		t.Fatal("jq is not a shim name")
	}
}

// An origin URL that holds a credential names the repository and never the credential.
func TestRepositoryNeverPrintsCredentials(t *testing.T) {
	// The URLs are built here, so no line of this file holds a URL with a credential in it.
	cred := strings.Join([]string{"x-access-token", "SECRET-VALUE"}, ":")
	got, err := Repository("https://" + cred + "@github.com/acme/repo.git")
	if err != nil || got != "acme/repo" {
		t.Fatalf("Repository = %q, %v; want acme/repo", got, err)
	}
	if _, err := Repository("https://" + cred + "@example.invalid/acme/repo"); err == nil || strings.Contains(err.Error(), "SECRET-VALUE") {
		t.Fatalf("the refusal %v prints the credential", err)
	}
}

// A branch name with characters a query reserves still finds its pull request.
func TestPullRequestLookupEscapesTheBranch(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls?head=acme%3Afeat%2Fa%2Bb&state=open&per_page=100": `[{"number":3,"base":{"ref":"main"},"labels":[]}]`,
	})
	pr, err := ReadPullRequest(context.Background(), gh, "acme/repo", "feat/a+b", "main")
	if err != nil || pr == nil || pr.Number != 3 {
		t.Fatalf("ReadPullRequest = %+v, %v; want #3", pr, err)
	}
}

// A selected call of a reusable workflow that holds a job with no check ends: the job with no
// check is never started, so the call waits only for the jobs it runs.
func TestACallWithAJobOfNoCheckEnds(t *testing.T) {
	workflow := routerWorkflow + `  call:
    needs: changes
    uses: ./.github/workflows/called.yaml
`
	called := "on:\n  workflow_call:\njobs:\n  checks:\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Called check\n        run: echo ok\n  suite:\n    runs-on: x\n    steps:\n      # prepush: out-of-scope: behavior\n      - name: Suite\n        run: exit 1\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/called.yaml": called})
	done := make(chan run.CIResult, 1)
	go func() { done <- execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2) }()
	select {
	case res := <-done:
		if res.Verdict != run.StepPassed {
			t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the run of a call with a job of no check did not end in 30 s")
	}
}

// With a run token, work a step left running is the run's own only when it holds the token: the
// job's end still finds it, and makes the step incomplete.
func TestJobEndFindsOnlyItsOwnGroups(t *testing.T) {
	job := routerWorkflow + "  test:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Leaves work running\n        run: (sleep 30) &\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	for _, tc := range []struct {
		name   string
		holds  bool
		status string
	}{{"holds the token", true, run.StepIncomplete}, {"holds no token", false, run.StepPassed}} {
		res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
			o.RunToken = "token-" + tc.name
			if tc.holds {
				o.BaseEnv = append(o.BaseEnv, gitx.RunTokenEnv+"="+o.RunToken)
			}
		})
		if r := result(t, res, "Leaves work running"); r.Status != tc.status {
			t.Errorf("%s: the step is %s, want %s", tc.name, r.Status, tc.status)
		}
	}
}

// A call whose inputs cannot be read makes each called check incomplete once: one row for each
// step, never a second one that says not applicable.
func TestAnUnreadCallRecordsEachCalledCheckOnce(t *testing.T) {
	workflow := routerWorkflow + `  call:
    needs: changes
    uses: ./.github/workflows/called.yaml
    with:
      undeclared: x
`
	called := "on:\n  workflow_call:\njobs:\n  checks:\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Called check\n        run: echo ok\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/called.yaml": called})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	seen := map[string]string{}
	for _, r := range res.Steps {
		if prev, ok := seen[r.Identity]; ok {
			t.Errorf("%s has two rows: %s and %s", r.Identity, prev, r.Status)
		}
		seen[r.Identity] = r.Status
	}
	if r := result(t, res, "Called check"); r.Status != run.StepIncomplete || res.Verdict != run.StepIncomplete {
		t.Fatalf("the called check is %+v and the verdict %s, want both incomplete", r, res.Verdict)
	}
}

// A step whose condition or continue-on-error cannot be read is decided alike in a job and in a
// local action: incomplete, with the outcome failure, which a later step's condition reads.
func TestUnreadStepsAreDecidedAlikeInAJobAndAnAction(t *testing.T) {
	steps := `      # prepush: check
      - id: cond
        if: ${{ nosuch.value }}
        name: Unjudged condition
        run: echo ran
      # prepush: check
      - id: coe
        name: Unread continue-on-error
        continue-on-error: ${{ nosuch.value }}
        run: echo ran
      # prepush: check
      - name: Reads the outcomes
        if: always() && steps.cond.outcome == 'failure' && steps.coe.outcome == 'failure'
        run: echo read
`
	inJob := routerWorkflow + "  rules:\n    needs: changes\n    runs-on: x\n    steps:\n" + steps
	inAction := routerWorkflow + "  rules:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - uses: ./.github/actions/local\n"
	action := "name: local\nruns:\n  using: composite\n  steps:\n" + strings.ReplaceAll(steps, "\n      ", "\n    ")[2:]
	action = strings.ReplaceAll(action, "        run:", "      shell: bash\n      run:")
	action = strings.ReplaceAll(action, "        if:", "      if:")
	action = strings.ReplaceAll(action, "        name:", "      name:")
	action = strings.ReplaceAll(action, "        continue-on-error:", "      continue-on-error:")
	for name, files := range map[string]map[string]string{
		"in a job":     {".github/workflows/ci.yaml": inJob},
		"in an action": {".github/workflows/ci.yaml": inAction, ".github/actions/local/action.yml": action},
	} {
		root, plan := fixture(t, files)
		res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
		for _, step := range []string{"Unjudged condition", "Unread continue-on-error"} {
			if r := result(t, res, step); r.Status != run.StepIncomplete {
				t.Errorf("%s: %s is %+v, want incomplete", name, step, r)
			}
		}
		if r := result(t, res, "Reads the outcomes"); r.Status != run.StepPassed {
			t.Errorf("%s: the step that reads the outcomes is %+v, want passed", name, r)
		}
	}
}

// With one slot, the log shows at most one step started and not yet ended: a remote action is
// logged as started only once it holds its slot, as a script is.
func TestTheLogShowsAStepStartedOnlyWhenItStarts(t *testing.T) {
	job := func(id string) string {
		return "  " + id + ":\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: prepare\n      - name: Set up " + id + "\n        uses: actions/setup-node@820762786026740c76f36085b0efc4a31fe5020\n      # prepush: check\n      - name: Check " + id + "\n        run: echo " + id + "\n"
	}
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": routerWorkflow + job("a") + job("b") + job("c")})
	var log bytes.Buffer
	var mu sync.Mutex
	executeAs(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 1, func(o *run.ExecOptions, _ *run.Contexts) {
		o.Log = &lockedWriter{w: &log, mu: &mu}
		o.Actions["actions/setup-node"] = func(context.Context, run.ActionCall) (run.ActionEffect, error) {
			time.Sleep(200 * time.Millisecond)
			return run.ActionEffect{}, nil
		}
	})
	inflight, most := 0, 0
	for _, line := range strings.Split(log.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "▶ "):
			inflight++
		case strings.HasPrefix(line, "✓ "), strings.HasPrefix(line, "✗ "), strings.HasPrefix(line, "… "):
			inflight--
		}
		most = max(most, inflight)
	}
	if most > 1 {
		t.Fatalf("with one slot the log shows %d steps started at once:\n%s", most, log.String())
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// The package's tests, run inside a step of an outer prepush run, write nothing into that run's
// files: the shim test that refuses a docker pull on purpose leaves the outer run's file empty.
func TestTestsWriteNothingIntoAnOuterRun(t *testing.T) {
	outer := filepath.Join(t.TempDir(), "outer-run")
	if err := os.WriteFile(outer, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestTheTestBinaryIsTheShimByName$", "-test.count=1")
	cmd.Env = append(os.Environ(), run.RunIncompleteFile+"="+outer, run.IncompleteFile+"="+outer, "GITHUB_JOB=outer")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the shim test: %v\n%s", err, out)
	}
	if raw, _ := os.ReadFile(outer); len(raw) != 0 {
		t.Fatalf("the outer run's file holds %q", raw)
	}
}

// A job whose name is an expression is named as GitHub names it, the expression read: CI's record
// names ci.yaml's pr-title job "pr-title" on a pull request, and so does the local result.
func TestAJobNamedByAnExpressionIsNamedAsGitHubNamesIt(t *testing.T) {
	job := routerWorkflow + "  pr-title:\n    name: ${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || 'pr-title' }}\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Check the title\n        run: echo ok\n"
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Check the title"); r.Job != "pr-title" {
		t.Fatalf("the job is named %q, want pr-title", r.Job)
	}
}

// A step the local memory table names runs with what it adds (a Go step's compile parallelism and
// heap limit), on top of the step's own environment, which keeps its own flags; no other step is
// touched.
func TestALocalStepEnvironmentAddsToTheNamedStepAlone(t *testing.T) {
	job := "  vet:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Vet for darwin\n        env:\n          GOFLAGS: -mod=mod\n        run: test \"$GOFLAGS\" = '-mod=mod -p=1' && test \"$GOMEMLIMIT\" = 3GiB\n      # prepush: check\n      - name: Vet for linux\n        run: test -z \"$GOMEMLIMIT\"\n"
	old := localStepEnv
	t.Cleanup(func() { localStepEnv = old })
	localStepEnv = map[string]map[string]string{
		".github/workflows/ci.yaml#vet/Vet for darwin": {"GOFLAGS": "-p=1", "GOMEMLIMIT": "3GiB"},
	}
	co := runCheckout(t, job)
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Vet for darwin", "Vet for linux"} {
		if r := result(t, res, name); r.Status != run.StepPassed {
			t.Errorf("%s is %s", name, r.Status)
		}
	}
}

// A step the table names keeps its setting under a job of another id in the same file, as a
// recorded tree's job before its rename (envoy-infra-go, now envoy-infra-build): the step is the
// same file's step of the same name, and a name two jobs of the file share takes none.
func TestALocalStepEnvironmentFollowsTheStepAcrossAJobRename(t *testing.T) {
	job := "  old-vet:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Vet for darwin\n        run: test \"$GOMEMLIMIT\" = 3GiB\n"
	old := localStepEnv
	t.Cleanup(func() { localStepEnv = old })
	localStepEnv = map[string]map[string]string{
		".github/workflows/ci.yaml#vet/Vet for darwin": {"GOFLAGS": "-p=1", "GOMEMLIMIT": "3GiB"},
	}
	co := runCheckout(t, job)
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if r := result(t, res, "Vet for darwin"); r.Status != run.StepPassed {
		t.Fatalf("the step under the renamed job is %s: %s", r.Status, r.Reason)
	}
	// A recorded tree whose job was still inline in another file (ci.yaml, before the job's own
	// file) takes it by the step's name alone.
	if got := stepEnv(&run.Step{File: ".github/workflows/ci-job-vet.yaml", Job: "vet", Name: "Vet for darwin"}, nil); got["GOMEMLIMIT"] != "3GiB" {
		t.Fatalf("the step in another file gives %v", got)
	}
	// Two entries of one name: a step under a third job takes neither.
	localStepEnv[".github/workflows/ci.yaml#other/Vet for darwin"] = map[string]string{"GOMEMLIMIT": "1GiB"}
	if got := stepEnv(&run.Step{File: ".github/workflows/ci.yaml", Job: "old-vet", Name: "Vet for darwin"}, nil); len(got) != 0 {
		t.Fatalf("a name two entries share gives %v", got)
	}
}

// A step the local memory table names holds the machine: no other step runs beside it, since two
// such steps of a few GiB each pass a default pod's memory together.
func TestALocalStepOfTheTableRunsAlone(t *testing.T) {
	job := "  vet:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Vet for darwin\n        run: sleep 1\n  other:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Other one\n        run: sleep 0.4\n      # prepush: check\n      - name: Other two\n        run: sleep 0.4\n"
	old := localStepEnv
	t.Cleanup(func() { localStepEnv = old })
	localStepEnv = map[string]map[string]string{
		".github/workflows/ci.yaml#vet/Vet for darwin": {"GOFLAGS": "-p=1", "GOMEMLIMIT": "3GiB"},
	}
	co := runCheckout(t, job)
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	vet := result(t, res, "Vet for darwin")
	for _, name := range []string{"Other one", "Other two"} {
		r := result(t, res, name)
		if r.Started.Before(vet.Finished) && vet.Started.Before(r.Finished) {
			t.Errorf("%s ran beside the table's step", name)
		}
	}
}

// Each step the local memory table names is a step of this repository's CI, so a renamed step
// cannot leave its entry pointing at nothing.
func TestTheLocalStepTableNamesRealSteps(t *testing.T) {
	plan, err := Load(context.Background(), repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for key := range localStepEnv {
		found := false
		for _, s := range plan.Steps {
			if s.File+"#"+s.Job+"/"+s.Name == key {
				found = true
			}
		}
		if !found {
			t.Errorf("localStepEnv names %q, which no step of the repository's CI is", key)
		}
	}
}

// A router job may run the paths filter in more than one step, as ci.yaml's changes job did before
// its filters were generated (filter, filter2, filter3): each step's verdicts route the outputs
// that read it.
func TestARouterWithTwoFilterStepsRoutesBoth(t *testing.T) {
	workflow := `name: CI
on:
  pull_request:
jobs:
  changes:
    runs-on: x
    outputs:
      fast: ${{ steps.filter.outputs.fast }}
      other: ${{ steps.filter2.outputs.other }}
    steps:
      # prepush: prepare
      - id: filter
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          filters: a.yaml
      # prepush: prepare
      - id: filter2
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          filters: b.yaml
  a:
    needs: changes
    if: needs.changes.outputs.fast == 'true'
    runs-on: x
    steps:
      # prepush: check
      - name: Check a
        run: echo a
  b:
    needs: changes
    if: needs.changes.outputs.other == 'true'
    runs-on: x
    steps:
      # prepush: check
      - name: Check b
        run: echo b
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "other": "true"}, nil, 2)
	for _, name := range []string{"Check a", "Check b"} {
		if r := result(t, res, name); r.Status != run.StepPassed {
			t.Errorf("%s is %+v", name, r)
		}
	}
	if res.Filters.Verdicts["fast"] != "true" || res.Filters.Verdicts["other"] != "true" {
		t.Errorf("the verdicts are %v, want both steps'", res.Filters.Verdicts)
	}
}

// The default slots are the CPUs, at most eight, and no more than the machine's memory holds at
// slotMemory a step: a default issue pod (2 CPU, 8Gi) runs one step at a time, since two Go steps
// of a few GiB side by side OOMKilled it, and a machine with no known memory takes the CPUs.
func TestDefaultJobsFitTheMemory(t *testing.T) {
	const gib = int64(1) << 30
	for _, tc := range []struct {
		cpus int
		mem  int64
		want int
	}{
		{2, 8 * gib, 1},
		{4, 16 * gib, 2},
		{4, 32 * gib, 4},
		{288, 2196 * gib, 8},
		{2, 2 * gib, 1},
		{4, 0, 4},
	} {
		if got := defaultJobs(tc.cpus, tc.mem); got != tc.want {
			t.Errorf("defaultJobs(%d CPUs, %d GiB) = %d, want %d", tc.cpus, tc.mem/gib, got, tc.want)
		}
	}
}
