package cireconcile

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5/pgtype"
)

const stampedLine = "ci reconcile stamped a head from its read"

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

func (h *harness) markAnotherHead() {
	h.t.Helper()
	marking := head(990)
	run := atHead(gitHubRepository, marking.sha, checkRun(990, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	h.post("check_run", webhookFor("check_run", run, marking.number), "marking-another-head")
}

func TestAHeadWithAVerifyStopBeforeItsReadIsNotStampedFromIt(t *testing.T) {
	t.Parallel()
	h, _, _, _, stopped := stoppedProofHarness(t, false)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), gitHubRepository, 7))
	unmarked := stopped
	unmarked.Webhook = false
	h.putProofRecord(unmarked)
	h.markAnotherHead()
	writer := h.interposeProofWriter()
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

func TestAHeadAVerifyStopReachesDuringItsReadIsNotStampedFromIt(t *testing.T) {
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

func TestAStampFromItsReadThatCannotBeWrittenLeavesTheHeadToItsWait(t *testing.T) {
	t.Parallel()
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

func TestAnUnrequestedHeadKeepsItsReadStampAfterAWorkflowListingFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.listHead()
	pull := fakePull{number: 7, sha: headSHA}
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(actionsRun(pull, 1, "ci-ok"), gitHubRepository, pull.number))
	h.github.answerStatus(workflowRunsPath, http.StatusForbidden)
	before := h.github.count()

	h.pass()

	if listed := h.workflowRunListings(before, pull); listed != 1 {
		t.Fatalf("the initial read made %d workflow listings, want one failed optional listing", listed)
	}
	if row := h.ciRow(gitHubRepository, pull.number); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the otherwise answered unrequested head is %+v, want its ordinary read stamp and record expiry", row)
	}
	record := h.recordOf(pull, pull.number)
	if record == nil || record.Checks["ci-ok"].CheckRunID != 1 {
		t.Fatalf("the failed optional workflow listing lost the check run: %+v", record)
	}
	if facts, found := record.SuiteFacts["900"]; found {
		t.Fatalf("a failed listing supplied workflow facts or a Listed marker: %+v", facts)
	}

	successor := h.replica()
	before = h.github.count()
	successor.Pass(h.ctx)
	if asked := h.github.sincePath(before, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the successor read the otherwise answered unrequested head %d times, want none", len(asked))
	}
	if read := h.ciReadSHA(gitHubRepository, pull.number); read != headSHA {
		t.Fatalf("the successor lost the ordinary read stamp: %q", read)
	}

	h.askWholeRead(pull)
	before = h.github.count()
	successor.Pass(h.ctx)
	if listed := h.workflowRunListings(before, pull); listed != 1 {
		t.Fatalf("the explicit request made %d workflow listings, want one", listed)
	}
	if asked := h.wholeReadAsked(pull); asked != headSHA {
		t.Fatalf("the failed requested listing completed the whole-read request: %q", asked)
	}
	if stamp := h.ciReadStamp(gitHubRepository, pull.number); stamp.sha.Valid || stamp.version.Valid {
		t.Fatalf("the failed requested listing kept a read stamp: %+v", stamp)
	}
	before = h.github.count()
	successor.Pass(h.ctx)
	if asked := h.github.sincePath(before, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the requested head was read %d times inside its workflow retry wait", len(asked))
	}
}

func TestAStampedHeadIsReadAgainOnceTheListenerAsksForIt(t *testing.T) {
	t.Parallel()
	const at, later = "2026-11-05T03:01:00Z", "2026-11-05T03:09:00Z"
	const number = 7
	names := func(o object) object { return listsPulls(o, gitHubRepository, number) }
	run := func(id, suite int64, name, conclusion, ended string) object {
		return names(inActionsSuite(suite, checkRun(id, name, "completed", conclusion, otherApp, ended)))
	}
	suite := func(id int64, conclusion string, count int, ended string) object {
		s := checkSuite(id, "completed", conclusion, githubActionsApp, ended)
		s["latest_check_runs_count"] = count
		return names(s)
	}
	queued := func(id int64) object {
		s := checkSuite(id, "queued", "", githubActionsApp, at)
		s["latest_check_runs_count"], s["conclusion"] = 0, nil
		return names(s)
	}
	flow := func(id int64) object {
		return workflowRun(id+5000, id, "pull_request", ".github/workflows/ci.yaml", 1, at)
	}
	passed := suite(900, "success", 1, at)
	for _, tc := range []struct {
		name          string
		flows         []object
		before, after []object
		suite         int64
	}{
		{"a second workflow has started", []object{flow(900), flow(901)}, []object{passed, queued(901)}, []object{passed, suite(901, "failure", 1, later)}, 901},
		{"its suite counts a run that the list lacks", []object{flow(900)}, []object{suite(900, "failure", 2, later)}, []object{suite(900, "failure", 2, later)}, 900},
		{"a finished run whose suite has no end", []object{flow(900)}, []object{queued(900)}, []object{suite(900, "failure", 2, later)}, 900},
		{"a whole record that a later workflow adds to", []object{flow(900)}, []object{passed}, []object{passed, suite(901, "failure", 1, later)}, 901},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			h.besideAListenerThatMarksRecords()
			pull := fakePull{number: number, sha: headSHA}
			h.listHeads(pull)
			first := run(1, 900, "test", "success", at)
			h.github.setCheckRuns(gitHubRepository, headSHA, first)
			h.github.setCheckSuites(gitHubRepository, headSHA, tc.before...)
			h.github.setWorkflowRuns(gitHubRepository, headSHA, tc.flows...)
			h.pass()
			if read := h.ciReadSHA(gitHubRepository, number); read != headSHA || h.recordOf(pull, number).Webhook {
				t.Fatalf("the first read stamped %q, want the head, whose record no webhook marked", read)
			}
			h.github.setCheckRuns(gitHubRepository, headSHA, first, run(2, tc.suite, "lint", "failure", later))
			h.github.setCheckSuites(gitHubRepository, headSHA, tc.after...)
			advance(UnrecordedRetry)
			h.pass()
			if reads := len(h.github.sincePath(0, runsOf(pull))); reads != 1 {
				t.Fatalf("the stamped head was read %d times with no request, want once", reads)
			}
			h.writeReadRequest(pull)
			h.verifyPass()
			if left, lost := len(h.readRequests()), h.recordOf(pull, number).Checks["lint"].Conclusion; left != 0 || lost != "failure" {
				t.Fatalf("after the request's pass %d requests are left and the lost run reads %q, want none and the failure", left, lost)
			}
		})
	}
}
