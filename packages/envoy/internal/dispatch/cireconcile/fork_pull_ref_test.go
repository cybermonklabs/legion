package cireconcile

import "testing"

// A fork's head carries two check suites, as a fork's pull request does where an App posts a check
// by the head's commit (cybermonklabs/legion#2784: `ci-ok` and `pr-title` are posted by head SHA,
// each in a suite on refs/pull/<n>/head): GitHub Actions' suite 901 of the fork's own workflow, on
// the fork's branch `fork-topic`, which lists no pull request since GitHub resolves none for a
// fork's push, and suite 902 of another App on refs/pull/7/head, holding that App's `pr-title`. The
// first read records GitHub Actions' `test` failing. A person reruns the job and GitHub then holds
// it green; the rerun's webhook reaches the listener, which records nothing, since neither its
// pull_requests nor its suite's head branch names a pull request (contracts'
// githubCIHeadBranchPullRequest). Only Dispatch's own read can bring the rerun into the record, as
// for any fork head (plan-md W2-C, C3: a fork head keeps the wait, ledger row 2), so the pass must
// read the head again after its wait and record the green rerun. The refs/pull suite names the pull
// request, but only for its own App's later runs, not for GitHub Actions' runs on the fork's branch.
// The control is main, which leaves this head on its wait and records the rerun at the pass after
// UnrecordedRetry; at the head of cybermonklabs/legion#10373 the read stamps the head from its
// answer (names_pull_request, by suite 902's head branch) and no pass reads it again before the
// bucket's MaxAge, so the record keeps the red run.
func TestAForkHeadsRerunOnItsOwnBranchIsReadThoughAnotherAppsSuiteRunsOnItsPullRef(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	onForkBranch := func(run object) object {
		run["check_suite"] = object{"id": 901, "head_branch": "fork-topic"}
		run["pull_requests"] = []any{}
		return run
	}
	posted := checkRun(2, "pr-title", "completed", "success", otherApp, "2026-11-05T03:02:00Z")
	posted["check_suite"] = object{"id": 902, "head_branch": "refs/pull/7/head"}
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

	// The rerun: run 3 of the same job, green, in GitHub Actions' suite on the fork's branch.
	rerun := onForkBranch(checkRun(3, "test", "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z"))
	h.github.setCheckRuns(gitHubRepository, headSHA, rerun, posted)
	h.github.setCheckSuites(gitHubRepository, headSHA, suites("success", "2026-11-05T04:01:00Z")...)
	h.post("check_run", webhookBody("check_run", rerun), "fork-rerun")
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the listener wrote the fork's rerun into the record (%+v, held %t), want it to record nothing: the test's premise is that no webhook names the head's rerun", state, ok)
	}
	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()

	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 1 {
		t.Errorf("the pass after UnrecordedRetry read the fork head's check runs %d times, want once: no webhook brings its rerun (ci_read_sha %q)",
			len(asked), h.ciReadSHA(gitHubRepository, 7))
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Checks["test"].CheckRunID != 3 {
		t.Errorf("the record after the wait is %+v (held %t), want the green rerun, run 3", state, ok)
	}
}
