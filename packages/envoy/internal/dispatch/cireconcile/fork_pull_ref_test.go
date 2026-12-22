package cireconcile

import "testing"

// A fork's head carries two check suites: GitHub Actions' suite 901 of the fork's own workflow, on
// the fork's branch `fork-topic`, which lists no pull request since GitHub resolves none for a
// fork's push, and suite 902 of another App on refs/pull/7/head, holding that App's `pr-title`.
// A suite on a pull request's ref is real: cybermonklabs/legion#2784, a same-repository pull
// request, shows GitHub Actions' own suite on refs/pull/<n>/head; the case here holds for any App's
// suite on that ref beside a suite that names nothing. GitHub's listing names each run's suite by
// its id alone; a webhook's run carries its suite's head branch. The first read records GitHub
// Actions' `test` failing. A person reruns the job and GitHub then holds it green. The rerun's
// webhook names no pull request, since neither its pull_requests nor its suite's head branch names
// one (contracts' githubCIHeadBranchPullRequest), so the listener writes it only as a held write
// into the record it holds of the commit (cistore's RecordHeld), which leaves the record without a
// webhook mark. A held write reaches no record the listener does not hold, and the listener asks no
// read of an unmarked record, so the pass must still read the head again after its wait, as for
// any fork head (plan-md W2-C, C3: a fork head keeps the wait, ledger row 2). The refs/pull suite
// names the pull request, but only for its own App's later runs, not for GitHub Actions' runs on
// the fork's branch, so the answer does not name the pull request (namesPull asks every run and
// suite). The control is a rule that counts one suite on refs/pull/<n>/head as naming the pull
// request, under which the read stamps the head from its answer (names_pull_request, by suite
// 902's head branch) and no pass reads it again before the bucket's MaxAge; main, which stamps no
// head from its answer, leaves it on its wait.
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

	// The rerun: run 3 of the same job, green, in GitHub Actions' suite on the fork's branch.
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
