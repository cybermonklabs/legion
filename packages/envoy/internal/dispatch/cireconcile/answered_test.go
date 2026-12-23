package cireconcile

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stampedLine is the INFO line a pass writes for each head it stamps from what its read of GitHub
// answered (takeUpHead, stampAnswered), as an operator reads it.
const stampedLine = "ci reconcile stamped a head from its read"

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
// status (#12). Each of those is read again after its wait: once GitHub answers #9's and #10's
// statuses and #12's status has ended, their reads stamp them, and #12's record holds the status
// that ended; #8 waits again. The controls are main's rule, which leaves #7 unread with no
// deadline; a stamp with no deadline, or a deadline on the process's clock, which the next pass
// takes as due; an empty answer that leaves out the statuses; and a stamp rule that leaves out the
// failed status listing or the pending status.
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

	h.github.allowStatuses(gitHubRepository, head(9).sha)
	h.github.allowStatuses(gitHubRepository, head(10).sha)
	h.github.setStatuses(gitHubRepository, head(12).sha,
		object{"id": 3, "context": "ci/legacy", "state": "success", "created_at": "2026-11-05T03:02:40Z"})
	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the pass after the wait read the check runs of the stamped head %d times, want none", len(asked))
	}
	for _, number := range []int64{8, 9, 10, 12} {
		if asked := len(h.github.sincePath(sent, runsOf(head(number)))); asked != 1 {
			t.Errorf("the pass after the wait read the check runs of #%d %d times, want once", number, asked)
		}
	}
	for _, number := range []int64{9, 10, 12} {
		if row := h.ciRow(gitHubRepository, number); row.read != head(number).sha || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Errorf("the head of #%d, read again once GitHub answered its statuses whole and none pending, is %+v, want it stamped", number, row)
		}
	}
	if row := h.ciRow(gitHubRepository, 8); row.read != "" {
		t.Errorf("the head whose answer holds a status alone is stamped at %q after its second read, want it unread", row.read)
	}
	if state := h.stateAt(gitHubRepository, 12, head(12).sha); state == nil || state.Statuses["ci/legacy"].State != "success" {
		t.Errorf("the record of #12 after the read that found its status ended is %+v, want ci/legacy success", state)
	}
	wantStampLines(t, h, map[int64]string{7: "empty", 9: "empty", 10: "names_pull_request", 12: "names_pull_request"})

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

// Beside a listener that marks records, of five heads whose records no webhook marked, each with
// one completed check run, the pass stamps from its read only those whose answer shows the
// listener's webhook route of the repository it read naming their pull request: a run that lists
// the head's own pull request (#7), or a suite whose head branch is refs/pull/<number>/head with
// its run in it (#10).
// A fork's head, whose run and suite list no pull request (#8), a head whose run lists another
// pull request of the repository (#9), and a head whose only suite, with its run in it, lists no
// pull request and is on refs/pull/41/head, another pull request's ref (#11), are left unread,
// read again after the wait, and a rerun of the fork's head reaches its record at that read. The
// controls are a rule that stamps every head whose record waits on no end, under which the fork's
// rerun never reaches its record; one that counts any listed pull request, which stamps #9; one
// with no head branch rule, which leaves #10 unread; and one that counts a suite on any
// refs/pull/ branch, which stamps #11.
func TestOnlyAHeadWhoseReadNamesItsPullRequestIsStamped(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	named, fork, other, branch, elsewhere := fakePull{number: 7, sha: headSHA}, head(8), head(9), head(10), head(11)
	h.listHeads(named, fork, other, branch, elsewhere)
	h.github.setCheckRuns(gitHubRepository, named.sha,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	forkSuite := atHead(gitHubRepository, fork.sha, checkSuite(908, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	forkSuite["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, fork.sha, runAt(fork, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, fork.sha, forkSuite)
	h.github.setCheckRuns(gitHubRepository, other.sha,
		listsPulls(runAt(other, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), gitHubRepository, 41))
	// onRef is the head of pull's one suite, id, on ref and listing no pull request, and its one
	// run in it, which GitHub's listing names by the suite's id alone.
	onRef := func(pull fakePull, id int64, ref string) {
		suite := atHead(gitHubRepository, pull.sha, checkSuite(id, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
		suite["pull_requests"] = []any{}
		suite["head_branch"] = ref
		run := runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z")
		run["check_suite"] = object{"id": id}
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.github.setCheckSuites(gitHubRepository, pull.sha, suite)
	}
	onRef(branch, 910, "refs/pull/10/head")
	onRef(elsewhere, 911, "refs/pull/41/head")

	h.pass()

	for _, pull := range []fakePull{named, fork, other, branch, elsewhere} {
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
	for _, pull := range []fakePull{fork, other, elsewhere} {
		if read := h.ciRow(gitHubRepository, pull.number).read; read != "" {
			t.Errorf("the head of #%d, whose read names no pull request of its own, is stamped at %q, want it unread", pull.number, read)
		}
	}
	if line := h.passLine(); number(t, line, "heads_answered") != 2 || number(t, line, "heads_waiting") != 3 {
		t.Errorf("the pass line is %v, want two heads answered and three waiting", line)
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request", 10: "names_pull_request"})

	h.github.setCheckRuns(gitHubRepository, fork.sha, runAt(fork, 2, "ci-ok", "completed", "success", "2026-11-05T04:01:00Z"))
	advance(UnrecordedRetry)
	h.pass()

	for _, pull := range []fakePull{fork, other, elsewhere} {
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

// markAnotherHead has the listener's webhook route write a marked record of a head no row holds
// (head 990), so a pass runs beside a listener that marks records (readMarks, besideMarks) while
// the test's own head keeps a record no webhook marked. No pass takes the marking head up.
func (h *harness) markAnotherHead() {
	h.t.Helper()
	marking := head(990)
	run := atHead(gitHubRepository, marking.sha, checkRun(990, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	h.post("check_run", webhookFor("check_run", run, marking.number), "marking-another-head")
}

// A head whose look before its read finds a verify stop is not stamped from its read, though the
// take-up clears the stop, the record no webhook marked waits on no end afterwards, and GitHub's
// answer names the pull request in the repository read: a stop is the stop machinery's to end, and
// its head keeps the pass's wait, as at main. The controls in the same pass are the one clear the
// take-up made, which shows it read the stop before the read, and the pass line's
// listener_marks=true, which shows it ran where a stamp from the answer could happen. The control
// for the rule is a stamp rule that leaves out the stop read before the read, under which the head
// is stamped from its answer once its stop is cleared.
func TestAHeadWithAVerifyStopBeforeItsReadIsNotStampedFromIt(t *testing.T) {
	t.Parallel()
	h, _, _, _, stopped := stoppedProofHarness(t, false)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), gitHubRepository, 7))
	// The stop on a record no webhook marked, so a cleared stop leaves records that carry nothing.
	unmarked := stopped
	unmarked.Webhook = false
	h.putProofRecord(unmarked)
	h.markAnotherHead()
	writer := h.interposeProofWriter()
	// The passes run as later passes of the process, after its start read (readStart).
	h.reconciler.startRead = true
	var clears []bool
	writer.afterClear = func(cleared bool) { clears = append(clears, cleared) }

	h.pass()

	if len(clears) != 1 || !clears[0] {
		t.Fatalf("the take-up's clears are %v, want one that cleared the stop read before the read", clears)
	}
	line := h.passLine()
	if marks, _ := line["listener_marks"].(bool); !marks {
		t.Fatalf("the pass line is %v, want listener_marks=true: no stamp from an answer happens beside the older listener", line)
	}
	if lines := h.lines(stampedLine); len(lines) != 0 {
		t.Errorf("a head whose stop was read before its read is stamped from it: %v", lines)
	}
	if number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want no head answered and the head waiting", line)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("the head whose stop the take-up cleared is stamped at %q, want it unread", read)
	}
}

// A head whose record a verify stop reaches while the pass reads it -- the verify loop stops the
// record between the look before the read, which found none, and the look after the writes -- is
// not stamped from its read, though its answer names its pull request in the repository read and
// its record waits on no end: it is left to the pass's wait, where the take-up after it reads the
// stop before its read. The controls in the same pass are that the take-up cleared nothing, which
// shows its look before the read found no stop, that the pass wrote the head's runs, after which
// the stop landed, and the pass line's listener_marks=true. The control for the rule is a stamp
// rule that reads the stop only before the read, under which the head is stamped and no take-up
// reads its stop until the stamp's deadline.
func TestAHeadAVerifyStopReachesDuringItsReadIsNotStampedFromIt(t *testing.T) {
	t.Parallel()
	h, _, _, _, stopped := stoppedProofHarness(t, false)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), gitHubRepository, 7))
	// The record before the read: the same runs with no stop and no webhook mark, so the pass reads
	// the head; and the stop the verify loop writes during the read, on that unmarked record.
	unstopped, stoppedUnmarked := stopped, stopped
	unstopped.VerifyStopped, unstopped.VerifyStops, unstopped.VerifyRetryAt = "", 0, 0
	unstopped.Webhook, stoppedUnmarked.Webhook = false, false
	h.putProofRecord(unstopped)
	h.markAnotherHead()
	writer := h.interposeProofWriter()
	h.reconciler.startRead = true
	var clears []bool
	writer.afterClear = func(cleared bool) { clears = append(clears, cleared) }
	writer.afterRuns = func() {
		writer.afterRuns = nil
		h.putProofRecord(stoppedUnmarked)
	}

	h.pass()

	if writer.afterRuns != nil {
		t.Fatal("the pass wrote no runs of the head, so no stop reached it during its read")
	}
	if len(clears) != 0 {
		t.Fatalf("the take-up made the clears %v, want none: its look before the read must find no stop", clears)
	}
	line := h.passLine()
	if marks, _ := line["listener_marks"].(bool); !marks {
		t.Fatalf("the pass line is %v, want listener_marks=true: no stamp from an answer happens beside the older listener", line)
	}
	if lines := h.lines(stampedLine); len(lines) != 0 {
		t.Errorf("a head a verify stop reached during its read is stamped from it: %v", lines)
	}
	if number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want no head answered and the head waiting", line)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("the head a verify stop reached during its read is stamped at %q, want it unread", read)
	}
}

// A head whose record a verify stop reaches after the look that follows the read's writes, and
// before the read of the record that the stamp's rule reads, is not stamped from its read: that
// read found the stop, so the head keeps the pass's wait, though its answer names its pull request
// in the repository read and its record waits on no end. The controls in the same pass are that
// the hook ran after that look, that the take-up asked no clear, which shows its look before the
// read found no stop, and the pass line's listener_marks=true. The control for the rule is a stamp
// rule that leaves out the stop the read of the record found, under which the head is stamped.
func TestAHeadAVerifyStopReachesAfterItsLastLookIsNotStampedFromIt(t *testing.T) {
	t.Parallel()
	h, _, _, _, stopped := stoppedProofHarness(t, false)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), gitHubRepository, 7))
	unstopped, stoppedUnmarked := stopped, stopped
	unstopped.VerifyStopped, unstopped.VerifyStops, unstopped.VerifyRetryAt = "", 0, 0
	unstopped.Webhook, stoppedUnmarked.Webhook = false, false
	h.putProofRecord(unstopped)
	h.markAnotherHead()
	writer := h.bindAnswerWriter()
	h.reconciler.startRead = true
	writer.afterLook = func() { h.putProofRecord(stoppedUnmarked) }

	h.pass()

	if writer.afterLook != nil {
		t.Fatal("the pass made no look after the head's writes, so no stop reached it after that look")
	}
	if writer.clears != 0 {
		t.Fatalf("the take-up asked %d clears, want none: its look before the read must find no stop", writer.clears)
	}
	line := h.passLine()
	if marks, _ := line["listener_marks"].(bool); !marks {
		t.Fatalf("the pass line is %v, want listener_marks=true: no stamp from an answer happens beside the older listener", line)
	}
	if lines := h.lines(stampedLine); len(lines) != 0 {
		t.Errorf("a head whose record read after its writes holds a verify stop is stamped from its read: %v", lines)
	}
	if number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want no head answered and the head waiting", line)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("the head whose record read after its writes holds a verify stop is stamped at %q, want it unread", read)
	}
}

// A copy of the bucket can answer a direct get up to one write behind its leader, and production
// keeps three copies. A head whose run still runs, which no record held before the pass read it,
// is not stamped from its read where such a copy answers the record as it was before the pass's
// writes: the record that decides the stamp is read from the leader, as the look before it is,
// and it holds the running run. The controls in the same pass are the read before the writes,
// which found no record, the bucket's record, which holds the run in progress, and the pass line's
// listener_marks=true. The control for the rule is a stamp rule that reads that record from a
// copy, under which the head is stamped while its run still runs.
func TestAStampFromItsReadReadsTheRecordFromTheBucketsLeader(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(unfinished(checkRun(2, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")), gitHubRepository, 7))
	writer := h.bindAnswerWriter()
	writer.lagging = true
	h.reconciler.startRead = true

	h.pass()

	if !writer.written || writer.beforeWrites == nil || writer.beforeWrites.Found {
		t.Fatalf("the pass read %+v before its writes (wrote %t), want no record read before it wrote the head's runs", writer.beforeWrites, writer.written)
	}
	if state, _, ok := h.record(); !ok || state.Checks["deploy"].Status != "in_progress" {
		t.Fatalf("the bucket's record after the read is %+v (held %t), want the run in progress", state, ok)
	}
	line := h.passLine()
	if marks, _ := line["listener_marks"].(bool); !marks {
		t.Fatalf("the pass line is %v, want listener_marks=true: no stamp from an answer happens beside the older listener", line)
	}
	if lines := h.lines(stampedLine); len(lines) != 0 {
		t.Errorf("a head whose run still runs is stamped from a record a copy answered as it was before the writes: %v", lines)
	}
	if number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want no head answered and the head waiting", line)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("the head whose run still runs is stamped at %q, want it unread", read)
	}
}

// A pull request GitHub lists on a run or a suite counts only with the base repository's API URL
// naming the repository the pass read: one listed with no base (#8), a base with no repository
// (#9), a repository with an empty URL (#10) or a URL that does not parse though its text ends
// with the repository's path (#11) names no head, each listed on both a run and a suite on an
// ordinary branch, so those heads are read again after their wait. A head whose run lists its pull
// request properly (#7) is stamped, and so is one whose run and suite, the suite on an ordinary
// branch, each list it (#12). The controls are a rule that counts a pull request with no base URL
// by its number, which stamps #8, #9 and #10; one that compares a URL that does not parse as text,
// which stamps #11; and one that reads no suite's list, under which #12's suite names nothing and
// #12 stays unread.
func TestOnlyAPullRequestListedWithItsBaseRepositoryNamesAHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	named, suiteOnly := fakePull{number: 7, sha: headSHA}, head(12)
	unnamed := map[int64]any{
		8:  nil,
		9:  object{"ref": "main"},
		10: object{"ref": "main", "repo": object{"name": gitHubName, "url": ""}},
		11: object{"ref": "main", "repo": object{"name": gitHubName, "url": "http://[::1/repos/" + gitHubRepository}},
	}
	h.listHeads(named, head(8), head(9), head(10), head(11), suiteOnly)
	h.github.setCheckRuns(gitHubRepository, named.sha,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	listing := func(item object, number int64, base any) object {
		pull := object{"number": number}
		if base != nil {
			pull["base"] = base
		}
		item["pull_requests"] = []any{pull}
		return item
	}
	for number, base := range unnamed {
		pull := head(number)
		suite := atHead(gitHubRepository, pull.sha, checkSuite(900+number, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
		suite["head_branch"] = fmt.Sprintf("topic-%d", number)
		h.github.setCheckRuns(gitHubRepository, pull.sha, listing(runAt(pull, number, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), number, base))
		h.github.setCheckSuites(gitHubRepository, pull.sha, listing(suite, number, base))
	}
	suite := atHead(gitHubRepository, suiteOnly.sha, checkSuite(912, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	suite["head_branch"] = "topic-12"
	h.github.setCheckRuns(gitHubRepository, suiteOnly.sha,
		listsPulls(runAt(suiteOnly, 12, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), gitHubRepository, 12))
	h.github.setCheckSuites(gitHubRepository, suiteOnly.sha, listsPulls(suite, gitHubRepository, 12))

	h.pass()

	for _, pull := range []fakePull{named, suiteOnly} {
		if read := h.ciRow(gitHubRepository, pull.number).read; read != pull.sha {
			t.Errorf("the head of #%d, whose pull request GitHub lists with its base repository, is stamped at %q, want %q", pull.number, read, pull.sha)
		}
	}
	for number := range unnamed {
		if read := h.ciRow(gitHubRepository, number).read; read != "" {
			t.Errorf("the head of #%d, whose pull request GitHub lists with no base repository URL that names the repository, is stamped at %q, want it unread", number, read)
		}
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request", 12: "names_pull_request"})
	if line := h.passLine(); number(t, line, "heads_answered") != 2 || number(t, line, "heads_waiting") != 4 {
		t.Errorf("the pass line is %v, want two heads answered and four waiting", line)
	}

	advance(UnrecordedRetry)
	h.pass()

	for number := range unnamed {
		if asked := len(h.github.sincePath(0, runsOf(head(number)))); asked != 2 {
			t.Errorf("the head of #%d was read %d times once its wait passed, want twice", number, asked)
		}
	}
	for _, pull := range []fakePull{named, suiteOnly} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
			t.Errorf("the stamped head of #%d was read %d times, want once", pull.number, asked)
		}
	}
}

// A pass whose read of the bucket's MaxAge fails stamps no head from its read, with a record (#7,
// whose run names its pull request) or with none (#8, which GitHub answers nothing for): neither
// deadline can be told, and both heads are left to their wait. The pass after the wait reads
// MaxAge again and stamps both. The control is a MaxAge read whose failure counts as a bucket that
// keeps records for ever, under which both heads are stamped until infinity at the first pass.
func TestAHeadIsNotStampedFromItsReadWhileTheBucketsMaxAgeIsUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHeads(fakePull{number: 7, sha: headSHA}, head(8))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	writer := h.bindAnswerWriter()
	writer.maxAge = func() (time.Duration, error) {
		return 0, errors.New("the test fails the read of the bucket's MaxAge")
	}

	h.pass()

	for _, number := range []int64{7, 8} {
		if row := h.ciRow(gitHubRepository, number); row.read != "" {
			t.Errorf("the head of #%d is %+v though the pass could not read the bucket's MaxAge, want it unread", number, row)
		}
	}
	if lines := h.lines(stampedLine); len(lines) != 0 {
		t.Errorf("the pass that could not read MaxAge logged stamps: %v", lines)
	}
	if line := h.passLine(); number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 2 {
		t.Errorf("the pass line is %v, want no head answered and two waiting", line)
	}

	writer.maxAge = nil
	advance(UnrecordedRetry)
	h.pass()

	for _, pull := range []fakePull{{number: 7, sha: headSHA}, head(8)} {
		if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Errorf("the head of #%d after the pass that read MaxAge is %+v, want it stamped a MaxAge on", pull.number, row)
		}
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request", 8: "empty"})
}

// Beside a bucket that keeps records for ever (a MaxAge of zero), a head stamped from its read
// with a record (#7) holds the deadline infinity, the record's own expiry, and its stamp line names
// `expires=infinity`; a head with no record (#8), whose deadline is when the pass reads it again,
// holds one seven days on, so a run that starts on it later with no push is read then. No pass
// reads either inside that time, the process restarted or not. The controls are a stamp of a head
// with no record that writes the database's now() plus that MaxAge of zero, under which the head
// is due at once, and one that writes infinity, under which it is never read again at that commit.
func TestABucketThatKeepsRecordsForEverStampsARecordUntilInfinityAndAHeadWithNoneForSevenDays(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHeads(fakePull{number: 7, sha: headSHA}, head(8))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	writer := h.bindAnswerWriter()
	writer.maxAge = func() (time.Duration, error) { return 0, nil }

	h.pass()

	if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || row.expires.InfinityModifier != pgtype.Infinity {
		t.Errorf("the head with a record beside a bucket that keeps records for ever is %+v, want it stamped until infinity", row)
	}
	const week = 7 * 24 * time.Hour
	if row := h.ciRow(gitHubRepository, 8); row.read != head(8).sha || !row.expiresWithin(week-10*time.Minute, week+10*time.Minute) {
		t.Errorf("the head with no record beside a bucket that keeps records for ever is %+v, want it stamped with a deadline seven days on", row)
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request", 8: "empty"})

	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()
	h.restart()
	h.pass()
	for _, pull := range []fakePull{{number: 7, sha: headSHA}, head(8)} {
		if asked := len(h.github.sincePath(sent, runsOf(pull))); asked != 0 {
			t.Errorf("the stamped head of #%d was read %d times by later passes and a restarted process, want none", pull.number, asked)
		}
	}
}

// A stamp from a read takes, for a head the bucket holds a record of (#7), that record's expiry:
// the put time the bucket answered plus its MaxAge, not the time of the stamp plus MaxAge. The
// database clock must be at least 50 ms past that put time before the pass can write. The
// stamp does not move a later deadline back: the head GitHub answers nothing for (#8) keeps
// its three-hour deadline. The controls use now() plus MaxAge for the record's expiry or
// overwrite a later deadline.
func TestAStampFromItsReadTakesTheRecordsExpiryAndKeepsALaterDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.listHeads(fakePull{number: 7, sha: headSHA}, head(8))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
	h.exec(`update pull_request_heads set ci_record_expires_at = now() + interval '3 hours' where repo = $1 and number = 8`, gitHubRepository)
	writer := h.bindAnswerWriter()
	writer.afterHasRecord = func(number string, created time.Time) {
		if number != "7" {
			return
		}
		writer.afterHasRecord = nil
		testwait.Eventually(t, "the database clock to pass the record's put time by 50 ms", func() bool {
			var ready bool
			if err := h.pool.QueryRow(t.Context(), `select clock_timestamp() >= $1`, created.Add(50*time.Millisecond)).Scan(&ready); err != nil {
				t.Fatal(err)
			}
			return ready
		})
	}

	h.pass()

	row := h.ciRow(gitHubRepository, 7)
	created, ok := writer.created["7"]
	if !ok || row.read != headSHA {
		t.Fatalf("the head whose run lists its pull request is %+v, its record's put time read %t, want it stamped from a read of its record", row, ok)
	}
	if gap := row.expires.Time.Sub(created.Add(time.Hour)).Abs(); gap > time.Millisecond {
		t.Errorf("the stamp's deadline %s is %s from the record's expiry %s, want the record's put time plus the bucket's MaxAge",
			row.expires.Time, gap, created.Add(time.Hour))
	}
	if row := h.ciRow(gitHubRepository, 8); row.read != head(8).sha || !row.expiresWithin(175*time.Minute, 185*time.Minute) {
		t.Errorf("the head whose row held a deadline three hours on is %+v, want it stamped with that deadline kept", row)
	}
}

// A stamp from a read that cannot be made leaves the head to the pass's wait, unstamped and
// counted waiting, with no stamp line: where the bucket's answer whether it holds the head's
// record fails, where the mark of the issues that hold the pull request fails, where the stamp's
// write fails, where the fold of the runs into the head's record under another spelling fails after
// the head's own record took them, and where the read of the record after the read's writes fails,
// the pass after the wait reads the head again and stamps it; the failed fold counts the head
// failed rather than waiting, and the record whose write landed among the records; where a push
// moves the head before the stamp's write, the new head stays unread and the old one is stamped
// nowhere. The controls are a stamp that takes a failed bucket answer for no
// record, one made though the mark failed, one counted though its write failed, a pass that counts
// no record where another spelling's fold failed, one counted though the row no longer held the
// head, and one that judges the record after the writes though its read failed.
func TestAStampFromItsReadThatCannotBeWrittenLeavesTheHeadToItsWait(t *testing.T) {
	t.Parallel()
	// start is a harness beside a marking listener whose #7 GitHub answers with a run that names
	// its pull request, or answers nothing where empty is true, past the process's start read.
	start := func(t *testing.T, empty bool) (*harness, func(time.Duration), *answerWriter) {
		t.Helper()
		h := newHarness(t, verdictAppID)
		advance := h.clockAt(h.ciClock.Now())
		h.besideAListenerThatMarksRecords()
		h.listHead()
		if !empty {
			h.github.setCheckRuns(gitHubRepository, headSHA,
				listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))
		}
		h.reconciler.startRead = true
		return h, advance, h.bindAnswerWriter()
	}
	// unstamped fails the test unless the last pass left #7 unstamped, waiting, with no stamp line.
	unstamped := func(t *testing.T, h *harness) {
		t.Helper()
		if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
			t.Errorf("the head whose stamp could not be made is stamped at %q, want it unread", read)
		}
		if lines := h.lines(stampedLine); len(lines) != 0 {
			t.Errorf("the stamp that could not be made logged %v", lines)
		}
		if line := h.passLine(); number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
			t.Errorf("the pass line is %v, want no head answered and the head waiting", line)
		}
	}
	// stampedAfterTheWait fails the test unless the pass after the wait stamps #7 from its read.
	stampedAfterTheWait := func(t *testing.T, h *harness, advance func(time.Duration), answer string) {
		t.Helper()
		advance(UnrecordedRetry)
		h.pass()
		if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Errorf("the head after the pass that followed the wait is %+v, want it stamped a MaxAge on", row)
		}
		wantStampLines(t, h, map[int64]string{7: answer})
	}

	t.Run("the bucket's answer whether it holds the record fails", func(t *testing.T) {
		t.Parallel()
		h, advance, writer := start(t, false)
		writer.hasRecordErr = errors.New("the test fails the bucket's answer")
		h.pass()
		unstamped(t, h)
		writer.hasRecordErr = nil
		stampedAfterTheWait(t, h, advance, "names_pull_request")
	})
	t.Run("the mark of the pull request's issues fails", func(t *testing.T) {
		t.Parallel()
		h, advance, _ := start(t, true)
		h.failMarkOnce(h.issueInRepository(gitHubRepository, 7))
		h.pass()
		unstamped(t, h)
		stampedAfterTheWait(t, h, advance, "empty")
	})
	t.Run("the stamp's write fails", func(t *testing.T) {
		t.Parallel()
		h, advance, _ := start(t, false)
		h.exec(`
			create function refuse_stamp() returns trigger language plpgsql as $$
			begin
				raise exception 'the test refuses the stamp of %', new.number;
			end $$;
			create trigger refuse_stamp before update of ci_read_sha on pull_request_heads
				for each row when (new.number = 7 and new.ci_read_sha is not null) execute function refuse_stamp();`)
		h.pass()
		unstamped(t, h)
		h.exec(`drop trigger refuse_stamp on pull_request_heads`)
		stampedAfterTheWait(t, h, advance, "names_pull_request")
	})
	t.Run("the fold of the runs into another spelling's record fails", func(t *testing.T) {
		t.Parallel()
		h, advance, writer := start(t, false)
		writer.headRunsErr = errors.New("the test refuses the fold into another spelling")
		h.pass()
		if writer.headRunsErr != nil {
			t.Fatal("the pass wrote no check runs of the head")
		}
		if line := h.passLine(); number(t, line, "records") != 1 || number(t, line, "heads_failed") != 1 {
			t.Errorf("the pass line is %v; want the head's own record counted, which its write changed, and the head failed", line)
		}
		if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
			t.Errorf("the head whose runs did not land everywhere is stamped at %q, want it unread", read)
		}
		stampedAfterTheWait(t, h, advance, "names_pull_request")
	})
	t.Run("the read of the record after the writes fails", func(t *testing.T) {
		t.Parallel()
		h, advance, writer := start(t, false)
		writer.failReadAfterWrite = true
		h.pass()
		if writer.failReadAfterWrite || writer.failNextRead {
			t.Fatalf("the pass made no read of the record after its writes (writes %t, read pending %t)", !writer.failReadAfterWrite, writer.failNextRead)
		}
		unstamped(t, h)
		stampedAfterTheWait(t, h, advance, "names_pull_request")
	})
	t.Run("a push moves the head before the stamp", func(t *testing.T) {
		t.Parallel()
		h, _, writer := start(t, false)
		moved := head(70).sha
		writer.beforeHasRecord = func() {
			h.exec(`update pull_request_heads set head_sha = $2 where repo = $1 and number = 7`, gitHubRepository, moved)
		}
		h.pass()
		if writer.beforeHasRecord != nil {
			t.Fatal("the pass asked the bucket nothing of the head, so no push moved it before a stamp")
		}
		unstamped(t, h)
		var held string
		if err := h.pool.QueryRow(h.ctx, `select head_sha from pull_request_heads where repo = $1 and number = 7`, gitHubRepository).Scan(&held); err != nil || held != moved {
			t.Fatalf("the row holds the head %q (%v), want the pushed head %s", held, err, moved)
		}
	})
}
