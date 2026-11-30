package prepush

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// A select-only run runs the router and decides every other step without running it: a step
// its conditions select is selected, one they do not is not applicable, and one whose condition
// reads a step's outputs that no run produced is incomplete.
func TestSelectOnlyDecidesWithoutRunning(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	job := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    outputs:
      x: ${{ steps.first.outputs.x }}
    steps:
      # prepush: check
      - id: first
        name: Selected
        if: needs.changes.outputs.fast == 'true'
        run: touch ` + marker + ` && echo "x=1" >> "$GITHUB_OUTPUT"
      # prepush: check
      - name: Not selected
        if: needs.changes.outputs.slow == 'true'
        run: touch ` + marker + `
      # prepush: check
      - name: Reads a step output
        if: steps.first.outputs.x == '1'
        run: touch ` + marker + `
  after:
    needs: [changes, lint]
    runs-on: x
    steps:
      # prepush: check
      - name: Reads a job output
        if: needs.lint.outputs.x == '1'
        run: touch ` + marker + `
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
		o.SelectOnly = true
	})
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a select-only run ran a step outside the router")
	}
	for name, want := range map[string]string{"Selected": run.StepSelected, "Not selected": run.StepNotApplicable, "Reads a step output": run.StepIncomplete, "Reads a job output": run.StepIncomplete} {
		if r := result(t, res, name); r.Status != want {
			t.Errorf("%s is %+v, want %s", name, r, want)
		}
	}
}

// The CI record of the fixture below: the pull request's run ran the caller's checks the router
// selected, and skipped the one it did not.
const controlWorkflow = `name: CI
on:
  pull_request:
    types: [opened, synchronize]
jobs:
  changes:
    runs-on: x
    outputs:
      fast: ${{ steps.filter.outputs.fast }}
      matched: ${{ steps.filter.outputs.changes }}
    steps:
      # prepush: prepare
      - id: filter
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          filters: filters.yaml
  test:
    needs: changes
    uses: ./.github/workflows/test.yaml
    with:
      matched-filters: ${{ needs.changes.outputs.matched }}
`

const controlCalled = `on:
  workflow_call:
    inputs:
      matched-filters:
        type: string
        default: '[]'
jobs:
  test:
    runs-on: x
    steps:
      # prepush: check
      - name: Fast check
        if: contains(fromJSON(inputs.matched-filters), 'fast')
        run: echo fast
      # prepush: check
      - name: Docs check
        if: contains(fromJSON(inputs.matched-filters), 'docs')
        run: echo docs
`

func controlRecord() []CIJob {
	return []CIJob{
		ciJob("changes", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Run dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d", Conclusion: "success"}),
		ciJob("test / test", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Fast check", Conclusion: "success"}, CIStep{Number: 3, Name: "Docs check", Conclusion: "skipped"}),
	}
}

// The post-selector controls: the comparison of a select-only run with CI's record agrees, and
// fails once a reusable workflow's input is dropped from its call or one condition is flipped.
func TestPostSelectorControlsFailTheComparison(t *testing.T) {
	co := newCheckout(t, map[string]string{".github/workflows/ci.yaml": controlWorkflow, ".github/workflows/test.yaml": controlCalled, "a.txt": "a\n"})
	testgit.Commit(t, co.caller, map[string]string{"b.txt": "b\n"}, nil, "the change")
	compare := func(mutate func(*run.CIPlan) error) []string {
		t.Helper()
		opts := runOptions(t, co, "")
		opts.SelectOnly, opts.mutate = true, mutate
		var stdout, stderr bytes.Buffer
		res, err := Run(context.Background(), opts, &stdout, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		return CompareParity(res, controlRecord(), nil)
	}
	if got := compare(nil); len(got) != 0 {
		t.Fatalf("the unchanged definitions disagree with CI's record: %v", got)
	}
	dropped := compare(func(p *run.CIPlan) error {
		return DropCallInput(p, ".github/workflows/ci.yaml", "test", "matched-filters")
	})
	if !strings.Contains(strings.Join(dropped, "\n"), "Fast check") {
		t.Fatalf("with matched-filters dropped the comparison is %v, want a disagreement on Fast check", dropped)
	}
	flipped := compare(func(p *run.CIPlan) error {
		return FlipCondition(p, ".github/workflows/test.yaml#test/#1")
	})
	if !strings.Contains(strings.Join(flipped, "\n"), "Docs check") {
		t.Fatalf("with Docs check's condition flipped the comparison is %v, want a disagreement on it", flipped)
	}
}
