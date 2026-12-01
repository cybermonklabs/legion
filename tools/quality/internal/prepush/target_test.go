package prepush

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// targetWorkflow is a pull_request_target workflow as private-names.yaml is: GitHub runs the
// target's copy of it and of its scripts, checks the target out as trusted/ and the head as
// candidate/, and reads the head as data alone.
const targetWorkflow = `name: Private names
on:
  pull_request_target:
    types: [opened, synchronize]
    branches: [main]
jobs:
  private-names:
    name: ${{ github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id && 'private-names' || 'private-names (fork)' }}
    if: github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id
    runs-on: x
    steps:
      # prepush: prepare
      - name: Check out the target
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          path: trusted
          persist-credentials: false
      # prepush: prepare
      - name: Check out the head
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          ref: ${{ github.event.pull_request.head.sha }}
          path: candidate
          persist-credentials: false
      # prepush: check
      - name: Check the head
        env:
          EVENT: ${{ github.event_name }}
        run: |
          test "$EVENT" = pull_request_target
          sh "$GITHUB_WORKSPACE/trusted/check.sh" "$GITHUB_WORKSPACE/candidate"
`

// targetCheckout is a caller checkout whose target holds the stand-in router, targetWorkflow
// (edited by edit) and check.sh, which fails when a file of its argument holds "forbidden".
func targetCheckout(t *testing.T, edit func(string) string) checkout {
	t.Helper()
	workflow := targetWorkflow
	if edit != nil {
		workflow = edit(workflow)
	}
	return newCheckout(t, map[string]string{
		".github/workflows/ci.yaml":            routerWorkflow,
		".github/workflows/private-names.yaml": workflow,
		"check.sh":                             "#!/bin/sh\n! grep -rq --exclude=check.sh --exclude-dir=.git forbidden \"$1\"\n",
		"a.txt":                                "a\n",
	})
}

func runTarget(t *testing.T, co checkout) run.CIResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	return res
}

// A head that edits the workflow and its script to pass anything still runs the target's copy
// of both, which reads the head's file as data and fails.
func TestTargetWorkflowRunsTheTargetsCopy(t *testing.T) {
	co := targetCheckout(t, nil)
	testgit.Commit(t, co.caller, map[string]string{
		"bad.txt":                              "forbidden\n",
		"check.sh":                             "#!/bin/sh\nexit 0\n",
		".github/workflows/private-names.yaml": strings.Replace(targetWorkflow, `sh "$GITHUB_WORKSPACE/trusted/check.sh" "$GITHUB_WORKSPACE/candidate"`, "true", 1),
	}, nil, "a head that names a forbidden word and disarms the check")
	res := runTarget(t, co)
	if r := result(t, res, "Check the head"); r.Status != run.StepFailed || r.File != ".github/workflows/private-names.yaml" {
		t.Fatalf("the target's check is %+v, want failed", r)
	}
	if res.Verdict != run.StepFailed {
		t.Fatalf("the run is %s, want failed", res.Verdict)
	}
	if !slices.Equal(res.TargetWorkflows, []string{".github/workflows/private-names.yaml"}) {
		t.Fatalf("the result names the target workflows %v", res.TargetWorkflows)
	}
	// The same head without the forbidden file passes.
	clean := targetCheckout(t, nil)
	testgit.Commit(t, clean.caller, map[string]string{"b.txt": "b\n"}, nil, "a clean change")
	if r := result(t, runTarget(t, clean), "Check the head"); r.Status != run.StepPassed {
		t.Fatalf("a clean head's target check is %+v, want passed", r)
	}
}

// trusted/ holds the target's files and candidate/ the head's; nothing of the head runs.
func TestTargetWorkflowChecksOutTrustedAndCandidate(t *testing.T) {
	co := targetCheckout(t, func(w string) string {
		return strings.Replace(w, `sh "$GITHUB_WORKSPACE/trusted/check.sh" "$GITHUB_WORKSPACE/candidate"`,
			`test -f "$GITHUB_WORKSPACE/trusted/a.txt" && test ! -e "$GITHUB_WORKSPACE/trusted/only-in-head.txt" && test -f "$GITHUB_WORKSPACE/candidate/only-in-head.txt" && test ! -e "$GITHUB_WORKSPACE/ran"`, 1)
	})
	testgit.Commit(t, co.caller, map[string]string{"only-in-head.txt": "h\n", ".github/scripts/run-me.sh": "#!/bin/sh\ntouch \"$GITHUB_WORKSPACE/ran\"\n"}, nil, "a head with a file of its own")
	if r := result(t, runTarget(t, co), "Check the head"); r.Status != run.StepPassed {
		t.Fatalf("the checkouts are not the target and the head: %+v", r)
	}
}

// The step that reads the deployment's list gets it from the broker, as every secret step does:
// a head file holding a term of the list fails, and the same head without it passes.
func TestTargetWorkflowPlantedTermFailsWithTheList(t *testing.T) {
	t.Setenv("PATH", filepath.Dir(fakeBroker(t, "planted-term"))+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENT_SECRETS_URL", "https://broker.example.invalid")
	listCheck := func(w string) string {
		return strings.Replace(w, `        env:
          EVENT: ${{ github.event_name }}
        run: |
          test "$EVENT" = pull_request_target
          sh "$GITHUB_WORKSPACE/trusted/check.sh" "$GITHUB_WORKSPACE/candidate"`, `        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: |
          test -n "$PRIVATE_NAME_TERMS"
          ! grep -rqF "$PRIVATE_NAME_TERMS" "$GITHUB_WORKSPACE/candidate"`, 1)
	}
	co := targetCheckout(t, listCheck)
	testgit.Commit(t, co.caller, map[string]string{"bad.txt": "a planted-term here\n"}, nil, "a head naming a term of the list")
	if r := result(t, runTarget(t, co), "Check the head"); r.Status != run.StepFailed {
		t.Fatalf("a head holding a term of the list gives %+v, want failed", r)
	}
	clean := targetCheckout(t, listCheck)
	testgit.Commit(t, clean.caller, map[string]string{"b.txt": "b\n"}, nil, "a clean change")
	if r := result(t, runTarget(t, clean), "Check the head"); r.Status != run.StepPassed {
		t.Fatalf("a clean head gives %+v, want passed", r)
	}
}

// A pull_request_target workflow the pull request does not start is not run: its types leave
// out the event's action, or its branches leave out the pull request's base. The workflow as it
// is, which the event starts, is the control.
func TestTargetWorkflowSelectedByTypesAndBranches(t *testing.T) {
	started := targetCheckout(t, nil)
	testgit.Commit(t, started.caller, map[string]string{"bad.txt": "forbidden\n"}, nil, "a change")
	if r := result(t, runTarget(t, started), "Check the head"); r.Status != run.StepFailed {
		t.Fatalf("the started workflow's check is %+v, want failed", r)
	}
	for name, edit := range map[string]func(string) string{
		"another type":   func(w string) string { return strings.Replace(w, "types: [opened, synchronize]", "types: [edited]", 1) },
		"another branch": func(w string) string { return strings.Replace(w, "branches: [main]", "branches: [release]", 1) },
	} {
		co := targetCheckout(t, edit)
		testgit.Commit(t, co.caller, map[string]string{"bad.txt": "forbidden\n"}, nil, "a change")
		for _, r := range runTarget(t, co).Steps {
			if r.File == ".github/workflows/private-names.yaml" && r.Status != run.StepNotApplicable {
				t.Errorf("%s: %s is %s, want not applicable", name, r.Name, r.Status)
			}
		}
	}
}

// A target whose pull_request_target workflow carries no markers (main before they landed) cannot
// be run: the run keeps the pull request's own results and is incomplete, naming why.
func TestTargetWorkflowUnmarkedIsIncomplete(t *testing.T) {
	co := targetCheckout(t, func(w string) string { return strings.Replace(w, "      # prepush: check\n", "", 1) })
	testgit.Commit(t, co.caller, map[string]string{"b.txt": "b\n"}, nil, "a change")
	res := runTarget(t, co)
	if res.Verdict != run.StepIncomplete || !strings.Contains(strings.Join(res.Reasons, "\n"), "pull_request_target") {
		t.Fatalf("verdict %s, reasons %v; want incomplete naming the target's workflows", res.Verdict, res.Reasons)
	}
}

// A recorded tree's pull_request_target workflow carries no markers: the parity driver's overlay
// takes each step's class from today's marked target workflows.
func TestOverlayTargetLoaderClassesARecordedTargetWorkflow(t *testing.T) {
	markedDir := tree(t, map[string]string{".github/workflows/private-names.yaml": targetWorkflow})
	marked, err := LoadTarget(context.Background(), markedDir)
	if err != nil {
		t.Fatal(err)
	}
	recorded := tree(t, map[string]string{".github/workflows/private-names.yaml": strings.ReplaceAll(targetWorkflow, "      # prepush: check\n", "")})
	var unclassified []string
	plan, err := overlayTargetLoader(marked, &unclassified)(context.Background(), recorded)
	if err != nil || len(plan.Roots) != 1 || len(unclassified) != 0 {
		t.Fatalf("the overlay target load = %d roots, %v unclassified, %v", len(plan.Roots), unclassified, err)
	}
	for _, s := range plan.Steps {
		if s.Name == "Check the head" && s.Marker.Class != run.ClassCheck {
			t.Fatalf("the recorded check is %+v", s.Marker)
		}
	}
}
