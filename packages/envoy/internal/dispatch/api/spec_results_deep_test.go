package api

import (
	"net/http"
	"strconv"
	"testing"
)

const deepResultsTestWorkflow = ".github/workflows/formal-models-deep-jobs.yaml"
const deepResultsTestCheck = "deep-proof-completed"
const deepResultsTestSpec = `---
type: requirement
id: the-probe-tests-hold
kind: behavior
text:
  - The native proof finishes at the commit its Job checked.
`
const deepResultsTestWorkflowFile = `name: Formal models deep jobs
on:
  schedule:
    - cron: '47 * * * *'
  workflow_dispatch:
jobs:
  reconcile:
    runs-on: ubuntu-latest
    steps:
      - run: report-the-native-row
`

func newDeepResultsRig(t *testing.T) *actionsResultsRig {
	t.Helper()
	rig := newActionsResultsRig(t)
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.checkRuns[actionsScheduleCheckRun] = specCheckRunAnswer{name: "reconcile", headSHA: actionsScheduleCommit}
	for _, commit := range []string{actionsOtherCommit, actionsScheduleCommit} {
		rig.github.files[commit] = map[string]string{"deep.yaml": deepResultsTestSpec + resultsActionCheck(deepResultsTestCheck, "reconcile", "example.com/m/p TestP")}
	}
	rig.github.workflows[actionsScheduleCommit][deepResultsTestWorkflow] = deepResultsTestWorkflowFile
	rig.github.compares[actionsScheduleCommit+"..."+actionsOtherCommit] = "behind"
	return rig
}

func deepResultsRun(event, ref string) func(map[string]any) {
	return func(claims map[string]any) {
		eventRun(event, ref, actionsScheduleCommit, actionsScheduleCheckRun)(claims)
		workflow := actionsRepository + "/" + deepResultsTestWorkflow + "@" + ref
		claims["workflow_ref"], claims["job_workflow_ref"] = workflow, workflow
	}
}

func TestDeepResultsTokenReportsAnAncestorCommit(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		t.Run(event, func(t *testing.T) {
			rig := newDeepResultsRig(t)
			token := rig.actionsToken(t, actionsProbeOwnClaims, deepResultsRun(event, "refs/heads/main"))
			stored := stored201(t, rig.postBearer(t, actionsProject, token, actionsPassOf(deepResultsTestCheck, actionsOtherCommit)))
			if len(stored.Attestation.Subject) != 1 || stored.Attestation.Subject[0].Digest["gitCommit"] != actionsOtherCommit {
				t.Fatalf("subject = %+v, want the Job's checked ancestor %s", stored.Attestation.Subject, actionsOtherCommit)
			}
			run := stored.Attestation.Predicate.Run
			if run.RunID != "47761148249" || run.CheckRunID != strconv.Itoa(actionsScheduleCheckRun) || run.Attempt != 1 ||
				run.WorkflowRef != actionsRepository+"/"+deepResultsTestWorkflow+"@refs/heads/main" || run.EventName != event {
				t.Fatalf("reporting run = %+v, want the authenticated submitter run", run)
			}
			if got := rig.readAt(t, actionsOtherCommit); len(got) != 1 || got[0].ID != stored.ID {
				t.Fatalf("checked-commit read = %+v, want the stored ancestor result", got)
			}
			if got := rig.readAt(t, actionsScheduleCommit); len(got) != 0 {
				t.Fatalf("reporting-head read = %+v, want no proof attributed to the newer head", got)
			}
			if got := rig.stored(t); got != 1 {
				t.Fatalf("stored %d rows, want exactly one", got)
			}
		})
	}
}

func TestDeepResultsTokenRefusesUntrustedCommitsAndWorkflows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(map[string]any)
		github func(*specGitHub)
		status int
		code   string
	}{
		{name: "an ahead commit", github: func(g *specGitHub) { g.compares[actionsScheduleCommit+"..."+actionsOtherCommit] = "ahead" }, status: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "a diverged commit", github: func(g *specGitHub) { g.compares[actionsScheduleCommit+"..."+actionsOtherCommit] = "diverged" }, status: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "ordinary CI cannot report an ancestor", change: scheduledRun, status: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "ordinary workflow dispatch stays refused", change: eventRun("workflow_dispatch", "refs/heads/main", actionsScheduleCommit, actionsScheduleCheckRun), status: http.StatusForbidden, code: "RUN_EVENT_REFUSED"},
		{name: "the deep workflow off the default branch", change: deepResultsRun("schedule", "refs/heads/feature"), status: http.StatusForbidden, code: "WORKFLOW_NOT_CI"},
		{name: "a different workflow", change: func(c map[string]any) {
			c["workflow_ref"] = actionsRepository + "/.github/workflows/another.yaml@refs/heads/main"
		}, status: http.StatusForbidden, code: "WORKFLOW_NOT_CI"},
		{name: "a reusable workflow job", change: func(c map[string]any) {
			c["job_workflow_ref"] = actionsRepository + "/.github/workflows/ci-job-models.yaml@refs/heads/main"
		}, status: http.StatusForbidden, code: "WORKFLOW_NOT_CI"},
		{name: "a check run not of the authenticated reporting commit", github: func(g *specGitHub) {
			g.checkRuns[actionsScheduleCheckRun] = specCheckRunAnswer{name: "reconcile", headSHA: actionsOtherCommit}
		}, status: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS"},
		{name: "checked-commit-check-names-another-job", github: func(g *specGitHub) {
			g.files[actionsOtherCommit]["deep.yaml"] = deepResultsTestSpec + resultsActionCheck(deepResultsTestCheck, "nightly-proof", "example.com/m/p TestP")
		}, status: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newDeepResultsRig(t)
			if row.github != nil {
				rig.github.mu.Lock()
				row.github(rig.github)
				rig.github.mu.Unlock()
			}
			changes := []func(map[string]any){deepResultsRun("schedule", "refs/heads/main")}
			if row.change != nil {
				changes = append(changes, row.change)
			}
			token := rig.actionsToken(t, actionsProbeOwnClaims, changes...)
			rig.refusedWith(t, rig.postBearer(t, actionsProject, token, actionsPassOf(deepResultsTestCheck, actionsOtherCommit)), row.status, row.code)
			if got := rig.stored(t); got != 0 {
				t.Fatalf("refusal stored %d results, want none", got)
			}
		})
	}
}

// TestDeepResultsTokenRefusesAnAncestorsCheckOfAnotherJob: the files at the checked ancestor say
// whose check it is, so where they give the check another job than reconcile, a deep run's check run
// of reconcile is refused it, 409 CHECK_NOT_THIS_JOBS, though the files at the reporting commit
// still give it reconcile, and nothing is stored.
func TestDeepResultsTokenRefusesAnAncestorsCheckOfAnotherJob(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		t.Run(event, func(t *testing.T) {
			rig := newDeepResultsRig(t)
			rig.github.mu.Lock()
			rig.github.files[actionsOtherCommit]["deep.yaml"] = deepResultsTestSpec + resultsActionCheck(deepResultsTestCheck, "nightly-proof", "example.com/m/p TestP")
			rig.github.mu.Unlock()
			token := rig.actionsToken(t, actionsProbeOwnClaims, deepResultsRun(event, "refs/heads/main"))
			rig.refusedWith(t, rig.postBearer(t, actionsProject, token, actionsPassOf(deepResultsTestCheck, actionsOtherCommit)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
			if got := rig.stored(t); got != 0 {
				t.Fatalf("refusal stored %d results, want none", got)
			}
		})
	}
}
