package prepush

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// runCheckout is a caller checkout whose CI holds the stand-in router and the lint job lint.
func runCheckout(t *testing.T, lint string) checkout {
	t.Helper()
	co := newCheckout(t, map[string]string{".github/workflows/ci.yaml": routerWorkflow + lint, "a.txt": "a\n"})
	testgit.Commit(t, co.caller, map[string]string{"b.txt": "b\n"}, nil, "the change")
	return co
}

// runOptions runs Run on the checkout with the stand-in filter, no runner Node, and a gh that
// answers that the branch has no pull request and the repository no variable.
func runOptions(t *testing.T, co checkout, out string) Options {
	t.Helper()
	return Options{
		Repo: co.caller, Target: "main", Out: out, Jobs: 2, repository: "acme/repo",
		GH: fakeGH(t, map[string]string{
			"repos/acme/repo/pulls?head=acme%3Afeat%2Fx&state=open&per_page=100": `[]`,
			"repos/acme/repo/actions/variables?per_page=100":                     `{"total_count":0,"variables":[]}`,
		}),
		runnerBin: []string{},
		overrides: map[string]run.LocalAction{"dorny/paths-filter": func(context.Context, run.ActionCall) (run.ActionEffect, error) {
			return run.ActionEffect{Outputs: map[string]string{"fast": "true", "slow": "false", "changes": `["fast"]`}}, nil
		}},
	}
}

func TestOutFileIsNeverReadForReuse(t *testing.T) {
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Fails\n        run: exit 1\n")
	out := filepath.Join(t.TempDir(), "result.json")
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, out), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != run.StepFailed {
		t.Fatalf("verdict %s: %v\n%s", res.Verdict, res.Reasons, stderr.String())
	}
	// A receipt that claims a pass for this very head is no reason to skip the check.
	forged, _ := json.Marshal(run.CIResult{Selection: res.Selection, Verdict: run.StepPassed})
	if err := os.WriteFile(out, forged, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = Run(context.Background(), runOptions(t, co, out), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if r := result(t, res, "Fails"); res.Verdict != run.StepFailed || r.Status != run.StepFailed {
		t.Fatalf("with a forged receipt the run is %s and the check %+v, want both failed", res.Verdict, r)
	}
	var written run.CIResult
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &written); err != nil || written.Verdict != run.StepFailed {
		t.Fatalf("the receipt written is %s, %v; want this run's failed verdict", written.Verdict, err)
	}
	if !strings.Contains(stdout.String(), "failed") {
		t.Fatalf("the summary names no failure:\n%s", stdout.String())
	}
}

func TestCallerHeadMovementCannotPass(t *testing.T) {
	lint := "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Moves the caller\n        run: git -C \"$CALLER\" commit -q --allow-empty --no-verify -m moved\n        env:\n          CALLER: %s\n          GIT_AUTHOR_NAME: t\n          GIT_AUTHOR_EMAIL: t@example.invalid\n          GIT_COMMITTER_NAME: t\n          GIT_COMMITTER_EMAIL: t@example.invalid\n"
	co := newCheckout(t, map[string]string{"a.txt": "a\n"})
	testgit.Commit(t, co.caller, map[string]string{".github/workflows/ci.yaml": routerWorkflow + strings.Replace(lint, "%s", co.caller, 1)}, nil, "a check that moves the caller")
	var stdout, stderr bytes.Buffer
	opts := runOptions(t, co, "")
	res, err := Run(context.Background(), opts, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if r := result(t, res, "Moves the caller"); r.Status != run.StepPassed {
		t.Fatalf("the check is %+v", r)
	}
	if res.Verdict != run.StepIncomplete || !strings.Contains(strings.Join(res.Reasons, "\n"), "moved") {
		t.Fatalf("verdict %s, reasons %v; want incomplete because the caller's head moved", res.Verdict, res.Reasons)
	}
}

// A check that reads GitHub state that exists only after the push is named CI-only in the result
// and the summary, never passed, and its verdict is CI's.
func TestGitHubStateChecksAreNamedCIOnly(t *testing.T) {
	lint := "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n" +
		"  priority:\n    runs-on: x\n    steps:\n      # prepush: ci-only: reads the queue's pull requests\n      - name: Check against the queued pull requests\n        run: exit 1\n"
	co := runCheckout(t, lint)
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	r := result(t, res, "Check against the queued pull requests")
	if r.Status != run.StepCIOnly {
		t.Fatalf("the GitHub-state check is %+v, want CI-only", r)
	}
	if !strings.Contains(stdout.String(), "CI-only") || !strings.Contains(stdout.String(), "Check against the queued pull requests") {
		t.Fatalf("the summary names no CI-only check:\n%s", stdout.String())
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v; a CI-only check decides nothing here", res.Verdict, res.Reasons)
	}
	if !strings.Contains(r.Reason, "reads the queue's pull requests") {
		t.Fatalf("the CI-only check's reason %q names not its marker's", r.Reason)
	}
}

// CI-only is a class of its own: an out-of-scope step that says the same words is out of scope,
// and a misspelt class or a CI-only step with no reason is refused.
func TestCIOnlyIsAMarkerClass(t *testing.T) {
	step := func(marker string) string {
		return routerWorkflow + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # " + marker + "\n      - name: Reads GitHub\n        run: exit 1\n"
	}
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n"+
		"      # prepush: out-of-scope: reads GitHub state that exists only after the push\n      - name: Reads GitHub\n        run: exit 1\n")
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Steps {
		if r.Status == run.StepCIOnly {
			t.Fatalf("an out-of-scope step is CI-only by its reason's words: %+v", r)
		}
	}
	for _, marker := range []string{"prepush: ci-onyl: reads the queue", "prepush: ci-only"} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".github", "workflows", "ci.yaml"), []byte(step(marker)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(context.Background(), dir); err == nil {
			t.Errorf("%q is accepted", marker)
		}
	}
}
