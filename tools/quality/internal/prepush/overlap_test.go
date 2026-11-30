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
