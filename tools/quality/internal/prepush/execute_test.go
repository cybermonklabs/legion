package prepush

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// The router of the fixtures below: a changes job whose paths filter is a stand-in that answers
// with the verdicts a test gives it, and whose `slow` output is held back on a pull request
// without its lane label, as ci.yaml's slow suites are.
const routerWorkflow = `name: CI
on:
  pull_request:
    types: [opened, synchronize]
jobs:
  changes:
    runs-on: x
    outputs:
      fast: ${{ steps.filter.outputs.fast }}
      slow: ${{ (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:slow')) && steps.filter.outputs.slow || 'false' }}
      matched: ${{ steps.filter.outputs.changes }}
    steps:
      # prepush: prepare
      - id: filter
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          filters: filters.yaml
`

// fixture is a workspace of CI definitions, loaded.
func fixture(t *testing.T, files map[string]string) (string, run.CIPlan) {
	t.Helper()
	root := tree(t, files)
	plan, err := Load(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	return root, plan
}

// execute runs plan over a pull request with labels, the stand-in filter answering verdicts.
func execute(t *testing.T, root string, plan run.CIPlan, verdicts map[string]string, labels []string, jobs int) run.CIResult {
	t.Helper()
	return executeAs(t, root, plan, verdicts, labels, jobs, nil)
}

// executeWith is execute with no label and two slots, its options and contexts changed by mod.
func executeWith(t *testing.T, root string, plan run.CIPlan, verdicts map[string]string, mod func(*run.ExecOptions, *run.Contexts)) run.CIResult {
	t.Helper()
	return executeAs(t, root, plan, verdicts, nil, 2, mod)
}

func executeAs(t *testing.T, root string, plan run.CIPlan, verdicts map[string]string, labels []string, jobs int, mod func(*run.ExecOptions, *run.Contexts)) run.CIResult {
	t.Helper()
	var labelList []any
	for _, l := range labels {
		labelList = append(labelList, map[string]any{"name": l})
	}
	var matched []string
	for k, v := range verdicts {
		if v == "true" {
			matched = append(matched, k)
		}
	}
	slices.Sort(matched)
	sel := run.CISelection{
		Event: "pull_request", Action: "synchronize", TargetRef: "main", Labels: labels,
		Contexts: run.Contexts{
			Github: map[string]any{
				"event_name": "pull_request", "sha": "c", "ref": "refs/pull/0/merge", "repository": "acme/repo", "run_attempt": "1",
				"event": map[string]any{"action": "synchronize", "pull_request": map[string]any{
					"number": 0.0, "draft": false, "labels": labelList,
					"head": map[string]any{"sha": "h", "ref": "feat"}, "base": map[string]any{"sha": "t", "ref": "main"},
				}},
			},
			Absent:   map[string]bool{"github.event.merge_group": true},
			VarsRead: true,
			Runner:   map[string]any{"os": "Linux", "arch": "X64"},
		},
	}
	out := t.TempDir()
	opts := run.ExecOptions{
		Workspace: root, Home: t.TempDir(), Out: out, Jobs: jobs,
		BasePath: filepath.SplitList(os.Getenv("PATH")),
		Actions: map[string]run.LocalAction{
			"dorny/paths-filter": func(context.Context, run.ActionCall) (run.ActionEffect, error) {
				outs := map[string]string{"changes": `["` + strings.Join(matched, `","`) + `"]`}
				for k, v := range verdicts {
					outs[k] = v
				}
				return run.ActionEffect{Outputs: outs}, nil
			},
		},
	}
	if mod != nil {
		mod(&opts, &sel.Contexts)
	}
	res, err := run.ExecuteCI(context.Background(), plan, sel, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// result is the result of the step named name, or a failed test.
func result(t *testing.T, res run.CIResult, name string) run.StepResult {
	t.Helper()
	for _, r := range res.Steps {
		if r.Name == name || strings.HasSuffix(r.Name, "/"+name) {
			return r
		}
	}
	t.Fatalf("no result for %q; results: %+v", name, res.Steps)
	return run.StepResult{}
}

const calledWorkflow = `on:
  workflow_call:
    inputs:
      mode:
        type: string
        required: true
      result:
        type: string
        required: true
      depth:
        type: string
        default: '2'
jobs:
  inner:
    runs-on: x
    steps:
      # prepush: check
      - id: echo
        name: Echo inputs
        run: |
          echo "mode=${{ inputs.mode }} result=${{ inputs.result }} depth=${{ inputs.depth }}"
          echo "seen=${{ inputs.depth }}" >> "$GITHUB_OUTPUT"
      # prepush: check
      - name: Read the step output
        if: steps.echo.outputs.seen == '2'
        run: echo read
`

func TestReusableWorkflowInputsAndScopeOutputs(t *testing.T) {
	call := routerWorkflow + `  fast:
    needs: changes
    if: needs.changes.outputs.fast == 'true'
    uses: ./.github/workflows/called.yaml
    with:
      mode: ${{ needs.changes.outputs.matched }}
      result: ${{ needs.changes.result }}
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": call, ".github/workflows/called.yaml": calledWorkflow})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	echo := result(t, res, "Echo inputs")
	if echo.Status != run.StepPassed || !strings.Contains(echo.Command, `mode=["fast"] result=success depth=2`) {
		t.Fatalf("the reusable workflow's step is %+v", echo)
	}
	if echo.Job != "fast / inner" {
		t.Fatalf("the step's job is %q, want fast / inner", echo.Job)
	}
	if r := result(t, res, "Read the step output"); r.Status != run.StepPassed {
		t.Fatalf("the step gated on a step output is %+v", r)
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	// Control: a call that drops a required input is refused, never run with an empty one.
	dropped := strings.Replace(call, "      result: ${{ needs.changes.result }}\n", "", 1)
	root, plan = fixture(t, map[string]string{".github/workflows/ci.yaml": dropped, ".github/workflows/called.yaml": calledWorkflow})
	res = execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Echo inputs"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "result") {
		t.Fatalf("with its required input dropped the step is %+v", r)
	}
	if res.Verdict != run.StepIncomplete {
		t.Fatalf("verdict %s, want incomplete", res.Verdict)
	}
}

const slowJob = `  slow:
    needs: changes
    if: needs.changes.outputs.slow == 'true'
    runs-on: x
    steps:
      # prepush: check
      - name: Slow check
        run: echo slow
      # prepush: out-of-scope: behavior
      - name: Slow suite
        run: exit 1
`

func TestLaneRewriteOnlyExpandsMarkedChecks(t *testing.T) {
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": routerWorkflow + slowJob})
	// No lane label: CI holds the suite back, and the rewrite runs its check alone.
	res := execute(t, root, plan, map[string]string{"fast": "false", "slow": "true"}, nil, 2)
	check := result(t, res, "Slow check")
	if check.Status != run.StepPassed || check.SelectedBy != "lane" {
		t.Fatalf("the held-back job's check is %+v, want passed and selected by the lane rewrite", check)
	}
	for _, r := range res.Steps {
		if r.Name == "Slow suite" {
			t.Fatalf("the out-of-scope suite has a result: %+v", r)
		}
	}
	if res.Filters.Rewritten["slow"] != "true" || res.Filters.Changes["slow"] != "false" {
		t.Fatalf("filters %+v, want slow rewritten from false to true", res.Filters)
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	// With its lane label CI selects the job itself.
	res = execute(t, root, plan, map[string]string{"fast": "false", "slow": "true"}, []string{"lane:slow"}, 2)
	if r := result(t, res, "Slow check"); r.SelectedBy != "ci" {
		t.Fatalf("with lane:slow the check is selected by %q, want ci", r.SelectedBy)
	}
	// A filter the paths filter did not compute is no false: the rewrite is refused.
	res = execute(t, root, plan, map[string]string{"fast": "false"}, nil, 2)
	if res.Verdict != run.StepIncomplete || !slices.ContainsFunc(res.Reasons, func(r string) bool { return strings.Contains(r, "names no generated filter slow") }) {
		t.Fatalf("verdict %s, reasons %v; want incomplete, naming the missing filter", res.Verdict, res.Reasons)
	}
	// A job no filter selects is not run, and its check is not applicable.
	res = execute(t, root, plan, map[string]string{"fast": "false", "slow": "false"}, nil, 2)
	if r := result(t, res, "Slow check"); r.Status != run.StepNotApplicable {
		t.Fatalf("an unselected job's check is %+v", r)
	}
}

func TestIndependentStepsOverlapAfterPreparation(t *testing.T) {
	stamp := `date +%s%N > "$RUNNER_TEMP/$1"`
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: prepare
      - name: Prepare
        run: sleep 0.3; touch prepared; date +%s%N > "$RUNNER_TEMP/prepared"
      # prepush: check
      - name: One
        run: test -f prepared; date +%s%N > "$RUNNER_TEMP/one.start"; sleep 1; date +%s%N > "$RUNNER_TEMP/one.end"
      # prepush: check
      - name: Two
        run: test -f prepared; date +%s%N > "$RUNNER_TEMP/two.start"; sleep 1; date +%s%N > "$RUNNER_TEMP/two.end"
`
	_ = stamp
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 4)
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	one, two, prep := result(t, res, "One"), result(t, res, "Two"), result(t, res, "Prepare")
	if !one.Started.Before(two.Finished) || !two.Started.Before(one.Finished) {
		t.Fatalf("the two checks did not overlap: one %v-%v two %v-%v", one.Started, one.Finished, two.Started, two.Finished)
	}
	if one.Started.Before(prep.Finished) || two.Started.Before(prep.Finished) {
		t.Fatalf("a check started before its preparation ended: prepare ended %v, one %v, two %v", prep.Finished, one.Started, two.Started)
	}
	// With one slot they run one after the other.
	res = execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 1)
	one, two = result(t, res, "One"), result(t, res, "Two")
	if one.Started.Before(two.Finished) && two.Started.Before(one.Finished) {
		t.Fatal("with one slot the checks overlapped")
	}
}

func TestFailedPreparationBlocksDependents(t *testing.T) {
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: prepare
      - name: Install
        run: exit 4
      # prepush: check
      - name: Needs the install
        run: echo ran
      # prepush: check
      - name: Runs whatever came before
        if: ${{ !cancelled() }}
        run: echo ran
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Install"); r.Status != run.StepFailed {
		t.Fatalf("the preparation is %+v", r)
	}
	if r := result(t, res, "Needs the install"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "preparation before it failed") {
		t.Fatalf("the blocked check is %+v, want incomplete", r)
	}
	if r := result(t, res, "Runs whatever came before"); r.Status != run.StepPassed {
		t.Fatalf("the !cancelled() check is %+v, want passed", r)
	}
	if res.Verdict == run.StepPassed {
		t.Fatal("a failed preparation passed")
	}
}

func TestBackgroundFailureAndMissingCompletionCannotPass(t *testing.T) {
	start := `      # prepush: check
      - name: Start a harness
        run: (sleep 1; echo 3 > "$RUNNER_TEMP/status") &
`
	completion := `      # prepush: completion
      - name: Judge the harness
        run: |
          for _ in $(seq 1 50); do [ -f "$RUNNER_TEMP/status" ] && break; sleep 0.1; done
          exit "$(cat "$RUNNER_TEMP/status")"
`
	job := routerWorkflow + "  test:\n    needs: changes\n    runs-on: x\n    steps:\n" + start
	// The background work fails after its step passed: only the completion sees it.
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job + completion})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Judge the harness"); r.Status != run.StepFailed {
		t.Fatalf("the completion is %+v, want failed", r)
	}
	if res.Verdict != run.StepFailed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	// Without a completion, work still running at the job's end (past the grace a joined
	// process has to exit) is incomplete, never passed.
	root, plan = fixture(t, map[string]string{".github/workflows/ci.yaml": strings.Replace(job, "sleep 1;", "sleep 30;", 1)})
	res = execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Start a harness"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "still ran") {
		t.Fatalf("the step that left work running is %+v, want incomplete", r)
	}
	// A harness started through the pool with no completion after it is refused by the census.
	pool := routerWorkflow + "  test:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Start\n        run: .github/scripts/harness-pool.sh start x bash x.sh\n"
	mustHave(t, problems(t, tree(t, map[string]string{".github/workflows/ci.yaml": pool})), "starts a harness, and no completion step after it in job test joins the pool")
}

func TestReportOnlyAdvisoryAndJobSeverityPreserved(t *testing.T) {
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Report only
        continue-on-error: true
        run: echo finding; exit 1
      # prepush: check
      - name: Fatal rule
        run: exit ${{ needs.changes.outputs.fast == 'true' && '1' || '0' }}
  advisory:
    needs: changes
    runs-on: x
    continue-on-error: true
    steps:
      # prepush: check
      - name: Advisory job's warning
        run: exit 1
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	// The fatal rule holds: a planted failure fails the run.
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 2)
	if r := result(t, res, "Report only"); r.Status != run.StepFailed || !r.Advisory {
		t.Fatalf("the report-only finding is %+v, want failed and advisory", r)
	}
	if r := result(t, res, "Advisory job's warning"); r.Status != run.StepFailed || !r.Advisory {
		t.Fatalf("the advisory job's warning is %+v, want failed and advisory", r)
	}
	if r := result(t, res, "Fatal rule"); r.Status != run.StepFailed || r.Advisory {
		t.Fatalf("the fatal rule is %+v, want failed and fatal", r)
	}
	if res.Verdict != run.StepFailed {
		t.Fatalf("verdict %s, want failed", res.Verdict)
	}
	// Repaired: the warnings stay findings and do not fail the run.
	res = execute(t, root, plan, map[string]string{"fast": "false", "slow": "false"}, nil, 2)
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s with only advisory findings: %v", res.Verdict, res.Reasons)
	}
	_ = strconv.Itoa
	_ = time.Second
}
