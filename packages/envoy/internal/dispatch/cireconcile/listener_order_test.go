package cireconcile

import "testing"

// The listener reads a check suite's or a check run's pull_requests first, and its head branch
// only where that list is empty (contracts' GithubCIObservations): a run's delivery is attributed
// by its suite's head branch, check_run.check_suite.head_branch, only where the run lists no pull
// request. So a head whose only suite is on refs/pull/7/head but lists pull request #41 of the
// repository read, with its one run in that suite listing #41 too (#7), is not stamped from its
// read: the listener records every later delivery of that suite and run under #41, and #7's record
// gets none of them. Nor is a head whose suite is on refs/pull/8/head and lists no pull request,
// with its run listing #42 (#8): the listener records that run's later deliveries under #42 and
// reads no head branch for it. A rerun of #7's job reaches the listener as a webhook, which it
// records under #41 and not under #7; both heads are read again after the wait, and the read of #7
// brings the rerun into its record. The control is a rule that counts a suite on the pull
// request's ref whatever it lists, and a run in such a suite whatever the run lists, under which
// both heads are stamped (names_pull_request) and no pass reads them again before the bucket's
// MaxAge, so #7's record keeps the red run.
func TestAHeadWhoseCheckOnItsPullRefListsAnotherPullRequestIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	listed, unlisted := fakePull{number: 7, sha: headSHA}, head(8)
	h.listHeads(listed, unlisted)
	// inSuite is run, of the head of pull, in suite id, listing pull request listedPR of the
	// repository read.
	inSuite := func(pull fakePull, run object, id, listedPR int64) object {
		run = listsPulls(atHead(gitHubRepository, pull.sha, run), gitHubRepository, listedPR)
		run["check_suite"] = object{"id": id}
		return run
	}
	listedSuite := func(conclusion, at string) object {
		suite := atHead(gitHubRepository, listed.sha, checkSuite(907, "completed", conclusion, githubActionsApp, at))
		suite["head_branch"] = "refs/pull/7/head"
		suite["latest_check_runs_count"] = 1
		return listsPulls(suite, gitHubRepository, 41)
	}
	h.github.setCheckRuns(gitHubRepository, listed.sha,
		inSuite(listed, checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z"), 907, 41))
	h.github.setCheckSuites(gitHubRepository, listed.sha, listedSuite("failure", "2026-11-05T03:01:00Z"))
	unlistedSuite := atHead(gitHubRepository, unlisted.sha, checkSuite(908, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	unlistedSuite["head_branch"] = "refs/pull/8/head"
	unlistedSuite["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, unlisted.sha,
		inSuite(unlisted, checkRun(1, "test", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 908, 42))
	h.github.setCheckSuites(gitHubRepository, unlisted.sha, unlistedSuite)

	h.pass()

	for _, pull := range []fakePull{listed, unlisted} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
			t.Errorf("the first pass read the check runs of #%d %d times, want once", pull.number, asked)
		}
		if read := h.ciRow(gitHubRepository, pull.number).read; read != "" {
			t.Errorf("the head of #%d, whose check on its pull request's ref lists another pull request, is stamped at %q, want it unread to read again",
				pull.number, read)
		}
	}
	wantStampLines(t, h, map[int64]string{})
	if line := h.passLine(); number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 2 {
		t.Errorf("the pass line is %v, want no head answered and two waiting", line)
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the record of #7 after the first read is %+v (held %t), want test failing", state, ok)
	}

	// The rerun: run 3 of the same job, green, in the same suite on refs/pull/7/head.
	rerun := func() object {
		return inSuite(listed, checkRun(3, "test", "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z"), 907, 41)
	}
	h.github.setCheckRuns(gitHubRepository, listed.sha, rerun())
	h.github.setCheckSuites(gitHubRepository, listed.sha, listedSuite("success", "2026-11-05T04:01:00Z"))
	delivered := rerun()
	delivered["check_suite"] = object{"id": 907, "head_branch": "refs/pull/7/head"}
	h.post("check_run", webhookBody("check_run", delivered), "rerun-listed-41")
	if state := h.stateAt(gitHubRepository, 41, listed.sha); state == nil || state.Checks["test"].CheckRunID != 3 {
		t.Fatalf("the listener's record of #41 after the rerun's webhook is %+v, want run 3: the test's premise is that the listener attributes the rerun to #41", state)
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the listener wrote the rerun into the record of #7 (%+v, held %t), want it to leave #7's record as the first read left it", state, ok)
	}
	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()

	for _, pull := range []fakePull{listed, unlisted} {
		if asked := len(h.github.sincePath(sent, runsOf(pull))); asked != 1 {
			t.Errorf("the pass after UnrecordedRetry read the check runs of #%d %d times, want once (ci_read_sha %q)",
				pull.number, asked, h.ciReadSHA(gitHubRepository, pull.number))
		}
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Checks["test"].CheckRunID != 3 {
		t.Errorf("the record of #7 after the wait is %+v (held %t), want the green rerun, run 3", state, ok)
	}
}
