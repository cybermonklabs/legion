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
			"repos/acme/repo/releases/tags/legion-v1.0.0":                        `{"name":"legion-v1.0.0"}`,
			"repos/acme/repo": `{"id":42,"full_name":"acme/repo"}`,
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

// There is no CI-only class: a step marked ci-only is refused, as any unknown class is.
func TestThereIsNoCIOnlyClass(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	workflow := routerWorkflow + "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: ci-only: reads the queue\n      - name: Reads GitHub\n        run: exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, ".github", "workflows", "ci.yaml"), []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), dir); err == nil || !strings.Contains(err.Error(), `unknown class "ci-only"`) {
		t.Fatalf("a ci-only marker gives %v, want a refusal of the unknown class", err)
	}
}

// The pull request's text checks run before the push: the payload carries the title (the head
// commit's subject while no pull request is open) and marks a local run, and a step reads GitHub
// through the run's gh, the caller's own, read-only.
func TestGitHubStateChecksRunLocally(t *testing.T) {
	jobs := "  pr-title:\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Check the title\n        run: |\n          jq -e '.quality_prepush.local and (.pull_request.title | test(\"^[a-z]+(\\\\(.+\\\\))?: \"))' \"$GITHUB_EVENT_PATH\"\n" +
		"  priority:\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Read the queue\n        env:\n          GH_TOKEN: ${{ github.token }}\n        run: test \"$(gh api repos/acme/repo/releases/tags/legion-v1.0.0)\" = '{\"name\":\"legion-v1.0.0\"}'\n" +
		"      # prepush: check\n      - name: Write a label\n        run: gh api -X POST repos/acme/repo/labels -f name=x\n"
	for _, tc := range []struct {
		subject string
		want    string
	}{{"fix(prepush): a conventional subject", run.StepPassed}, {"A subject that is not conventional", run.StepFailed}} {
		co := runCheckout(t, jobs)
		testgit.Commit(t, co.caller, map[string]string{"x.txt": tc.subject}, nil, tc.subject)
		opts := runOptions(t, co, "")
		var stdout, stderr bytes.Buffer
		res, err := Run(context.Background(), opts, &stdout, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		if r := result(t, res, "Check the title"); r.Status != tc.want {
			t.Errorf("%q: the title check is %s, want %s: %s", tc.subject, r.Status, tc.want, r.Reason)
		}
		if r := result(t, res, "Read the queue"); r.Status != run.StepPassed {
			t.Errorf("%q: the step's read through the run's gh: %+v", tc.subject, r)
		}
		if r := result(t, res, "Write a label"); r.Status != run.StepFailed {
			t.Errorf("%q: a step's write through the run's gh is %s, want refused and failed", tc.subject, r.Status)
		} else if log, _ := os.ReadFile(r.Log); !strings.Contains(string(log), "is refused") {
			t.Errorf("%q: the write's log says no refusal:\n%s", tc.subject, log)
		}
	}
}
