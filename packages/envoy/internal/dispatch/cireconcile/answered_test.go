package cireconcile

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// stampedLine is the INFO line a pass writes for each head it stamps from what its read of GitHub
// answered (takeUpHead, stampAnswered), as an operator reads it.
const stampedLine = "ci reconcile stamped a head from its read"

// listsPulls is item, a check run or a check suite object, listing the pull requests of these
// numbers as GitHub's listings list them: each as GitHub's minimal pull request, its number and its
// base repository's name and API URL, the repository base names as owner/name. It answers item.
func listsPulls(item object, base string, numbers ...int64) object {
	_, name, _ := strings.Cut(base, "/")
	pulls := make([]any, 0, len(numbers))
	for _, number := range numbers {
		pulls = append(pulls, object{
			"number": number,
			"base":   object{"repo": object{"name": name, "url": "https://api.github.com/repos/" + base}},
		})
	}
	item["pull_requests"] = pulls
	return item
}

// wantStampLines fails the test unless the passes logged exactly one stamp line (stampedLine) for
// each pull request of the harness's repository that want names, with the answer want gives it,
// and none for any other pull request. Each line is at INFO and names the head's repository, its
// commit as its row holds it, and the deadline its row now holds, in RFC 3339 or `infinity`.
func wantStampLines(t *testing.T, h *harness, want map[int64]string) {
	t.Helper()
	lines := h.lines(stampedLine)
	got := map[int64]string{}
	for _, line := range lines {
		pr, _ := line["pr"].(float64)
		number := int64(pr)
		answer, _ := line["answer"].(string)
		got[number] = answer
		var sha string
		if err := h.pool.QueryRow(h.ctx, `select head_sha from pull_request_heads where repo = $1 and number = $2`,
			gitHubRepository, number).Scan(&sha); err != nil {
			t.Errorf("read the head of #%d the stamp line %v names: %v", number, line, err)
			continue
		}
		row := h.ciRow(gitHubRepository, number)
		expires := row.expires.Time.UTC().Format(time.RFC3339)
		if row.expires.InfinityModifier == pgtype.Infinity {
			expires = "infinity"
		}
		if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["sha"] != sha || line["expires"] != expires {
			t.Errorf("the stamp line %v, want it at INFO naming repository %s, sha %s and expires %s", line, gitHubRepository, sha, expires)
		}
	}
	if len(lines) != len(want) || !maps.Equal(got, want) {
		t.Errorf("the stamp lines are %v, want exactly one for each pull request of %v, with that answer", lines, want)
	}
}

// Beside a listener that marks records, a head GitHub answers nothing for -- no check run, no check
// suite and no commit status -- is stamped from that read: no CI of it exists yet, and a later
// check run of a head in the pull request's own repository reaches the listener as a webhook of
// that repository. With no record in the bucket, its deadline is the database's now() plus the
// bucket's MaxAge, so no pass reads it inside that time, and the issue that holds its pull request
// is marked as main marks a head whose read brings no record. Once the deadline passes, the pass
// reads it again once, marks the issue again and stamps it with a new deadline. A head whose answer
// holds a commit status and nothing else (#8) is not stamped, since no webhook carries a status, nor
// one whose status listing GitHub refused while its token holds Commit statuses (#9, whose answer is
// otherwise empty, and #10, whose run names its pull request), nor one whose answer holds a pending
// status (#12). The controls are main's rule, which leaves #7 unread with no deadline; a stamp with
// no deadline, or a deadline on the process's clock, which the next pass takes as due; an empty
// answer that leaves out the statuses; and a stamp rule that leaves out the failed status listing
// or the pending status.
func TestAHeadGitHubAnswersNothingForIsStampedUntilItsRecordWouldHaveExpired(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHeads(fakePull{number: 7, sha: headSHA}, head(8), head(9), head(10), head(12))
	issue := h.issueInRepository(gitHubRepository, 7)
	h.github.setStatuses(gitHubRepository, head(8).sha,
		object{"id": 1, "context": "ci", "state": "success", "created_at": "2026-11-05T03:01:30Z"})
	h.github.refuseStatuses(gitHubRepository, head(9).sha)
	h.github.setCheckRuns(gitHubRepository, head(10).sha,
		listsPulls(runAt(head(10), 10, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), gitHubRepository, 10))
	h.github.refuseStatuses(gitHubRepository, head(10).sha)
	h.github.setCheckRuns(gitHubRepository, head(12).sha,
		listsPulls(runAt(head(12), 12, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), gitHubRepository, 12))
	h.github.setStatuses(gitHubRepository, head(12).sha,
		object{"id": 2, "context": "ci/legacy", "state": "pending", "created_at": "2026-11-05T03:01:40Z"})

	mark := h.lastMark()
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the pass read the check runs of the head GitHub answers nothing for %d times, want once", len(asked))
	}
	if state, _, ok := h.record(); ok {
		t.Fatalf("GitHub answered nothing for the head, yet the bucket holds its record %+v", state)
	}
	h.requireMarks(mark, map[string]int{issue: 1}, "the pass that read the head GitHub answers nothing for")
	if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the head GitHub answers nothing for is %+v, want it stamped at %s with a deadline a MaxAge on", row, headSHA)
	}
	wantStampLines(t, h, map[int64]string{7: "empty"})
	for _, number := range []int64{8, 9, 10, 12} {
		if row := h.ciRow(gitHubRepository, number); row.read != "" {
			t.Errorf("the head of #%d is stamped at %q, want it unread to read again", number, row.read)
		}
	}

	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the pass after the wait read the check runs of the stamped head %d times, want none", len(asked))
	}

	h.exec(`update pull_request_heads set ci_record_expires_at = now() - interval '1 second' where repo = $1 and number = 7`, gitHubRepository)
	sent = h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the pass after the deadline read the check runs of the stamped head %d times, want once", len(asked))
	}
	h.requireMarks(mark, map[string]int{issue: 2}, "the pass that read the head again at its deadline")
	if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the head read again at its deadline is %+v, want it stamped at %s with a deadline a MaxAge on again", row, headSHA)
	}
}

// Beside a listener that marks records, of four heads whose records no webhook marked, each with
// one completed check run, the pass stamps from its read only those whose answer shows the
// listener's webhook route of the repository it read naming their pull request: a run that lists
// the head's own pull request (#7), or a suite whose head branch is refs/pull/<number>/head (#10).
// A fork's head, whose run and suite list no pull request (#8), and a head whose run lists another
// pull request of the repository (#9) are left unread, read again after the wait, and a rerun of
// the fork's head reaches its record at that read. The controls are a rule that stamps every head
// whose record waits on no end, under which the fork's rerun never reaches its record; one that
// counts any listed pull request, which stamps #9; and one with no head branch rule, which leaves
// #10 unread.
func TestOnlyAHeadWhoseReadNamesItsPullRequestIsStamped(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	named, fork, other, branch := fakePull{number: 7, sha: headSHA}, head(8), head(9), head(10)
	h.listHeads(named, fork, other, branch)
	h.github.setCheckRuns(gitHubRepository, named.sha,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	forkSuite := atHead(gitHubRepository, fork.sha, checkSuite(908, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	forkSuite["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, fork.sha, runAt(fork, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, fork.sha, forkSuite)
	h.github.setCheckRuns(gitHubRepository, other.sha,
		listsPulls(runAt(other, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), gitHubRepository, 41))
	branchSuite := atHead(gitHubRepository, branch.sha, checkSuite(910, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	branchSuite["pull_requests"] = []any{}
	branchSuite["head_branch"] = "refs/pull/10/head"
	h.github.setCheckRuns(gitHubRepository, branch.sha, runAt(branch, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, branch.sha, branchSuite)

	h.pass()

	for _, pull := range []fakePull{named, fork, other, branch} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
			t.Errorf("the pass read the check runs of #%d %d times, want once", pull.number, asked)
		}
	}
	if read := h.ciRow(gitHubRepository, named.number).read; read != named.sha {
		t.Fatalf("the head whose run lists its pull request is stamped at %q, want %q", read, named.sha)
	}
	if read := h.ciRow(gitHubRepository, branch.number).read; read != branch.sha {
		t.Errorf("the head whose suite's head branch is refs/pull/10/head is stamped at %q, want %q", read, branch.sha)
	}
	for _, pull := range []fakePull{fork, other} {
		if read := h.ciRow(gitHubRepository, pull.number).read; read != "" {
			t.Errorf("the head of #%d, whose read names no pull request of its own, is stamped at %q, want it unread", pull.number, read)
		}
	}
	if line := h.passLine(); number(t, line, "heads_answered") != 2 || number(t, line, "heads_waiting") != 2 {
		t.Errorf("the pass line is %v, want two heads answered and two waiting", line)
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request", 10: "names_pull_request"})

	h.github.setCheckRuns(gitHubRepository, fork.sha, runAt(fork, 2, "ci-ok", "completed", "success", "2026-11-05T04:01:00Z"))
	advance(UnrecordedRetry)
	h.pass()

	for _, pull := range []fakePull{fork, other} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 2 {
			t.Errorf("the head of #%d was read %d times once its wait passed, want twice", pull.number, asked)
		}
	}
	if state := h.stateAt(gitHubRepository, fork.number, fork.sha); state == nil || state.Checks["ci-ok"].CheckRunID != 2 {
		t.Errorf("the fork head's record after the read that followed its rerun is %+v, want run 2", state)
	}
	for _, pull := range []fakePull{named, branch} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
			t.Errorf("the stamped head of #%d was read %d times, want once", pull.number, asked)
		}
	}
}

// A head whose read names only a pull request of another repository is read again: GitHub lists a
// parent repository's pull request on a fork's suites, as it answered for the stored row
// cybermonklabs/oh-my-pi#22415, and no delivery of that parent reaches the listener. A head whose
// run lists its own repository's pull request is stamped beside it, and the base repository counts
// however GitHub spells its letters. The controls are a rule that compares the number alone, which
// stamps the parent's head, and one that compares the base repository with its letter case, which
// leaves the head whose base GitHub spells in other letters unread.
func TestAHeadNamedOnlyByAnotherRepositorysPullRequestIsReadAgain(t *testing.T) {
	t.Parallel()
	t.Run("a pull request of another repository does not count", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		advance := h.clockAt(h.ciClock.Now())
		h.besideAListenerThatMarksRecords()
		named, parent := fakePull{number: 7, sha: headSHA}, head(11)
		h.listHeads(named, parent)
		h.github.setCheckRuns(gitHubRepository, named.sha,
			listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
		parentSuite := func(id int64) object {
			suite := atHead(gitHubRepository, parent.sha, checkSuite(id, "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			suite["head_branch"] = "legion/topic-11"
			return listsPulls(suite, "Upstream/Widgets", 11)
		}
		h.github.setCheckSuites(gitHubRepository, parent.sha, parentSuite(911), parentSuite(912))

		h.pass()

		for _, pull := range []fakePull{named, parent} {
			if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
				t.Errorf("the pass read the check runs of #%d %d times, want once", pull.number, asked)
			}
		}
		if read := h.ciRow(gitHubRepository, named.number).read; read != named.sha {
			t.Fatalf("the head whose run lists its own repository's pull request is stamped at %q, want %q", read, named.sha)
		}
		if read := h.ciRow(gitHubRepository, parent.number).read; read != "" {
			t.Errorf("the head named only by another repository's pull request is stamped at %q, want it unread", read)
		}
		wantStampLines(t, h, map[int64]string{7: "names_pull_request"})
		if line := h.passLine(); number(t, line, "heads_waiting") != 1 {
			t.Errorf("the pass line is %v, want one head waiting", line)
		}

		advance(UnrecordedRetry)
		h.pass()

		if asked := len(h.github.sincePath(0, runsOf(parent))); asked != 2 {
			t.Errorf("the head named only by another repository's pull request was read %d times once its wait passed, want twice", asked)
		}
		if asked := len(h.github.sincePath(0, runsOf(named))); asked != 1 {
			t.Errorf("the stamped head was read %d times, want once", asked)
		}
	})
	t.Run("the base named in another letter case still counts", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		h.listHead()
		h.github.setCheckRuns(gitHubRepository, headSHA,
			listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), strings.ToLower(gitHubRepository), 7))

		h.pass()

		if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head whose run lists its pull request under %s is %+v, want it stamped at %s with its record's expiry",
				strings.ToLower(gitHubRepository), row, headSHA)
		}
		wantStampLines(t, h, map[int64]string{7: "names_pull_request"})
	})
}

// A head whose run GitHub still runs is read again though its read names its pull request: no
// webhook marked its record, so no listener asks a read of the run's end. Once a read finds the run
// ended, the head is stamped. A head beside it whose run has ended is stamped at the first read.
// The controls are a stamp rule that leaves out whether the record waits on an end, and one that
// asks that of the record as it was before the read, which held nothing; under both the running
// head is stamped at the first read.
func TestAHeadWhoseRunStillRunsIsReadAgainThoughItsReadNamesItsPullRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	ended, running := fakePull{number: 7, sha: headSHA}, head(8)
	h.listHeads(ended, running)
	h.github.setCheckRuns(gitHubRepository, ended.sha,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	h.github.setCheckRuns(gitHubRepository, running.sha,
		listsPulls(atHead(gitHubRepository, running.sha, unfinished(checkRun(2, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), gitHubRepository, 8))

	h.pass()

	if read := h.ciRow(gitHubRepository, ended.number).read; read != ended.sha {
		t.Fatalf("the head whose run ended and lists its pull request is stamped at %q, want %q", read, ended.sha)
	}
	if read := h.ciRow(gitHubRepository, running.number).read; read != "" {
		t.Errorf("the head whose run still runs is stamped at %q, want it unread to read again", read)
	}
	if line := h.passLine(); number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want one head waiting", line)
	}

	h.github.setCheckRuns(gitHubRepository, running.sha,
		listsPulls(atHead(gitHubRepository, running.sha, checkRun(2, "deploy", "completed", "success", otherApp, "2026-11-05T04:01:00Z")), gitHubRepository, 8))
	advance(UnrecordedRetry)
	h.pass()

	if asked := len(h.github.sincePath(0, runsOf(running))); asked != 2 {
		t.Errorf("the head whose run ran was read %d times once its wait passed, want twice", asked)
	}
	if read := h.ciRow(gitHubRepository, running.number).read; read != running.sha {
		t.Errorf("the head whose read found its run ended is stamped at %q, want %q", read, running.sha)
	}
	if asked := len(h.github.sincePath(0, runsOf(ended))); asked != 1 {
		t.Errorf("the stamped head was read %d times, want once", asked)
	}
}

// A head stamped from its read is not read again after a restart, since the stamp is in its row: a
// new process, with nothing of the old one's waits in memory, reads no check run of it. The control
// in the same pass is a fork's head, whose read names no pull request: the restart forgot its wait,
// and the new process reads it again, which shows the test sees a read after the restart. The
// other control is a stamp kept as a wait in the process's memory, which the restart forgets, and
// under which the new process reads the head again.
func TestAHeadStampedFromItsReadIsNotReadAgainAfterARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	named, fork := fakePull{number: 7, sha: headSHA}, head(8)
	h.listHeads(named, fork)
	h.github.setCheckRuns(gitHubRepository, named.sha,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	h.github.setCheckRuns(gitHubRepository, fork.sha, runAt(fork, 2, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))

	h.pass()

	if read := h.ciRow(gitHubRepository, named.number).read; read != named.sha {
		t.Errorf("the head whose run lists its pull request is stamped at %q, want %q", read, named.sha)
	}
	if read := h.ciRow(gitHubRepository, fork.number).read; read != "" {
		t.Errorf("the fork's head is stamped at %q, want it waiting", read)
	}

	sent := h.github.count()
	h.restart()
	h.pass()

	if asked := len(h.github.sincePath(sent, checkRunsPath)); asked != 0 {
		t.Errorf("the restarted process read the check runs of the head stamped from its read %d times, want none", asked)
	}
	if asked := len(h.github.sincePath(sent, runsOf(fork))); asked != 1 {
		t.Errorf("the restarted process read the check runs of the fork's head %d times, want once: its wait was forgotten", asked)
	}
}
