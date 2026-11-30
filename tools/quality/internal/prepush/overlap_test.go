package prepush

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// A job whose condition holds whatever the router decides (`!cancelled()`, as ci.yaml's lint and
// text jobs) starts while the router still computes the filters; a step of it that reads what the
// router decides waits for it, and a job whose condition reads the filters waits too.
func TestAlwaysRunWorkOverlapsSelection(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", "    steps:\n      # prepush: prepare\n      - name: Generate the filters\n        run: sleep 2\n", 1) + `  lint:
    needs: changes
    if: ${{ !cancelled() }}
    uses: ./.github/workflows/lint.yaml
    with:
      changes-result: ${{ needs.changes.result }}
      fast: ${{ needs.changes.outputs.fast }}
  gated:
    needs: changes
    if: needs.changes.outputs.fast == 'true'
    runs-on: x
    steps:
      # prepush: check
      - name: Gated check
        run: echo gated
`
	lint := `on:
  workflow_call:
    inputs:
      changes-result:
        type: string
        required: true
      fast:
        type: string
        required: true
jobs:
  lint:
    runs-on: x
    steps:
      # prepush: check
      - name: Always-run check
        run: echo always
      # prepush: check
      - name: Reads the router
        if: inputs.changes-result != 'success' || inputs.fast == 'true'
        run: echo "result=${{ inputs.changes-result }} fast=${{ inputs.fast }}"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/lint.yaml": lint})
	res := execute(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil, 4)
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	generate := result(t, res, "Generate the filters")
	always, reads, gated := result(t, res, "Always-run check"), result(t, res, "Reads the router"), result(t, res, "Gated check")
	if !always.Started.Before(generate.Finished) {
		t.Fatalf("the always-run check started at %v, after the router's generation ended at %v", always.Started, generate.Finished)
	}
	if reads.Started.Before(generate.Finished) || !strings.Contains(reads.Command, "result=success fast=true") {
		t.Fatalf("the step that reads the router is %+v; it must wait for the router (ended %v) and read its result", reads, generate.Finished)
	}
	if gated.Started.Before(generate.Finished) {
		t.Fatalf("the job gated on a filter started at %v, before the router ended at %v", gated.Started, generate.Finished)
	}
}

// A job that starts beside the router waits for the jobs it needs before it downloads an
// artifact, as it would wait to read their outputs: on CI the artifact is uploaded before the
// job starts at all.
func TestEarlyJobDownloadWaitsForItsNeeds(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", `    steps:
      # prepush: prepare
      - name: Generate the filters
        run: sleep 1 && echo computed > "$RUNNER_TEMP/filters.yaml"
      # prepush: prepare
      - uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02
        with:
          name: ci-filters
          path: ${{ runner.temp }}/filters.yaml
          if-no-files-found: error
`, 1) + `  lint:
    needs: changes
    if: ${{ !cancelled() }}
    runs-on: x
    steps:
      # prepush: prepare
      - name: Fetch the filters
        uses: actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c
        with:
          name: ci-filters
          path: ${{ runner.temp }}/ci-filters
      # prepush: check
      - name: Reads the filters
        run: grep -q computed "$RUNNER_TEMP/ci-filters/filters.yaml"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
		for name, act := range LocalActions(failingTools{}, root, &Artifacts{Dir: t.TempDir()}) {
			if _, ok := o.Actions[name]; !ok {
				o.Actions[name] = act
			}
		}
	})
	if r := result(t, res, "Reads the filters"); r.Status != run.StepPassed {
		t.Fatalf("the early job's check is %+v, want passed on the artifact the router uploaded", r)
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
}

// The same holds for a job of a reusable workflow whose call needs the router, as ci.yaml's lint
// job calls ci-job-lint.yaml: the called job needs nothing of its own, its call does.
func TestEarlyCalledJobDownloadWaitsForItsCallsNeeds(t *testing.T) {
	workflow := strings.Replace(routerWorkflow, "    steps:\n", `    steps:
      # prepush: prepare
      - name: Generate the filters
        run: sleep 1 && echo computed > "$RUNNER_TEMP/filters.yaml"
      # prepush: prepare
      - uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02
        with:
          name: ci-filters
          path: ${{ runner.temp }}/filters.yaml
          if-no-files-found: error
`, 1) + `  lint:
    needs: changes
    if: ${{ !cancelled() }}
    uses: ./.github/workflows/lint.yaml
`
	lint := `on:
  workflow_call:
jobs:
  lint:
    runs-on: x
    steps:
      # prepush: prepare
      - name: Fetch the filters
        uses: actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c
        with:
          name: ci-filters
          path: ${{ runner.temp }}/ci-filters
      # prepush: check
      - name: Reads the filters
        run: grep -q computed "$RUNNER_TEMP/ci-filters/filters.yaml"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/lint.yaml": lint})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
		for name, act := range LocalActions(failingTools{}, root, &Artifacts{Dir: t.TempDir()}) {
			if _, ok := o.Actions[name]; !ok {
				o.Actions[name] = act
			}
		}
	})
	if r := result(t, res, "Reads the filters"); r.Status != run.StepPassed {
		t.Fatalf("the called job's check is %+v, want passed on the artifact the router uploaded", r)
	}
}
