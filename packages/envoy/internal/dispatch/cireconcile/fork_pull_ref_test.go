package cireconcile

import "testing"

func TestAForkHeadsRerunOnItsOwnBranchIsReadThoughAnotherAppsSuiteRunsOnItsPullRef(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	onForkBranch := func(run object) object {
		run["check_suite"] = object{"id": 901}
		run["pull_requests"] = []any{}
		return run
	}
	posted := checkRun(2, "pr-title", "completed", "success", otherApp, "2026-11-05T03:02:00Z")
	posted["check_suite"] = object{"id": 902}
	posted["pull_requests"] = []any{}
	suites := func(conclusion, at string) []object {
		actions := checkSuite(901, "completed", conclusion, githubActionsApp, at)
		actions["head_branch"] = "fork-topic"
		actions["pull_requests"] = []any{}
		actions["latest_check_runs_count"] = 1
		app := checkSuite(902, "completed", "success", otherApp, "2026-11-05T03:02:00Z")
		app["head_branch"] = "refs/pull/7/head"
		app["pull_requests"] = []any{}
		app["latest_check_runs_count"] = 1
		return []object{actions, app}
	}
	h.github.setCheckRuns(gitHubRepository, headSHA,
		onForkBranch(checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z")), posted)
	h.github.setCheckSuites(gitHubRepository, headSHA, suites("failure", "2026-11-05T03:01:00Z")...)

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass read the fork head's check runs %d times, want once", len(asked))
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the record after the first read is %+v (held %t), want GitHub Actions' test failing", state, ok)
	}

	rerun := onForkBranch(checkRun(3, "test", "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z"))
	h.github.setCheckRuns(gitHubRepository, headSHA, rerun, posted)
	h.github.setCheckSuites(gitHubRepository, headSHA, suites("success", "2026-11-05T04:01:00Z")...)
	delivered := onForkBranch(checkRun(3, "test", "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z"))
	delivered["check_suite"] = object{"id": 901, "head_branch": "fork-topic"}
	h.post("check_run", webhookBody("check_run", delivered), "fork-rerun")
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Checks["test"].CheckRunID != 3 || state.Webhook {
		t.Fatalf("the record after the fork's rerun webhook is %+v (held %t), want the green rerun, run 3, from the listener's held write and no webhook mark: no webhook names the head's pull request", state, ok)
	}
	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()

	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 1 {
		t.Errorf("the pass after UnrecordedRetry read the fork head's check runs %d times, want once: no webhook marks its record (ci_read_sha %q)",
			len(asked), h.ciReadSHA(gitHubRepository, 7))
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Checks["test"].CheckRunID != 3 {
		t.Errorf("the record after the wait is %+v (held %t), want the green rerun, run 3", state, ok)
	}
}
