package prepush

//ci:reads .github/workflows/** TestInventoryClassifiesEveryWorkflowAndCompositeStep reads every workflow under ../../../..
//ci:reads .github/actions/** TestInventoryClassifiesEveryWorkflowAndCompositeStep reads every local action under ../../../..
//ci:reads .github/actions/** TestCompositeInputsOutputsAndConditionsExpand reads the architecture and spec actions under ../../../..
//ci:reads .github/workflows/** TestCompositeInputsOutputsAndConditionsExpand reads their call sites under ../../../..
//ci:reads .github/workflows/** TestTriggersAreRead reads every workflow's on: under ../../../..

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// repoRoot is the repository this package's tests run in: four directories up.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".github", "workflows", "ci.yaml")); err != nil {
		t.Fatalf("the repository root %s holds no .github/workflows/ci.yaml: %v", root, err)
	}
	return root
}

// tree writes files (repository-relative slash paths to their contents) into a new directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// problems is the inventory's refusals of a Load that must fail, each a line.
func problems(t *testing.T, root string) []string {
	t.Helper()
	_, err := Load(context.Background(), root)
	var inv *InventoryError
	if !errors.As(err, &inv) {
		t.Fatalf("Load = %v, want an *InventoryError", err)
	}
	return inv.Problems
}

func mustHave(t *testing.T, got []string, want string) {
	t.Helper()
	for _, p := range got {
		if strings.Contains(p, want) {
			return
		}
	}
	t.Fatalf("no problem holds %q; problems:\n%s", want, strings.Join(got, "\n"))
}

const prWorkflow = `name: CI
on:
  pull_request:
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      # prepush: out-of-scope: transport
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
      # prepush: check
      - name: Check one
        run: echo one
`

func TestInventoryClassifiesEveryWorkflowAndCompositeStep(t *testing.T) {
	t.Run("the repository's every reachable step has one class", func(t *testing.T) {
		plan, err := Load(context.Background(), repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Steps) == 0 {
			t.Fatal("the inventory holds no step")
		}
		// The pull_request_target workflows, which GitHub runs from the target's definitions, carry
		// markers too: private-names.yaml, which holds the deployment's list, among them.
		target, err := LoadTarget(context.Background(), repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(target.Steps, func(s *run.Step) bool {
			return s.File == ".github/workflows/private-names.yaml" && s.Marker.Class == run.ClassCheck && strings.HasPrefix(s.Name, "Check no file of the head names")
		}) {
			t.Fatal("private-names.yaml's check of the head is no check of the target inventory")
		}
		// The checks the first plan review found missing, each by its workflow, job and name, and
		// the class each must have.
		for _, want := range []struct{ file, job, name string }{
			{".github/workflows/ci-job-conflicts-script.yaml", "conflicts-script", "Lint the conflict measurement script"},
			{".github/workflows/ci-job-conflicts-script.yaml", "conflicts-script", "Typecheck the conflict measurement script"},
			{".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build", "Check Go formatting"},
			{".github/workflows/ci-job-envoy-infra-go.yaml", "envoy-infra-build", "Check Go formatting"},
			{".github/workflows/ci-job-pi-legion.yaml", "pi-legion-build", "Check the skills against their guard"},
			{".github/workflows/ci-job-test.yaml", "tooling-checks", "Check every changelog fragment renders"},
			{".github/workflows/ci-job-lint.yaml", "lint", "Check the legion release's version paths cover every package the binary links"},
			{".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build", "Read the note count the action hands to the job"},
			{".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build", "Read the statement count the spec-file action hands to the job"},
			{".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build", "Test the architecture-note and spec-file rules and their commands"},
			{".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build", "Check that no CI file of this repository compares the spec files"},
			{".github/actions/architecture-check/action.yml", "", "Check the architecture notes"},
			{".github/actions/spec-check/action.yml", "", "Check the spec files"},
			{".github/workflows/ci-job-test.yaml", "test", "Test the architecture-check action's go-path mode"},
			{".github/workflows/ci-job-test.yaml", "test", "Test changelog fragment warnings"},
			{".github/workflows/ci-job-lint.yaml", "lint", "Check every tracked path has a quality class"},
			{".github/workflows/ci-job-lint.yaml", "lint", "Check every shell file the change adds or edits with ShellCheck at error severity"},
			{".github/workflows/ci-job-text-checks.yaml", "text-checks", "Test the tools module"},
			{".github/workflows/ci.yaml", "changelog-fragments", "Warn about added changelog fragments"},
		} {
			step := findStep(plan.Steps, want.file, want.job, want.name)
			if step == nil {
				t.Errorf("the inventory holds no step %q of %s %s", want.name, want.file, want.job)
				continue
			}
			if step.Marker.Class != run.ClassCheck {
				t.Errorf("%s: %q is %s, want check", step.Identity, want.name, step.Marker)
			}
		}
		// The quality report's build and the report itself prepare and judge the report-only check.
		for _, want := range []struct {
			name  string
			class run.Class
		}{{"Build the quality report", run.ClassPrepare}, {"Report each tool's findings on the base and the head", run.ClassCheck}} {
			step := findStep(plan.Steps, ".github/workflows/ci-job-lint.yaml", "lint", want.name)
			if step == nil || step.Marker.Class != want.class {
				t.Errorf("lint's %q is %v, want %s", want.name, step, want.class)
			}
		}
		// Each harness wait joins what the steps before it started.
		if step := findStep(plan.Steps, ".github/workflows/ci-job-test.yaml", "test", "Wait for the script harnesses and judge them"); step == nil || step.Marker.Class != run.ClassCompletion {
			t.Errorf("the test job's harness wait is %v, want completion", step)
		}
		// Identities are unique, and every step names its file and line.
		seen := map[string]bool{}
		for _, s := range plan.Steps {
			if seen[s.Identity] {
				t.Errorf("identity %s is in the inventory twice", s.Identity)
			}
			seen[s.Identity] = true
			if s.File == "" || s.Line == 0 {
				t.Errorf("%s names no file and line", s.Identity)
			}
		}
	})

	t.Run("an unmarked step is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/ci.yaml": strings.Replace(prWorkflow, "      # prepush: check\n", "", 1)})
		mustHave(t, problems(t, root), ".github/workflows/ci.yaml:10: step lint/Check one has no `# prepush:` marker")
		// The refusal names the marker's form and its classes, so a step added on a branch can
		// be marked from the message alone.
		mustHave(t, problems(t, root), "add `# prepush: check`, `# prepush: prepare`, `# prepush: completion` or `# prepush: out-of-scope: <reason>` on the line right above its `- `")
	})

	t.Run("an out-of-scope step with no reason is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/ci.yaml": strings.Replace(prWorkflow, "out-of-scope: transport", "out-of-scope:", 1)})
		mustHave(t, problems(t, root), ".github/workflows/ci.yaml:8: step lint/#0 is out-of-scope with no reason")
	})

	t.Run("an unknown class is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/ci.yaml": strings.Replace(prWorkflow, "# prepush: check", "# prepush: lint", 1)})
		mustHave(t, problems(t, root), `.github/workflows/ci.yaml:10: step lint/Check one has the unknown class "lint"`)
	})

	t.Run("two steps of one identity are refused", func(t *testing.T) {
		dup := prWorkflow + "      # prepush: check\n      - id: same\n        run: echo a\n      # prepush: check\n      - id: same\n        run: echo b\n"
		root := tree(t, map[string]string{".github/workflows/ci.yaml": dup})
		mustHave(t, problems(t, root), "duplicate identity .github/workflows/ci.yaml#lint/same")
	})

	t.Run("an empty census is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/push.yaml": "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n"})
		mustHave(t, problems(t, root), "UNKNOWN: no workflow under .github/workflows runs on pull_request or merge_group")
	})

	t.Run("an unknown remote action is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/ci.yaml": prWorkflow + "      # prepush: prepare\n      - uses: example/tool@0123456789abcdef0123456789abcdef01234567\n"})
		mustHave(t, problems(t, root), "the remote action example/tool is in no class this command knows")
	})

	t.Run("a remote action marked check is refused", func(t *testing.T) {
		root := tree(t, map[string]string{".github/workflows/ci.yaml": prWorkflow + "      # prepush: check\n      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9\n"})
		mustHave(t, problems(t, root), "actions/cache/restore is transport, which only an out-of-scope marker can name")
	})

	t.Run("an unmarked step of a reachable local action is refused", func(t *testing.T) {
		root := tree(t, map[string]string{
			".github/workflows/ci.yaml":        prWorkflow + "      # prepush: check\n      - uses: ./.github/actions/local\n",
			".github/actions/local/action.yml": "name: local\nruns:\n  using: composite\n  steps:\n    - name: Child\n      shell: bash\n      run: echo child\n",
		})
		mustHave(t, problems(t, root), ".github/actions/local/action.yml:5: step Child has no `# prepush:` marker")
	})

	t.Run("a reusable workflow's unmarked step is refused", func(t *testing.T) {
		root := tree(t, map[string]string{
			".github/workflows/ci.yaml":     prWorkflow + "  called:\n    uses: ./.github/workflows/called.yaml\n",
			".github/workflows/called.yaml": "on:\n  workflow_call:\njobs:\n  inner:\n    runs-on: x\n    steps:\n      - run: echo inner\n",
		})
		mustHave(t, problems(t, root), ".github/workflows/called.yaml:7: step inner/#0 has no `# prepush:` marker")
	})

	t.Run("an unreachable workflow is not read", func(t *testing.T) {
		root := tree(t, map[string]string{
			".github/workflows/ci.yaml":   prWorkflow,
			".github/workflows/push.yaml": "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n",
		})
		plan, err := Load(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range plan.Steps {
			if s.File == ".github/workflows/push.yaml" {
				t.Fatalf("push.yaml runs on no pull request, but its step %s is in the inventory", s.Identity)
			}
		}
		if len(plan.Steps) != 2 {
			t.Fatalf("the inventory holds %d steps, want the two of ci.yaml", len(plan.Steps))
		}
	})
}

// findStep is the inventory's step of file and job (empty for an action's own step) named name.
func findStep(steps []*run.Step, file, job, name string) *run.Step {
	i := slices.IndexFunc(steps, func(s *run.Step) bool {
		return s.File == file && s.Job == job && s.Name == name
	})
	if i < 0 {
		return nil
	}
	return steps[i]
}

func TestCompositeInputsOutputsAndConditionsExpand(t *testing.T) {
	t.Run("the repository's architecture and spec actions", func(t *testing.T) {
		plan, err := Load(context.Background(), repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		job := planJob(plan, ".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build")
		if job == nil {
			t.Fatal("the plan holds no envoy-go-build job")
		}
		for _, want := range []struct {
			action, input, output string
			child                 string
		}{
			{"./.github/actions/architecture-check", "go", "count", "Check the architecture notes"},
			{"./.github/actions/spec-check", "", "count", "Check the spec files"},
		} {
			call := slices.IndexFunc(job.Steps, func(s *run.Step) bool { return s.Uses == want.action })
			if call < 0 {
				t.Fatalf("envoy-go-build calls no %s", want.action)
			}
			step := job.Steps[call]
			if step.Action == nil {
				t.Fatalf("%s is not expanded", step.Identity)
			}
			if want.input != "" {
				if _, ok := step.Action.Inputs[want.input]; !ok {
					t.Errorf("%s declares no input %q", want.action, want.input)
				}
			}
			if v, ok := step.Action.Outputs[want.output]; !ok || !strings.Contains(v, "steps.") {
				t.Errorf("%s's output %q is %q, want a steps.<id>.outputs expression", want.action, want.output, v)
			}
			child := slices.IndexFunc(step.Action.Steps, func(s *run.Step) bool { return s.Name == want.child })
			if child < 0 {
				t.Fatalf("%s holds no child step %q", want.action, want.child)
			}
			c := step.Action.Steps[child]
			if c.Shell != "bash" || c.Run == "" {
				t.Errorf("%s's %q has shell %q and run %q, want bash and its script", want.action, want.child, c.Shell, c.Run)
			}
		}
		// The architecture action's input decides which child installs or reads Go: the call takes
		// the default, setup-go.
		arch := job.Steps[slices.IndexFunc(job.Steps, func(s *run.Step) bool { return s.Uses == "./.github/actions/architecture-check" })]
		if got := arch.Action.Inputs["go"].Default; got != "setup-go" {
			t.Errorf("the architecture action's go input defaults to %q, want setup-go", got)
		}
		for _, want := range []struct{ name, cond string }{
			{"Install the Go that packages/envoy/go.mod names", "inputs.go == 'setup-go'"},
			{"Check the Go on PATH is the release packages/envoy/go.mod names", "inputs.go == 'path'"},
		} {
			i := slices.IndexFunc(arch.Action.Steps, func(s *run.Step) bool { return s.Name == want.name })
			if i < 0 || arch.Action.Steps[i].If != want.cond {
				t.Errorf("the architecture action's %q has no condition %q", want.name, want.cond)
			}
		}
	})

	t.Run("a fixture composite keeps inputs, defaults, env, conditions and outputs", func(t *testing.T) {
		root := tree(t, map[string]string{
			".github/workflows/ci.yaml": prWorkflow + "      # prepush: check\n      - id: call\n        uses: ./.github/actions/local\n        with:\n          mode: fast\n",
			".github/actions/local/action.yml": `name: local
inputs:
  mode:
    description: how
    required: true
  depth:
    description: how deep
    default: '3'
outputs:
  total:
    description: what it counted
    value: ${{ steps.count.outputs.total }}
runs:
  using: composite
  steps:
    # prepush: check
    - id: count
      name: Count
      if: inputs.mode == 'fast'
      shell: bash
      env:
        DEPTH: ${{ inputs.depth }}
      working-directory: sub
      run: echo "total=$DEPTH" >> "$GITHUB_OUTPUT"
`,
		})
		plan, err := Load(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		var call *run.Step
		if i := slices.IndexFunc(plan.Steps, func(s *run.Step) bool { return s.ID == "call" }); i >= 0 {
			call = plan.Steps[i]
		}
		if call == nil || call.ID != "call" || call.Action == nil {
			t.Fatalf("the call site is %v, want the expanded step call", call)
		}
		a := call.Action
		if in := a.Inputs["mode"]; !in.Required {
			t.Errorf("input mode is %+v, want required", in)
		}
		if in := a.Inputs["depth"]; in.Default != "3" {
			t.Errorf("input depth is %+v, want default 3", in)
		}
		if a.Outputs["total"] != "${{ steps.count.outputs.total }}" {
			t.Errorf("output total is %q", a.Outputs["total"])
		}
		if call.With["mode"] != "fast" {
			t.Errorf("the call passes mode %q, want fast", call.With["mode"])
		}
		c := a.Steps[0]
		if c.ID != "count" || c.If != "inputs.mode == 'fast'" || c.Shell != "bash" || c.Env["DEPTH"] != "${{ inputs.depth }}" || c.WorkingDirectory != "sub" {
			t.Errorf("the child is %+v", c)
		}
		if c.Identity != ".github/actions/local/action.yml#count" {
			t.Errorf("the child's identity is %q", c.Identity)
		}
	})
}

// Each workflow's `on:` filters and a call's `secrets: inherit` are read as written.
func TestTriggersAreRead(t *testing.T) {
	plan, err := Load(context.Background(), repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	files := plan.Workflows[".github/workflows/workflow-files.yaml"]
	if files == nil || !slices.Equal(files.Triggers["pull_request"].Paths, []string{".github/workflows/**"}) {
		t.Fatalf("workflow-files.yaml's pull_request paths are %+v", files)
	}
	title := plan.Workflows[".github/workflows/pr-title.yaml"]
	if title == nil || !slices.Equal(title.Triggers["pull_request"].Types, []string{"edited"}) {
		t.Fatalf("pr-title.yaml's pull_request types are %+v", title)
	}
	ci := plan.Workflows[".github/workflows/ci.yaml"]
	if got := ci.Triggers["pull_request"].Types; !slices.Equal(got, []string{"opened", "reopened", "synchronize", "ready_for_review"}) {
		t.Fatalf("ci.yaml's pull_request types are %v", got)
	}
	root := tree(t, map[string]string{".github/workflows/ci.yaml": prWorkflow + "  called:\n    uses: ./.github/workflows/called.yaml\n    secrets: inherit\n",
		".github/workflows/called.yaml": "on:\n  workflow_call:\njobs:\n  inner:\n    runs-on: x\n    steps:\n      # prepush: check\n      - run: echo inner\n"})
	fixture, err := Load(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if j := planJob(fixture, ".github/workflows/ci.yaml", "called"); j == nil || !j.SecretsInherit {
		t.Fatalf("the call's secrets: inherit is not read: %+v", j)
	}
}

// A tree whose definitions predate the markers (a CI run's recorded tree) takes each step's class
// from a marked tree's same step, matched by file, job and name (or action, or script); a step
// no marked tree holds is out of scope and named.
func TestOverlayClassifiesAnUnmarkedTree(t *testing.T) {
	marked := tree(t, map[string]string{".github/workflows/ci.yaml": prWorkflow + "      # prepush: check\n      - run: echo unnamed\n"})
	strip := func(s string) string {
		var out []string
		for _, line := range strings.Split(s, "\n") {
			if !strings.Contains(line, "# prepush:") {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	bare := tree(t, map[string]string{".github/workflows/ci.yaml": strip(prWorkflow + "      - run: echo unnamed\n      - name: Added later\n        run: echo new\n")})
	overlay, err := Load(context.Background(), marked)
	if err != nil {
		t.Fatal(err)
	}
	var unclassified []string
	plan, err := overlayLoader(overlay, &unclassified)(context.Background(), bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		name  string
		class run.Class
	}{{"Check one", run.ClassCheck}, {"Added later", run.ClassOutOfScope}} {
		s := findStep(plan.Steps, ".github/workflows/ci.yaml", "lint", want.name)
		if s == nil || s.Marker.Class != want.class {
			t.Errorf("%s is %+v, want %s", want.name, s, want.class)
		}
	}
	unnamed := plan.Steps[2]
	if unnamed.Run == "" || unnamed.Marker.Class != run.ClassCheck {
		t.Errorf("the unnamed step is %+v, want check by its script", unnamed)
	}
	if !slices.Equal(unclassified, []string{".github/workflows/ci.yaml#lint/#3"}) {
		t.Fatalf("unclassified %v, want the step added later", unclassified)
	}
	// The parity driver counts each as a failed comparison, never as agreement.
	if got := unclassifiedFindings(unclassified); len(got) != 1 || !strings.HasPrefix(got[0], "UNKNOWN: .github/workflows/ci.yaml#lint/#3 matches no step of the marked definitions") {
		t.Fatalf("the unclassified step's findings are %v", got)
	}
}

// In a tree recorded before the markers, a tool setup no marked step matches is a preparation,
// as every tool setup is, not an unclassified step.
func TestOverlayMakesAnUnmatchedToolSetupAPreparation(t *testing.T) {
	marked := routerWorkflow + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n"
	bare := strings.ReplaceAll(routerWorkflow, "      # prepush: prepare\n", "") + "  vet:\n    needs: changes\n    runs-on: x\n    steps:\n      - uses: actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff\n      - name: Vet\n        run: go vet ./...\n"
	_, markedPlan := fixture(t, map[string]string{".github/workflows/ci.yaml": marked})
	dir := tree(t, map[string]string{".github/workflows/ci.yaml": bare})
	var unclassified []string
	plan, err := overlayLoader(markedPlan, &unclassified)(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var s *run.Step
	for _, st := range plan.Steps {
		if st.Job == "vet" && st.Uses != "" {
			s = st
		}
	}
	if s == nil || s.Marker.Class != run.ClassPrepare {
		t.Fatalf("the unmatched setup-go is %+v", s)
	}
	if slices.Contains(unclassified, s.Identity) {
		t.Fatalf("the unmatched setup-go is counted unclassified: %v", unclassified)
	}
}

// In a tree recorded before the markers, a transport step no marked step matches (an
// actions/cache step today's definitions no longer hold) is out of scope as transport, as every
// transport step is, not an unclassified step.
func TestOverlayMakesAnUnmatchedTransportOutOfScope(t *testing.T) {
	marked := routerWorkflow + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n"
	bare := strings.ReplaceAll(routerWorkflow, "      # prepush: prepare\n", "") + "  build:\n    needs: changes\n    runs-on: x\n    steps:\n      - name: Cache the previous build\n        uses: actions/cache@0400d5f644dc74513175e3cd8d07132dd4860809\n        with:\n          path: x\n          key: k\n"
	_, markedPlan := fixture(t, map[string]string{".github/workflows/ci.yaml": marked})
	dir := tree(t, map[string]string{".github/workflows/ci.yaml": bare})
	var unclassified []string
	plan, err := overlayLoader(markedPlan, &unclassified)(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s := findStep(plan.Steps, ".github/workflows/ci.yaml", "build", "Cache the previous build")
	if s == nil || s.Marker.Class != run.ClassOutOfScope || s.Marker.Reason != "transport" || slices.Contains(unclassified, s.Identity) {
		t.Fatalf("the unmatched cache step is %+v, unclassified %v", s, unclassified)
	}
}

// A step a later change moved to another file (ci.yaml's inline jobs became ci-job-*.yaml
// workflows) is matched by its job and its name, when one marked step alone has both.
func TestOverlayMatchesAMovedStepByItsJobAndName(t *testing.T) {
	marked := routerWorkflow + "  lint:\n    needs: changes\n    uses: ./.github/workflows/ci-job-lint.yaml\n"
	called := "on:\n  workflow_call:\njobs:\n  lint:\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Check the rule\n        run: echo new\n"
	_, markedPlan := fixture(t, map[string]string{".github/workflows/ci.yaml": marked, ".github/workflows/ci-job-lint.yaml": called})
	bare := strings.ReplaceAll(routerWorkflow, "      # prepush: prepare\n", "") + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      - name: Check the rule\n        run: echo old\n"
	dir := tree(t, map[string]string{".github/workflows/ci.yaml": bare})
	var unclassified []string
	plan, err := overlayLoader(markedPlan, &unclassified)(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s := findStep(plan.Steps, ".github/workflows/ci.yaml", "lint", "Check the rule")
	if s == nil || s.Marker.Class != run.ClassCheck || len(unclassified) != 0 {
		t.Fatalf("the moved step is %+v, unclassified %v", s, unclassified)
	}
}

// An unnamed step a later change moved to another file is matched by its job and what it runs
// (its uses:, else its script), when one marked step alone has both.
func TestOverlayMatchesAMovedUnnamedStepByWhatItRuns(t *testing.T) {
	marked := routerWorkflow + "  lint:\n    needs: changes\n    uses: ./.github/workflows/ci-job-lint.yaml\n"
	called := "on:\n  workflow_call:\njobs:\n  lint:\n    runs-on: x\n    steps:\n      # prepush: prepare\n      - run: bun install --frozen-lockfile\n      # prepush: check\n      - name: Lint\n        run: echo lint\n"
	_, markedPlan := fixture(t, map[string]string{".github/workflows/ci.yaml": marked, ".github/workflows/ci-job-lint.yaml": called})
	bare := strings.ReplaceAll(routerWorkflow, "      # prepush: prepare\n", "") + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      - run: bun install --frozen-lockfile\n"
	dir := tree(t, map[string]string{".github/workflows/ci.yaml": bare})
	var unclassified []string
	plan, err := overlayLoader(markedPlan, &unclassified)(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range plan.Steps {
		if st.Job == "lint" && st.Run == "bun install --frozen-lockfile" && st.Marker.Class != run.ClassPrepare {
			t.Fatalf("the moved install is %+v, unclassified %v", st, unclassified)
		}
	}
	if len(unclassified) != 0 {
		t.Fatalf("unclassified %v", unclassified)
	}
}

// A step no marked step matches takes the class the overlay census gives it by its census key;
// one the census does not hold stays unclassified.
func TestOverlayTakesAnUnmatchedStepsClassFromTheCensus(t *testing.T) {
	marked := routerWorkflow + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n"
	bare := strings.ReplaceAll(routerWorkflow, "      # prepush: prepare\n", "") + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      - name: Gone since\n        run: echo old\n      - name: Not in the census\n        run: echo other\n"
	_, markedPlan := fixture(t, map[string]string{".github/workflows/ci.yaml": marked})
	dir := tree(t, map[string]string{".github/workflows/ci.yaml": bare})
	gone := &run.Step{File: ".github/workflows/ci.yaml", Job: "lint", Run: "echo old"}
	census := map[string]run.Marker{censusKey(gone): {Class: run.ClassCheck}}
	var unclassified []string
	plan, err := overlayLoaderWith(markedPlan, census, &unclassified)(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if s := findStep(plan.Steps, ".github/workflows/ci.yaml", "lint", "Gone since"); s == nil || s.Marker.Class != run.ClassCheck {
		t.Fatalf("the census step is %+v", s)
	}
	if len(unclassified) != 1 || !strings.HasSuffix(unclassified[0], "#lint/#1") {
		t.Fatalf("unclassified %v, want the step the census does not hold", unclassified)
	}
}

// The census file parses, every row names a class the loader knows, a rule and the line it rests
// on, and no two rows share a key.
func TestTheOverlayCensusIsWellFormed(t *testing.T) {
	census, err := loadCensus()
	if err != nil {
		t.Fatal(err)
	}
	if len(census) < 400 {
		t.Fatalf("the census holds %d rows", len(census))
	}
	// Rows of one script (the census key's hash) agree on its class, unless each names why its
	// step differs (same_script_differs), and no row rests on a line number or a count, which
	// move with the tree. Only census rows are compared with each other here; a row's step is
	// compared with today's marked tree through what it rests on, below.
	raw, err := os.ReadFile(filepath.Join("testdata", "overlay-census.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rows []struct {
			Key, Class, Reason, Rule string
			RestsOn                  string `json:"rests_on"`
			Differs                  string `json:"same_script_differs"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	classes := map[string]map[string][]int{}
	for i, r := range doc.Rows {
		hash := r.Key[strings.LastIndex(r.Key, "|")+1:]
		if classes[hash] == nil {
			classes[hash] = map[string][]int{}
		}
		classes[hash][r.Class+": "+r.Reason] = append(classes[hash][r.Class+": "+r.Reason], i)
		if regexp.MustCompile(`\.ya?ml:[0-9]+|[0-9]+ of [0-9]+`).MatchString(r.Rule + " " + r.RestsOn) {
			t.Errorf("row %d rests on a line number or a count: %s / %s", i, r.Rule, r.RestsOn)
		}
	}
	for hash, byClass := range classes {
		if len(byClass) < 2 {
			continue
		}
		for class, rows := range byClass {
			for _, i := range rows {
				if doc.Rows[i].Differs == "" {
					t.Errorf("script %s is %s in row %d, and another class in rows %v, with no reason its step differs", hash, class, i, byClass)
				}
			}
		}
	}
	// A row rests on a step of the same class: a marked step of today's tree, named
	// "<file> (<job>/<name or uses>...)", or another census row, named "census row <key> (...)",
	// of the same script. A row whose class differs says why (same_script_differs).
	marked, err := Load(context.Background(), repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]int{}
	for i, r := range doc.Rows {
		byKey[r.Key] = i
	}
	markedStep := regexp.MustCompile(`^(\.github/\S+) \(([^/]+)/(.+?)(?:, [a-z-]+(?:: .+)?)?\)$`)
	for i, r := range doc.Rows {
		if rest, ok := strings.CutPrefix(r.RestsOn, "census row "); ok {
			key, _, _ := strings.Cut(rest, " ")
			j, ok := byKey[key]
			switch {
			case !ok:
				t.Errorf("row %d rests on census row %s, which the census does not hold", i, key)
			case key[strings.LastIndex(key, "|")+1:] != r.Key[strings.LastIndex(r.Key, "|")+1:]:
				t.Errorf("row %d rests on row %d, which runs another script", i, j)
			case doc.Rows[j].Class != r.Class || doc.Rows[j].Reason != r.Reason:
				t.Errorf("row %d (%s: %s) rests on row %d (%s: %s)", i, r.Class, r.Reason, j, doc.Rows[j].Class, doc.Rows[j].Reason)
			}
			continue
		}
		m := markedStep.FindStringSubmatch(r.RestsOn)
		if m == nil || r.Differs != "" {
			continue
		}
		var found, same bool
		for _, s := range marked.Steps {
			if s.File != m[1] || s.Job != m[2] || (s.Name != m[3] && s.Uses != m[3]) {
				continue
			}
			found = true
			same = same || (string(s.Marker.Class) == r.Class && s.Marker.Reason == r.Reason)
		}
		switch {
		case !found:
			t.Errorf("row %d rests on %s, which today's tree does not hold", i, r.RestsOn)
		case !same:
			t.Errorf("row %d (%s: %s) rests on %s, a step of another class", i, r.Class, r.Reason, r.RestsOn)
		}
	}
}
