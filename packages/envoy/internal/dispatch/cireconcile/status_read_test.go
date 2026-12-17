package cireconcile

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// statusesUnreadLine is the WARN line of a read that took none of a head's commit statuses.
const statusesUnreadLine = "ci reconcile read no commit status of a head"

// markStatusesUnread writes, through writer, a read of head that did not take its commit statuses
// whole, as a read whose listing GitHub refused writes one.
func markStatusesUnread(ctx context.Context, writer Writer, head contracts.CIHead) (bool, error) {
	return writer.RecordStatusesUnread(ctx, head)
}

// trustedSuccessAt and newerPendingAt are when ci-bot[bot] created the trusted success a record
// keeps of the status ci and the pending status GitHub later lists over it.
const (
	trustedSuccessAt = "2026-11-05T03:01:30Z"
	newerPendingAt   = "2026-11-05T03:02:30Z"
)

// trustedSuccessRecord is completedRecord holding, beside ci-ok, the trusted success of the commit
// status ci that an earlier whole read wrote, its statuses read.
func (h *harness) trustedSuccessRecord() cistore.State {
	st := h.completedRecord()
	st.Statuses = map[string]cistore.Status{"ci": {
		Context: "ci", State: "success", CreatedAt: trustedSuccessAt, URL: "https://ci.example.invalid/ci", Description: "ci success",
		ObservedAt: h.ciClock.Now().UnixMilli(), CreatorLogin: "ci-bot[bot]", CreatorID: 4242,
	}}
	return st
}

// statusesGrant is the grant of an installation whose tokens hold Commit statuses.
var statusesGrant = map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}

// wantUnreadSuccess fails the test unless the head's record keeps the trusted success of ci with its
// statuses marked unread, so the success decides nothing.
func wantUnreadSuccess(t *testing.T, h *harness, after string) {
	t.Helper()
	state, _, ok := h.record()
	if !ok {
		t.Fatalf("%s: the head has no record", after)
	}
	if !state.StatusesUnread {
		t.Fatalf("%s: the record's statuses are read, keeping ci as %+v; want them unread", after, state.Statuses["ci"])
	}
	if got := state.Statuses["ci"]; got.State != "success" || got.CreatedAt != trustedSuccessAt {
		t.Fatalf("%s: the record keeps ci as %+v, want the trusted success it held", after, got)
	}
}

// A read whose commit statuses did not land in the record leaves the record's statuses unread, so
// the trusted success it kept from an earlier read proves nothing: a status listing GitHub refused,
// and a whole listing, each beside a write of the head's runs, or of its suites' workflow events,
// that failed, and a whole listing beside a failed write of a completed suite. The read is the
// head's failure, as any failed write is. The control is a whole listing whose writes all land,
// which records the newer pending status and leaves the statuses read.
func TestAReadWhoseStatusesDidNotLandLeavesThemUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused bool
		failed  string
	}{
		{name: "a refused listing beside a failed write of the runs", refused: true, failed: "runs"},
		{name: "a refused listing beside a failed write of the suites' events", refused: true, failed: "events"},
		{name: "a whole listing beside a failed write of the runs", failed: "runs"},
		{name: "a whole listing beside a failed write of the suites' events", failed: "events"},
		{name: "a whole listing beside a failed write of a completed suite", failed: "suites"},
		{name: "a whole listing whose writes land"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(statusesGrant)
			h.listHead()
			h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.trustedSuccessRecord())
			h.github.setCheckRuns(gitHubRepository, headSHA, inSuite(checkRun(1, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 900))
			h.github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"))
			h.github.setWorkflowRuns(gitHubRepository, headSHA, workflowRun(7001, 900, "pull_request"))
			h.github.setStatuses(gitHubRepository, headSHA,
				commitStatus("ci", "pending", newerPendingAt, "ci-bot[bot]", 4242),
				commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
			if row.refused {
				h.github.refuseStatuses(gitHubRepository, headSHA)
			}
			records := 0
			if row.failed == "runs" {
				records = 1
			}
			failing := h.failWrites(records)
			switch row.failed {
			case "events":
				failing.failEvents(1)
			case "suites":
				failing.failSuites(1)
			}

			h.pass()

			line := h.passLine()
			if row.failed == "" {
				state, _, _ := h.record()
				if state.StatusesUnread || state.Statuses["ci"].State != "pending" || number(t, line, "heads_failed") != 0 {
					t.Fatalf("a whole listing whose writes landed left the statuses unread %v, ci as %+v, the pass line %v; want them read, the pending status recorded, nothing failed",
						state.StatusesUnread, state.Statuses["ci"], line)
				}
				return
			}
			wantUnreadSuccess(t, h, "after "+row.name)
			if number(t, line, "heads_failed") != 1 {
				t.Fatalf("the pass line is %v, want the head failed", line)
			}
		})
	}
}

// A status listing holding an item the read cannot order or keep is not a whole listing: GitHub's
// newest status of ci with no created_at, with no state, or in a state the record does not keep
// leaves the record's statuses unread, named at WARN as a refused listing is, rather than letting
// the older trusted success listed after it stand as ci's newest. It costs the head its statuses
// alone. The control is the same listing with the newest status whole, which records it.
func TestAStatusListingWithAnItemTheReadCannotOrderIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		newest func() object
		whole  bool
	}{
		{name: "no created_at", newest: func() object {
			status := commitStatus("ci", "pending", newerPendingAt, "ci-bot[bot]", 4242)
			delete(status, "created_at")
			return status
		}},
		{name: "no state", newest: func() object {
			status := commitStatus("ci", "pending", newerPendingAt, "ci-bot[bot]", 4242)
			delete(status, "state")
			return status
		}},
		{name: "a state the record does not keep", newest: func() object {
			return commitStatus("ci", "expected", newerPendingAt, "ci-bot[bot]", 4242)
		}},
		{name: "a whole status", newest: func() object {
			return commitStatus("ci", "pending", newerPendingAt, "ci-bot[bot]", 4242)
		}, whole: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(statusesGrant)
			h.listHead()
			h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.trustedSuccessRecord())
			h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			h.github.setStatuses(gitHubRepository, headSHA, row.newest(), commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))

			h.pass()

			line := h.passLine()
			if number(t, line, "heads_failed") != 0 || number(t, line, "heads") != 1 {
				t.Fatalf("the pass line is %v, want the head read and nothing failed", line)
			}
			if row.whole {
				state, _, _ := h.record()
				if state.StatusesUnread || state.Statuses["ci"].State != "pending" || h.logged(statusesUnreadLine) {
					t.Fatalf("a whole listing left the statuses unread %v, ci as %+v, a WARN %v; want them read and the pending status recorded",
						state.StatusesUnread, state.Statuses["ci"], h.logged(statusesUnreadLine))
				}
				return
			}
			wantUnreadSuccess(t, h, "after a listing whose newest ci status has "+row.name)
			if warned := h.lines(statusesUnreadLine); len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["sha"] != headSHA {
				t.Fatalf("the listing is named as %v, want one WARN naming the head", warned)
			}
		})
	}
}

// A check run GitHub lists with no head_sha fails the read of the head, as a run with no id does:
// the read records a run at the head it names, so leaving one out would leave the record lacking a
// run GitHub holds, and counts the head failed. That run may be ci's own, which keeps a commit
// status from proving ci, so the read marks the head's statuses unread, durably, whatever the
// record holds: a record holding a trusted success keeps it marked, and one holding no status, or
// none at all, is marked too, so an older read cannot write a first success as read after it.
func TestACheckRunWithNoHeadFailsTheRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		record func(h *harness) *cistore.State
	}{
		{name: "a record holding a trusted success", record: func(h *harness) *cistore.State { st := h.trustedSuccessRecord(); return &st }},
		{name: "a record holding no status", record: func(h *harness) *cistore.State { st := h.completedRecord(); return &st }},
		{name: "no record", record: func(*harness) *cistore.State { return nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(statusesGrant)
			h.listHead()
			record := row.record(h)
			if record != nil {
				h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, *record)
			}
			headless := checkRun(2, "ci", "in_progress", "", githubActionsApp, "2026-11-05T03:02:00Z")
			delete(headless, "head_sha")
			h.github.setCheckRuns(gitHubRepository, headSHA, headless, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))

			h.pass()

			line := h.passLine()
			if number(t, line, "heads_failed") != 1 || number(t, line, "heads") != 0 {
				t.Fatalf("the pass line is %v, want the head failed and not read", line)
			}
			if record != nil && len(record.Statuses) != 0 {
				wantUnreadSuccess(t, h, "after a check listing with a run that names no head")
				return
			}
			state, _, ok := h.record()
			if !ok || !state.StatusesUnread || state.StatusesMarked == 0 || len(state.Statuses) != 0 {
				t.Fatalf("after a check listing with a run that names no head the record is held %v, unread %v, marked %d times, with statuses %+v; want it unread and marked, holding none",
					ok, state.StatusesUnread, state.StatusesMarked, state.Statuses)
			}
		})
	}
}

// A whole read takes the count of reads that marked the head's statuses unread before it reads
// any check evidence, not just before it lists the statuses: a newer read that finds a check run
// with no head_sha marks them unread while the older read lists the check runs, and the older
// read, landing after it with every status whole, leaves them unread, as its check runs predate
// the mark. A whole read that begins after the mark leaves them read again.
func TestAWholeReadHeldPastANewerHeadlessReadLeavesItUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(statusesGrant)
	h.listHead()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.trustedSuccessRecord())
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}
	at := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA}
	h.github.onRequest(checkRunsPath, func() {
		if _, err := markStatusesUnread(h.ctx, writer, at); err != nil {
			t.Errorf("mark the record unread as a newer headless read: %v", err)
		}
	})

	h.pass()

	wantUnreadSuccess(t, h, "after a whole read whose check runs a newer headless read's mark overtook")
	h.replica().Pass(h.ctx)
	if state, _, _ := h.record(); state.StatusesUnread || state.Statuses["ci"].State != "success" {
		t.Fatalf("after a whole read that began after the mark the record is unread %v, keeping %+v; want it read, keeping the success",
			state.StatusesUnread, state.Statuses["ci"])
	}
}

// A newer read that finds a check run with no head_sha, while an older whole read holds the head's
// first trusted success in GitHub's status answer, leaves that success unread when the older read
// writes it: the newer read marks the head whether or not its record holds a status, or exists,
// and the older read began before the mark. A complete read that begins after it, once GitHub
// lists every run with its head, leaves the success read.
func TestAHeadlessReadOvertakesAnOlderReadsFirstSuccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		record bool
	}{
		{name: "a record holding no status", record: true},
		{name: "no record"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(statusesGrant)
			h.listHead()
			if row.record {
				h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.completedRecord())
			}
			whole := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, whole)
			h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
			newer := h.replica()
			h.github.onRequest("/repos/"+gitHubRepository+"/commits/"+headSHA+"/statuses", func() {
				headless := checkRun(2, "ci", "in_progress", "", githubActionsApp, "2026-11-05T03:02:00Z")
				delete(headless, "head_sha")
				h.github.setCheckRuns(gitHubRepository, headSHA, headless, whole)
				newer.Pass(h.ctx)
				h.github.setCheckRuns(gitHubRepository, headSHA, whole)
			})

			h.pass()

			state, _, ok := h.record()
			if !ok || !state.StatusesUnread || state.Statuses["ci"].State != "success" {
				t.Fatalf("after the older read landed past the newer headless read the record is held %v, unread %v, keeping %+v; want the success written unread",
					ok, state.StatusesUnread, state.Statuses["ci"])
			}
			h.replica().Pass(h.ctx)
			if state, _, _ := h.record(); state.StatusesUnread || state.Statuses["ci"].State != "success" {
				t.Fatalf("after a complete read that began after the mark the record is unread %v, keeping %+v; want it read, keeping the success",
					state.StatusesUnread, state.Statuses["ci"])
			}
		})
	}
}

// On a first pass the read names the repository as its row does, lower-cased, until a check suite
// teaches it GitHub's spelling, under which a webhook keeps the head's record and every later whole
// read writes. A check run with no head_sha fails the read before the suites are read, so the read
// lists them to learn that spelling and marks the record under it unread, where a later whole read
// clears the mark. Where GitHub answers no suite listing either, the read marks the head under the
// row's spelling instead, which the reader of the head's records folds in, so no kept success
// proves the check.
func TestAHeadlessReadMarksTheRecordUnderGitHubsSpelling(t *testing.T) {
	t.Parallel()
	const row = "acme/widgets"
	for _, refused := range []bool{false, true} {
		name := "the suites teach GitHub's spelling"
		if refused {
			name = "GitHub refuses the suite listing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(statusesGrant)
			h.github.setRepository(row, gitHubRepository, repositoryID)
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			pull := fakePull{number: 7, sha: headSHA}
			h.putRecordAt(gitHubOwner, gitHubName, pull, h.trustedSuccessRecord())
			headless := checkRun(2, "ci", "in_progress", "", githubActionsApp, "2026-11-05T03:02:00Z")
			delete(headless, "head_sha")
			h.github.setCheckRuns(row, headSHA, headless, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
			suite["repository"] = object{"full_name": gitHubRepository}
			h.github.setCheckSuites(row, headSHA, suite)
			if refused {
				h.github.answerStatus("/repos/"+row+"/commits/"+headSHA+"/check-suites", http.StatusBadGateway)
			}
			h.seedHead(row, pull.number, pull.sha, "open", longAgo)

			h.pass()

			if number(t, h.passLine(), "heads_failed") != 1 {
				t.Fatalf("the pass line is %v, want the head failed", h.passLine())
			}
			lower := h.stateAt(row, pull.number, pull.sha)
			if refused {
				if lower == nil || !lower.StatusesUnread {
					t.Fatalf("with no suite listing the record under the row's spelling is %+v, want it marked unread", lower)
				}
				return
			}
			if lower != nil {
				t.Fatalf("the read marked a record under the row's lower-case spelling: %+v", lower)
			}
			wantUnreadSuccess(t, h, "after a headless read under the row's lower-case spelling")
		})
	}
}

// On a first pass the read lists a head's statuses under its row's lower-cased spelling, and the
// check suites then teach it GitHub's, under which the pass writes the head. The statuses it took
// are GitHub's for that head whatever spelling asked for them, so the pass records them, read,
// under GitHub's spelling, and the head is not failed.
func TestAFirstPassRecordsItsStatusesUnderTheSpellingItLearns(t *testing.T) {
	t.Parallel()
	const row = "acme/widgets"
	h := newHarness(t, verdictAppID)
	h.github.setGrant(statusesGrant)
	h.github.setRepository(row, gitHubRepository, repositoryID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	pull := fakePull{number: 7, sha: headSHA}
	h.github.setCheckRuns(row, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
	suite["repository"] = object{"full_name": gitHubRepository}
	h.github.setCheckSuites(row, headSHA, suite)
	h.github.setStatuses(row, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
	h.seedHead(row, pull.number, pull.sha, "open", longAgo)

	h.pass()

	if failed := number(t, h.passLine(), "heads_failed"); failed != 0 {
		t.Fatalf("the pass line is %v, want no head failed", h.passLine())
	}
	state := h.stateAt(gitHubRepository, pull.number, pull.sha)
	if state == nil || state.StatusesUnread || state.Statuses["ci"].State != "success" || state.Statuses["ci"].CreatorID != 4242 {
		t.Fatalf("the record under GitHub's spelling is %+v, want ci's trusted success, read", state)
	}
}

// A read request names the head as the listener's record of it spells the repository, here the
// row's lower-cased spelling, and the verify loop's read writes under that name, though GitHub's
// suites name the repository otherwise, where a webhook keeps a record whose statuses are read. The
// read orders its status write by the count of the record it writes, as it found it when it began:
// a newer read that finds a check run with no head_sha, and no suite listing to learn GitHub's
// spelling from, marks the lower-cased record while GitHub answers the older read's status
// listing, and the older read, landing after it, leaves that record unread, so the records of the
// head together prove no check by a status. A whole read that begins after the mark leaves it
// read again.
func TestARequestedReadOrdersItsStatusWriteByTheRecordItWrites(t *testing.T) {
	t.Parallel()
	const row = "acme/widgets"
	h := newHarness(t, verdictAppID)
	h.github.setGrant(statusesGrant)
	h.github.setRepository(row, gitHubRepository, repositoryID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	pull := fakePull{number: 7, sha: headSHA}
	h.seedHead(row, pull.number, pull.sha, "open", longAgo)
	canonical := h.trustedSuccessRecord()
	canonical.StatusesMarked = 1
	h.putRecordAt(gitHubOwner, gitHubName, pull, canonical)
	whole := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	h.github.setCheckRuns(row, headSHA, whole)
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
	suite["repository"] = object{"full_name": gitHubRepository}
	h.github.setCheckSuites(row, headSHA, suite)
	h.github.setStatuses(row, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
	asked := contracts.CIHead{Owner: "acme", Repo: "widgets", Number: pullNumber, SHA: headSHA}
	suitesPath := "/repos/" + row + "/commits/" + headSHA + "/check-suites"
	newer := h.replica()
	h.github.onRequest("/repos/"+row+"/commits/"+headSHA+"/statuses", func() {
		headless := checkRun(2, "ci", "in_progress", "", githubActionsApp, "2026-11-05T03:02:00Z")
		delete(headless, "head_sha")
		h.github.setCheckRuns(row, headSHA, headless, whole)
		h.github.answerStatus(suitesPath, http.StatusBadGateway)
		newer.Verify(h.ctx)
		h.github.answerStatus(suitesPath, 0)
		h.github.setCheckRuns(row, headSHA, whole)
	})
	h.writeReadRequestOf(asked)

	h.verifyPass()

	lower := h.stateAt(row, pull.number, pull.sha)
	if lower == nil || !lower.StatusesUnread || lower.Statuses["ci"].State != "success" {
		t.Fatalf("after the older requested read landed past the newer headless read the lower-cased record is %+v; want it unread, holding the success", lower)
	}
	held := h.stateAt(gitHubRepository, pull.number, pull.sha)
	if held == nil || !cistore.MergeStates(*held, *lower).StatusesUnread {
		t.Fatal("the head's records together read their statuses, so a trusted success proves its check; want them unread")
	}

	// The harness's own verify loop lists read requests once a ReadRequestInterval; a replica that
	// has listed none lists them at once.
	h.writeReadRequestOf(asked)
	h.replica().Verify(h.ctx)
	if lower := h.stateAt(row, pull.number, pull.sha); lower == nil || lower.StatusesUnread {
		t.Fatalf("after a requested read that began after the mark the lower-cased record is %+v, want it read", lower)
	}
}

// A whole read that began before a newer read marked the head's statuses unread, and lands after
// it, leaves them unread: the newer read found a status the record lacks, or could take none,
// after the older one began, so the older read's whole listing does not show the record complete.
// The newer read here marks the record while GitHub answers the older read's status listing.
func TestAWholeReadHeldPastANewerUnreadMarkLeavesItUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(statusesGrant)
	h.listHead()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.trustedSuccessRecord())
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "success", trustedSuccessAt, "ci-bot[bot]", 4242))
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}
	at := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA}
	h.github.onRequest("/repos/"+gitHubRepository+"/commits/"+headSHA+"/statuses", func() {
		if _, err := markStatusesUnread(h.ctx, writer, at); err != nil {
			t.Errorf("mark the record unread as a newer read: %v", err)
		}
	})

	h.pass()

	wantUnreadSuccess(t, h, "after a whole read that a newer read's mark overtook")
}

// A read whose token no longer holds Commit statuses takes none of them, so a record that holds
// statuses from an earlier read is marked unread and the trusted success it kept proves nothing.
// The control is a record that holds no status, which a token that never held Commit statuses
// leaves read.
func TestATokenWithoutCommitStatusesLeavesAStatusRecordUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		statuses bool
	}{
		{name: "a record holding a trusted success", statuses: true},
		{name: "a record holding no status"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"})
			h.listHead()
			record := h.completedRecord()
			if row.statuses {
				record = h.trustedSuccessRecord()
			}
			h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, record)
			h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "pending", newerPendingAt, "ci-bot[bot]", 4242))

			h.pass()

			if line := h.passLine(); number(t, line, "heads_failed") != 0 || number(t, line, "heads") != 1 {
				t.Fatalf("the pass line is %v, want the head read and nothing failed", line)
			}
			if row.statuses {
				wantUnreadSuccess(t, h, "after a read whose token holds no Commit statuses")
				return
			}
			if state, _, _ := h.record(); state.StatusesUnread || len(state.Statuses) != 0 {
				t.Fatalf("a read whose token never held Commit statuses left the record unread %v with statuses %+v; want it read with none",
					state.StatusesUnread, state.Statuses)
			}
		})
	}
}
