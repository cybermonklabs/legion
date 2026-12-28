package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// webhookBody is one GitHub webhook body carrying payload as its event, with the repository and
// the pull request GitHub names for it: the delivery the listener would have had.
func webhookBody(event string, payload object) string {
	return webhookFor(event, payload, 7)
}

// webhookFor is webhookBody for a run of pull request number.
func webhookFor(event string, payload object, number int64) string {
	// The webhook attributes the object to its pull request as GitHub's own delivery does; a
	// listing carries no such field, which is why a read takes the number from the pull request
	// whose head it reads. It is no part of the observation either body maps to.
	attributed := object{"pull_requests": []any{object{"number": number}}}
	for key, value := range payload {
		attributed[key] = value
	}
	body, err := json.Marshal(object{
		"action": "completed",
		event:    attributed,
		"sender": object{"login": "ci", "type": "Bot"},
		"repository": object{
			"name":           gitHubName,
			"owner":          object{"login": gitHubOwner},
			"full_name":      gitHubRepository,
			"default_branch": "main",
		},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// unfinished is a run GitHub has not finished, as its listing answers it: completed_at stays null
// until a run ends, so the run is timed by its start.
func unfinished(run object) object {
	delete(run, "completed_at")
	return run
}

// failingWriter is a CI record writer with its first writes of check runs made to fail, so a
// test can see what a read does with a head whose observations did not land: NATS refusing a
// write, or a connection gone while the pass ran. Every other call goes to the writer it wraps,
// which is the listener's own bucket.
type failingWriter struct {
	Writer

	mu      sync.Mutex
	records int
}

func (w *failingWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	w.mu.Lock()
	failing := w.records > 0
	if failing {
		w.records--
	}
	w.mu.Unlock()
	if failing {
		return false, errors.New("the CI record store refused the write")
	}
	return w.Writer.RecordHeadRuns(ctx, head, observations)
}

// failWrites makes the pass and the verify loop bind a writer whose first records writes of check
// runs fail. Every pass binds its writer through Open, so the wrapping goes around Open.
func (h *harness) failWrites(records int) *failingWriter {
	h.t.Helper()
	failing := &failingWriter{records: records}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		failing.Writer = bound
		return failing, nil
	}
	return failing
}

// readRecorder is a githubreads.Recorder that keeps each attempt it is handed, in the order the
// passes recorded them, so a test reads what a pass gave GET /healthz to answer.
type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

// recordedRead is one attempt a readRecorder was handed.
type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	cause     string
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, cause string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, cause: cause})
	return nil
}

// take answers the attempts recorded since the last take, and forgets them.
func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

// Beside a listener that marks records (besideAListenerThatMarksRecords), an open head an event
// moved, which no webhook reached, is read once its grace has run out and settles: the pass finds
// no record in the CI bucket, reads GitHub's own listings of the head, and records the completed
// runs and the completed Actions suite, but not another App's suite. No webhook writes that record,
// so the head is left unread for a read after a wait, and the pass after it, inside the wait, holds
// it and reads nothing. The control is a pass that forgets the wait, which reads the head again at once.
func TestAPassReadsAnUnreadHeadNoWebhookReachedAndItSettles(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "failure", otherApp, "2026-11-05T03:01:00Z"),
		checkRun(2, "pr-title", "completed", "success", otherApp, "2026-11-05T03:01:10Z"),
	)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-05T03:01:20Z"),
		checkSuite(901, "completed", "success", otherApp, "2026-11-05T03:01:30Z"),
	)
	settlements := h.subscribe()

	h.pass()

	settled := h.settlement(settlements, "after the pass")
	if settled.Number != pullNumber || settled.SHA != headSHA {
		t.Fatalf("the settlement is of %s at %s, want %s at %s", settled.Number, settled.SHA, pullNumber, headSHA)
	}
	if settled.Failed.Count != 1 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "ci-ok" {
		t.Fatalf("settlement = %+v, want ci-ok among its failing checks", settled)
	}
	requireActionsSuiteOnly(t, h, "900", "901")
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a head whose record no webhook writes is stamped read at %q", read)
	}
	line := h.passLine()
	if number(t, line, "heads_unread") != 1 || number(t, line, "heads") != 1 || number(t, line, "records") != 1 || number(t, line, "requests") != 2 {
		t.Fatalf("the pass line is %v, want one unread head taken up, read in two requests and its record changed", line)
	}

	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("the pass after the head was taken up sent GitHub %d requests, want none: %+v", more, h.github.received()[sent:])
	}
	if line := h.passLine(); number(t, line, "heads_unread") != 0 || number(t, line, "heads_held") != 1 {
		t.Fatalf("the pass inside the wait took up %v heads and held %v, want none taken up and one held", line["heads_unread"], line["heads_held"])
	}
}

// A head whose webhooks made its record is stamped read with no GitHub call at all: the record is
// the webhooks' answer, and a read of it is the listener's to ask for if it holds the head on a
// run whose end may be lost (cistore's read requests). The control is a head with no record beside
// it, which the same pass does read.
func TestAPassStampsAHeadItsWebhooksRecordedWithNoGitHubRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	recorded, unrecorded := head(51), head(52)
	h.listHeads(recorded, unrecorded)
	run := atHead(gitHubRepository, recorded.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, recorded.number), "d1")
	h.github.setCheckRuns(gitHubRepository, unrecorded.sha, atHead(gitHubRepository, unrecorded.sha, checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	if state := h.stateAt(gitHubRepository, recorded.number, recorded.sha); state == nil {
		t.Fatal("the webhook left the head no record")
	}

	h.pass()

	if asked := h.github.sincePath(0, runsOf(recorded)); len(asked) != 0 {
		t.Fatalf("the pass read the check runs of the head its webhooks recorded: %+v", asked)
	}
	if asked := h.github.sincePath(0, runsOf(unrecorded)); len(asked) != 1 {
		t.Fatalf("the pass read the check runs of the head with no record %d times, want once", len(asked))
	}
	if read := h.ciReadSHA(gitHubRepository, recorded.number); read != recorded.sha {
		t.Fatalf("the head its webhooks recorded is stamped read at %q, want %q", read, recorded.sha)
	}
	if read := h.ciReadSHA(gitHubRepository, unrecorded.number); read != "" {
		t.Fatalf("the head whose record only the pass's read wrote is stamped read at %q, want it read again on the wait", read)
	}
	if line := h.passLine(); number(t, line, "heads_unread") != 2 || number(t, line, "heads_recorded") != 1 || number(t, line, "heads") != 1 {
		t.Fatalf("the pass line is %v, want two heads taken up, one recorded already and one read", line)
	}
}

// A head is taken up only once its event is UnreadGrace old, so its own webhooks have reached the
// listener first: a head whose event is moments old is neither taken up nor stamped.
func TestAPassTakesUpAnOpenHeadOnlyOnceItsGraceHasRunOutAndOnlyAtANewCommit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	fresh, closed, merged := head(61), head(62), head(63)
	pushed := head(64)
	for _, pull := range []fakePull{fresh, pushed} {
		run := atHead(gitHubRepository, pull.sha, checkRun(pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
		h.post("check_run", webhookFor("check_run", run, fresh.number), fmt.Sprintf("d%d", pull.number))
	}
	// Both sides of the ten-minute grace are the database's clock: the pass judges an event's age
	// by its now() (headsQueryOrder), and each event below is read from that same now(), the fresh
	// one at it and each one past the grace an hour more than UnreadGrace before it. So the test
	// judges no moment of its own clock against another clock.
	justNow := h.databaseTime(0)
	pastGrace := h.databaseTime(UnreadGrace + time.Hour)
	h.seedHead(gitHubRepository, fresh.number, fresh.sha, "open", justNow)
	h.seedHead(gitHubRepository, closed.number, closed.sha, "closed", pastGrace)
	h.seedHead(gitHubRepository, merged.number, merged.sha, "merged", pastGrace)

	h.pass()

	if sent := h.github.count(); sent != 0 {
		t.Fatalf("the pass sent GitHub %d requests for a head inside its grace, a closed and a merged one: %+v", sent, h.github.received())
	}
	if read := h.ciReadSHA(gitHubRepository, fresh.number); read != "" {
		t.Fatalf("a head inside its grace is stamped read at %s", read)
	}

	// The grace runs out. An older event's write is refused as stale (UpsertPullRequestHead keeps
	// the newest event), so the row's event is moved back as time passing would.
	if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set event_at = $3 where repo = $1 and number = $2`,
		gitHubRepository, fresh.number, pastGrace); err != nil {
		t.Fatalf("move the head's event back past its grace: %v", err)
	}
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, fresh.number); read != fresh.sha {
		t.Fatalf("the head past its grace is stamped read at %q, want %q", read, fresh.sha)
	}
	if line := h.passLine(); number(t, line, "heads_unread") != 1 {
		t.Fatalf("the pass past the grace took up %v heads, want one", line["heads_unread"])
	}

	// The pull request is pushed to: a new head commit is unread again. Its event is a minute after
	// the row's, so the write is the newer and applies, and it is still past the grace.
	h.seedHead(gitHubRepository, fresh.number, pushed.sha, "open", pastGrace.Add(time.Minute))
	if read := h.ciReadSHA(gitHubRepository, fresh.number); read != "" {
		t.Fatalf("the head write kept the old CI read stamp %q, want it cleared", read)
	}
	h.pass()
	if line := h.passLine(); number(t, line, "heads_unread") != 1 || number(t, line, "heads_recorded") != 1 {
		t.Fatalf("the pass after the push is %v, want the new head commit taken up and found recorded", line)
	}
	if read := h.ciReadSHA(gitHubRepository, fresh.number); read != pushed.sha {
		t.Fatalf("the new head is stamped read at %q, want %q", read, pushed.sha)
	}
}

// A read of an unread head records by the record's own rules, which every read shares (record):
// a run GitHub has not finished holds the head. The read records completed Actions suites,
// not queued suites or suites of another App. It drops untrusted verdict checks and records
// commit statuses if the token can read them. No webhook writes the record, so the head
// stays unread for the next pass and the pass counts it as waiting.
func TestAReadOfAnUnreadHeadKeepsTheRecordsRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "build", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
		unfinished(checkRun(2, "deploy", "in_progress", "", otherApp, "2026-11-05T03:02:00Z")),
		checkRun(3, "tester", "completed", "success", otherApp, "2026-11-05T03:03:00Z"),
	)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "queued", "", githubActionsApp, "2026-11-05T03:00:00Z"),
		checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(902, "completed", "success", otherApp, "2026-11-05T03:01:10Z"),
	)
	h.github.setStatuses(gitHubRepository, headSHA,
		object{"id": 1, "context": "ci", "state": "failure", "created_at": "2026-11-05T03:01:30Z", "target_url": "https://example.invalid/ci", "description": "red"},
		object{"id": 2, "context": "local/lint", "state": "pending", "created_at": "2026-11-05T03:01:40Z"},
	)
	settlements := h.subscribe()

	h.pass()

	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if got := state.Checks["deploy"]; got.Status != "in_progress" {
		t.Fatalf("the record holds deploy as %+v, want in_progress", got)
	}
	if _, held := state.Checks["tester"]; held {
		t.Fatalf("the record holds the tester verdict another App created: %+v", state.Checks)
	}
	if _, held := state.Suites["900"]; held {
		t.Fatalf("the record holds the suite that has not completed: %+v", state.Suites)
	}
	if _, held := state.Suites["901"]; !held {
		t.Fatalf("the record lacks the completed Actions suite: %+v", state.Suites)
	}
	if _, held := state.Suites["902"]; held {
		t.Fatalf("the record holds a completed suite of another App: %+v", state.Suites)
	}
	if got := state.Statuses["ci"]; got.State != "failure" {
		t.Fatalf("the record holds the ci status as %+v, want failure", got)
	}
	if _, held := state.Statuses["local/lint"]; held {
		t.Fatalf("the record holds a pending status: %+v", state.Statuses)
	}
	h.noSettlement(settlements, "while the record holds a running deploy")
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a head whose record no webhook writes is stamped read at %q", read)
	}
	if line := h.passLine(); number(t, line, "heads_waiting") != 1 {
		t.Fatalf("the pass line is %v, want the head waiting", line)
	}
}

// A read whose write of the runs did not land leaves the head unread and writes nothing more of
// it, no suite: a suite written alone would re-arm a record that lacks the runs GitHub holds. A
// pass before the verify loop's wait passes reads nothing of it; the pass after it, whose write
// lands, records the head whole and it settles. The control is a pass that ignored the failed
// write, which would count the head waiting on the unrecorded wait rather than failed.
func TestARunWriteThatDidNotLandLeavesTheHeadUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(901, "completed", "success", otherApp, "2026-11-05T03:01:10Z"),
	)
	h.failWrites(1)

	h.pass()

	if _, _, ok := h.record(); ok {
		t.Fatal("a pass whose run write failed left the head a record: a suite was written without the runs")
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a head whose write failed is stamped read at %s", read)
	}
	if line := h.passLine(); number(t, line, "heads_failed") != 1 {
		t.Fatalf("the pass line is %v, want the head counted failed", line)
	}

	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("a pass inside the wait sent GitHub %d requests for the head whose write failed", more)
	}
	settlements := h.subscribe()
	advance(verifyRetryAfter(1))
	h.pass()
	h.settlement(settlements, "after the pass whose write landed")
	requireActionsSuiteOnly(t, h, "900", "901")
	if line := h.passLine(); number(t, line, "heads_failed") != 0 || number(t, line, "records") != 1 {
		t.Fatalf("the pass whose write landed is %v, want the head's record written and nothing failed", line)
	}
}

func requireActionsSuiteOnly(t *testing.T, h *harness, actions, other string) {
	t.Helper()
	state, _, ok := h.record()
	if !ok {
		t.Fatal("the pass left no record")
	}
	if _, held := state.Suites[actions]; !held {
		t.Fatalf("the record lacks the completed Actions suite %s: %+v", actions, state.Suites)
	}
	if _, held := state.Suites[other]; held {
		t.Fatalf("the record holds completed suite %s of another App: %+v", other, state.Suites)
	}
}

// A read GitHub gave up on (a 502) leaves the head unread, and one no later read mends (a 404 of
// the commit) gives the head up: it is stamped, named at WARN and counted, so it does not hold the
// front of every pass. Both are failures of the pass's attempt (githubreads). The head GitHub
// answered 502 for is read once, then by no pass until the verify loop's wait after one failure
// has passed, and then read again and recorded. The passes run beside a listener that marks
// records (besideAListenerThatMarksRecords).
func TestAReadGitHubFailedIsLeftUnreadAndOneItRefusesIsGivenUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	reads := &readRecorder{}
	h.reconciler.GitHubReads = reads.record
	gaveUp, refused := head(71), head(72)
	h.listHeads(gaveUp, refused)
	h.github.setCheckRuns(gitHubRepository, gaveUp.sha, atHead(gitHubRepository, gaveUp.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.github.failNext(runsOf(gaveUp))
	h.github.answerStatus(runsOf(refused), http.StatusNotFound)

	h.pass()

	if read := h.ciReadSHA(gitHubRepository, gaveUp.number); read != "" {
		t.Fatalf("the head GitHub answered 502 for is stamped read at %s, want it unread for the next pass", read)
	}
	if read := h.ciReadSHA(gitHubRepository, refused.number); read != refused.sha {
		t.Fatalf("the head GitHub answered 404 for is stamped read at %q, want %q: no later read mends it", read, refused.sha)
	}
	line := h.passLine()
	if number(t, line, "heads_failed") != 1 || number(t, line, "heads_given_up") != 1 {
		t.Fatalf("the pass line is %v, want one head failed and one given up", line)
	}
	if !h.logged("ci reconcile gave up a head") {
		t.Fatalf("the head given up is named at no line:\n%s", h.logs.String())
	}
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.CIReconcile || got[0].succeeded || !strings.Contains(got[0].cause, "502") {
		t.Fatalf("the pass recorded %+v, want one failed attempt whose cause is the 502", got)
	}

	advance(verifyRetryAfter(1) - time.Second)
	h.pass()
	if asked := h.github.sincePath(0, runsOf(gaveUp)); len(asked) != 1 {
		t.Fatalf("the head GitHub answered 502 for was read %d times before its wait passed, want once", len(asked))
	}
	if line := h.passLine(); number(t, line, "heads_held") != 1 || number(t, line, "heads_unread") != 0 {
		t.Fatalf("the pass line inside the wait is %v, want the head held and none taken up", line)
	}
	reads.take()

	advance(time.Second)
	h.pass()
	if asked := h.github.sincePath(0, runsOf(gaveUp)); len(asked) != 2 {
		t.Fatalf("the head GitHub answered 502 for was read %d times once its wait passed, want twice", len(asked))
	}
	if state := h.stateAt(gitHubRepository, gaveUp.number, gaveUp.sha); state == nil || len(state.Checks) != 1 {
		t.Fatalf("the pass after the wait left the head GitHub answered the record %+v, want its one run", state)
	}
	if got := reads.take(); len(got) != 1 || !got[0].succeeded {
		t.Fatalf("the pass GitHub answered recorded %+v, want one succeeded attempt", got)
	}
}

// A limit already in force on the App ends a pass before it sends GitHub anything, and leaves the
// unread head unread.
func TestALimitInForceEndsThePassBeforeItReadsGitHub(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record a limit on the App: %v", err)
	}

	h.pass()

	if sent := h.github.count(); sent != 0 {
		t.Fatalf("the pass sent GitHub %d requests under a limit in force: %+v", sent, h.github.received())
	}
	if line := h.passLine(); line["rate_limited"] != true || line["rate_limit_scope"] != githubapp.AppScope {
		t.Fatalf("the pass line is %v, want it rate-limited on app", line)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a pass a limit ended stamped the head read at %s", read)
	}
}

// Beside a listener that marks records (besideAListenerThatMarksRecords), a fork's head whose CI
// starts late -- a workflow waiting for a person to approve the run -- has no record (its webhooks
// name no pull request), and its first read finds what GitHub answers for that case: no check run
// and GitHub Actions' suite 900, completed, concluded action_required, with no run
// (latest_check_runs_count 0) and no pull request listed. The read records the suite, which holds
// the head (cistore's suiteHolds), so the record waits on an end, and the pass leaves the head
// unread rather than stamping it, holds it out of the passes inside UnrecordedRetry, and reads it
// again once the wait has passed; GitHub then holds a completed run beside the approved suite,
// completed with success and still listing no pull request, which that read records, and the head
// settles. It stays unread, read again on the doubled wait, since no webhook writes its record and
// GitHub's answer names no pull request. The control is a stamp after any read that landed, under
// which no later pass reads the head and no run reaches the record.
func TestAForkHeadWhoseFirstReadFindsNoRunIsReadAgainAfterAWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	settlements := h.subscribe()
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-05T03:01:00Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{}
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting)

	h.pass()

	if state, _, ok := h.record(); !ok || state.Suites["900"].Conclusion != "action_required" || len(state.Checks) != 0 {
		t.Fatalf("the record the first read made is %+v (held %t), want suite 900 concluded action_required and no check", state, ok)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a head whose record waits for a person to approve its run is stamped read at %s", read)
	}
	if line := h.passLine(); number(t, line, "heads_waiting") != 1 {
		t.Fatalf("the pass line is %v, want the head counted waiting", line)
	}

	advance(UnrecordedRetry / 2)
	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("a pass inside the wait sent GitHub %d requests for the waiting head", more)
	}
	if line := h.passLine(); number(t, line, "heads_held") != 1 {
		t.Fatalf("the pass line inside the wait is %v, want the head held", line)
	}

	// The person approves the run and it completes.
	approved := checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z")
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T04:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, approved)
	advance(UnrecordedRetry / 2)
	h.pass()

	if settled := h.settlement(settlements, "after the pass that read the late run"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a fork head is stamped read at %q after its late run was recorded, want it read again on the wait", read)
	}
	advance(2*UnrecordedRetry - time.Second)
	sent = h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("a pass inside the doubled wait sent GitHub %d requests", more)
	}
}

// Beside a listener that marks records (besideAListenerThatMarksRecords), a head no webhook reached
// whose read finds a check run GitHub has not finished is recorded and left unread: no webhook has
// marked its record (cistore's State.Webhook), so no webhook will write the run's end, and the
// listener asks no read of it. A pass inside the wait sends GitHub nothing; the pass after it reads
// the head again, finds the run ended, and the head settles. It is still not stamped, since no
// webhook has marked its record yet. The control is a pass that stamps a head once its record holds
// a check run, under which the run's end never reaches the record.
func TestAHeadWhoseRecordNoWebhookWritesIsReadAgainOnThePassesWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	settlements := h.subscribe()
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "ci-ok", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()

	h.noSettlement(settlements, "while the run is unfinished")
	if state, _, ok := h.record(); !ok || state.Webhook {
		t.Fatalf("the record the read made is %+v (held %t), want it without the webhook mark", state, ok)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a head whose record no webhook writes is stamped read at %q", read)
	}
	advance(UnrecordedRetry - time.Second)
	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("a pass inside the wait sent GitHub %d requests", more)
	}

	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T05:01:00Z"))
	advance(time.Second)
	h.pass()
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a settled head whose record no webhook writes is stamped read at %q, want it read again on the wait", read)
	}
}

// A fork head's first read records a red run; a person reruns the job and GitHub then holds it
// green. Nothing tells the listener: the rerun's webhooks name no pull request. The pass reads the
// head again on its own wait, records the green rerun, and the head settles again, green. The
// control is a pass that stamps a head once its record holds a check run, under which no later
// pass reads it and the head stays red.
func TestAForkHeadsRerunReachesTheRecordAtThePassesNextRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "test", "completed", "failure", otherApp, "2026-11-05T03:01:00Z"))

	h.pass()

	if settled := h.settlement(settlements, "after the first read"); settled.Failed.Count != 1 {
		t.Fatalf("settlement = %+v, want test failing", settled)
	}
	// The rerun: a new run of the same name, green.
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(2, "test", "completed", "success", otherApp, "2026-11-05T04:01:00Z"))
	advance(UnrecordedRetry)
	h.pass()

	settled := h.settlement(settlements, "after the read that followed the rerun")
	if settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want the rerun's test passing", settled)
	}
}

// Beside a listener that marks records, a head open at deploy whose record was written without the
// webhook mark, holding a red check run, is read rather than stamped from the record: no webhook of
// this release has said that webhooks keep it, so it may be a fork head's that only Dispatch's
// reads change. The read brings the green rerun GitHub holds now, and GitHub lists on that run the
// pull request of the head's own repository, so every later check run of the head reaches the
// listener as a webhook of that repository attributed to its pull request. With the record waiting
// on no end, the pass stamps the head from its read, with the record's expiry as its deadline,
// though the record stays unmarked, counts it answered rather than waiting, names the stamp at
// INFO, and the pass after UnrecordedRetry sends GitHub nothing. The control is main's rule, that
// only a record a webhook marked lets the pass stamp a head it read, under which the head stays
// unread and is read again after the wait.
func TestAHeadWhoseUnmarkedRecordItsReadNamesIsStampedAndNotReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"test": {Name: "test", CheckRunID: 1, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA,
		listsPulls(checkRun(2, "test", "completed", "success", otherApp, "2026-11-05T04:01:00Z"), gitHubRepository, 7))

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the pass read the check runs of the head with an unmarked record %d times, want once", len(asked))
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Webhook {
		t.Fatalf("the record after the read is %+v (held %t), want the green rerun and no webhook mark", state, ok)
	}
	if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the head whose read named its pull request is %+v, want it stamped at %s with its record's expiry an hour on", row, headSHA)
	}
	if line := h.passLine(); number(t, line, "heads_answered") != 1 || number(t, line, "heads_waiting") != 0 {
		t.Fatalf("the pass line is %v, want the head counted answered and none waiting", line)
	}
	wantStampLines(t, h, map[int64]string{7: "names_pull_request"})

	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("the pass after the wait sent GitHub %d requests, want none: %+v", more, h.github.received()[sent:])
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("the head stamped from its read is stamped at %q after the next pass, want %q", read, headSHA)
	}
}

// Where a pass's read of a head whose CI still runs lands decides whether the head is stamped.
// Beside a listener that marks records, a head has a marked record of ci-ok's run 1, finished, and
// an unmarked record of its run runningRunID in progress under the other spelling of the
// repository's name, and GitHub still lists that run in progress. The look before the read
// (cistore's CarriesHead) answers the head uncarried, since the settler's fold holds the run in
// progress and neither record is one the listener asks a read of, so the pass reads the head's
// check runs once and writes what GitHub answered under the name GitHub gives the repository. Where
// the unmarked record is under that name, the read lands in it, which stays unmarked, and the head
// is left unread to read again. Where the marked record is, the read writes the running run into
// it, a marked record that waits on an end, which the listener asks reads of, and the head is
// stamped. The control is a look that folds nothing, which stamps both heads with no read.
func TestAReadOfAHeadWhoseRunStillRunsIsStampedOnlyWhereItLandsInAMarkedRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// marked and unmarked are the owner and name the marked record of the finished run and the
		// unmarked record of the running run are keyed under.
		marked, unmarked [2]string
		stamped          bool
	}{
		{"the unmarked record under GitHub's name", [2]string{rowOwner, rowName}, [2]string{gitHubOwner, gitHubName}, false},
		{"the marked record under GitHub's name", [2]string{gitHubOwner, gitHubName}, [2]string{rowOwner, rowName}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			pull := head(312)
			h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
			h.putRecordAt(row.marked[0], row.marked[1], pull, h.marked(h.completedRecord()))
			h.putRecordAt(row.unmarked[0], row.unmarked[1], pull, h.runningRecord())
			h.github.setCheckRuns(gitHubRepository, pull.sha, unfinished(atHead(gitHubRepository, pull.sha,
				checkRun(runningRunID, "ci-ok", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))))

			from := h.github.count()
			h.pass()

			if asked := len(h.github.sincePath(from, runsOf(pull))); asked != 1 {
				t.Errorf("the pass read the check runs of the head whose finished marked record hides a running run %d times, want once", asked)
			}
			landed := h.stateAt(gitHubRepository, pull.number, pull.sha)
			if landed == nil || landed.Webhook != row.stamped || landed.Checks["ci-ok"].CheckRunID != runningRunID || landed.Checks["ci-ok"].Status != "in_progress" {
				t.Errorf("the record under GitHub's name after the read is %+v, want run %d in progress, marked %t", landed, runningRunID, row.stamped)
			}
			want := ""
			if row.stamped {
				want = pull.sha
			}
			if read := h.ciReadSHA(gitHubRepository, pull.number); read != want {
				t.Errorf("the head is stamped read at %q after the read, want %q", read, want)
			}
		})
	}
}

// githubActionsApp is GitHub Actions' own App id, which its check suites carry.
const githubActionsApp = 15368

// GitHub's answer for a fork's pull request whose workflow waits for a person to approve it:
// GitHub Actions' suite completed with the conclusion action_required, no run
// (latest_check_runs_count 0) and no pull request listed, beside a workflow that needed no approval
// and passed. The pass records both, and the record holds the head (cistore's suiteHolds), so no
// settlement is published, green or otherwise. No webhook writes a fork head's record, so the pass
// reads the head again on its own wait; once the person approves and GitHub holds the approved
// suite's failed run, that read writes it, and the head settles red, naming the failure. The
// control is a hold rule that holds no completed suite, under which the first pass publishes a
// green settlement.
func TestAWorkflowRunWaitingForApprovalHoldsTheHeadUntilItsRunIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{}
	lint := checkRun(1, "lint", "completed", "success", otherApp, "2026-11-30T05:33:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, lint)
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting, ran)

	h.pass()

	h.noSettlement(settlements, "while a workflow run waits for approval")
	state, _, ok := h.record()
	if !ok || state.Suites["900"].Conclusion != "action_required" {
		t.Fatalf("the record holds the suites %+v, want suite 900 waiting for approval", state.Suites)
	}

	// The person approves the run; GitHub runs the suite, and its job fails.
	approved := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-30T06:10:00Z")
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, lint, checkRun(2, "test", "completed", "failure", otherApp, "2026-11-30T06:09:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, approved, ran)
	advance(UnrecordedRetry)
	h.pass()

	settled := h.settlement(settlements, "after the read that followed the approval")
	if settled.Failed.Count != 1 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "test" {
		t.Fatalf("settlement = %+v, want the approved suite's test run failing", settled)
	}
}

// GitHub's answer for a head in the pull request's own repository where a bot's review started a
// workflow that waits for approval nobody gives: GitHub Actions' suite completed with the
// conclusion action_required and no run, listing its pull request, beside a workflow that ran and
// passed.
// With ENVOY_CI_VERIFY on, as in production, the verify read before the announcement records that
// suite, and the head settles green on the run that passed: the suite lists its pull request, so it
// holds nothing. The control is a hold that ignores the pull request GitHub listed, under which
// the head never settles.
func TestASameRepositoryHeadsBotReviewWaitDoesNotHoldItsSettlement(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{object{"number": float64(7)}}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{object{"number": float64(7)}}
	lint := checkRun(1, "lint", "completed", "success", otherApp, "2026-11-30T05:33:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, lint)
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting, ran)
	h.post("check_run", webhookBody("check_run", lint), "d1")

	settled := h.settleThroughVerify(settlements)

	if settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want lint passed", settled)
	}
	if state, _, ok := h.record(); !ok || state.Suites["900"].Conclusion != "action_required" {
		t.Fatalf("the record holds the suites %+v, want the verify read to have recorded suite 900", state.Suites)
	}
}

// A head no webhook recorded whose read has more check runs than the record's bound is written as
// an empty record marked overflowed (cistore's write), which carries its head (CarriesHead): no
// later read mends an overflow, so the pass stamps the head and reads it no more. The control is a
// CarriesHead that leaves out the overflow, under which the pass leaves the head unread and reads
// it again at each wait, each read refused as the first was.
func TestAHeadWhoseReadPassesTheRecordBoundIsStampedAndNotReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	// Job names at the envelope text cap, in a character that costs six bytes in the record: 60 of
	// them pass the record's 384 KiB bound.
	runs := make([]object, 0, 60)
	longName := strings.Repeat("<", 2044)
	for i := range 60 {
		runs = append(runs, checkRun(int64(1000+i), fmt.Sprintf("%s%04d", longName, i), "completed", "success", otherApp, "2026-11-30T05:33:00Z"))
	}
	h.github.setCheckRuns(gitHubRepository, headSHA, runs...)

	h.pass()

	if state, _, ok := h.record(); !ok || !state.Overflowed {
		t.Fatalf("the record after a read past its bound is %+v (held %t), want it marked overflowed", state, ok)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("a head whose record overflowed is stamped read at %q, want %q", read, headSHA)
	}
	advance(UnrecordedRetryMax)
	sent := h.github.count()
	h.pass()
	if more := h.github.count() - sent; more != 0 {
		t.Fatalf("a pass after the overflowed head was stamped sent GitHub %d requests", more)
	}
}

// The verify loop's reads of the listener's read requests count under the verify loop's caller
// kind (verifyCaller), as its answers to verify requests do, apart from the pass's own reads
// (ci_reconcile), so the rate reading and the GitHub series on /metrics say what the verify loop
// costs. The control is the same read untagged, whose calls count as other.
func TestReadRequestCallsCountUnderTheCIVerifyCallerKind(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	// The counter judges each window by the reset the stand-in names, stamped from the stand-in's
	// clock: on the wall clock that reset is long past, and the counter would count no call.
	counter := githubrate.NewCounterWithClock(h.github.clock.Now)
	h.github.countable = true
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateCounter(counter))
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})

	h.verifyPass()

	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the read request was not answered: %+v", listed)
	}
	core, _ := counter.Own(strconv.FormatInt(h.github.installationID(), 10))
	if core[VerifyCaller] != 2 || core[githubrate.Other] != 0 {
		t.Fatalf("the read request's calls counted %v, want its two reads (check runs, check suites) under %s and none under %s",
			core, VerifyCaller, githubrate.Other)
	}
}

// A row can be stored under a lower-cased name (a read-through keys its rows by the repository a
// check's issue resolves to, which Dispatch stores lowercased), while CI records use GitHub's
// spelling. With no webhook record, the first pass must read GitHub and learn the spelling from a
// check suite's repository.full_name. The next head has no suite that teaches a name: its GitHub
// read and record write must reuse the spelling learned by the first pass.
func TestAPassKeysRecordsByTheNameGitHubGivesTheRepository(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	const row = "acme/widgets"
	h.github.setRepository(row, gitHubRepository, repositoryID)
	// GitHub answers a repository under either spelling; the fake answers the names it holds.
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	first, second := head(81), head(82)
	for _, pull := range []fakePull{first, second} {
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha,
			checkRun(pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	}
	// The first head has no webhook record, so the pass must read GitHub and learn its case.
	h.github.setCheckRuns(row, first.sha, atHead(gitHubRepository, first.sha,
		checkRun(first.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	suite := checkSuite(900+first.number, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
	suite["repository"] = object{"full_name": gitHubRepository}
	h.github.setCheckSuites(row, first.sha, suite)
	h.seedHead(row, first.number, first.sha, "open", longAgo)
	h.pass()
	if h.github.countPath("/repos/"+row+"/commits/"+first.sha+"/check-runs") == 0 {
		t.Fatal("the first pass did not read the head from GitHub")
	}
	if state := h.stateAt(row, first.number, first.sha); state != nil {
		t.Fatalf("the pass wrote a record under the row's lower-case name: %+v", state)
	}
	if state := h.stateAt(gitHubRepository, first.number, first.sha); state == nil || len(state.Checks) != 1 {
		t.Fatalf("the first pass wrote no check under GitHub's name: %+v", state)
	}
	// No second suite teaches a spelling: the second read and write must reuse the learned one.
	h.seedHead(row, second.number, second.sha, "open", longAgo)
	h.pass()
	if h.github.countPath(runsOf(second)) == 0 {
		t.Fatal("the second head was not read under the name the first pass learned")
	}
	if state := h.stateAt(gitHubRepository, second.number, second.sha); state == nil || len(state.Checks) != 1 {
		t.Fatalf("the second pass did not reuse GitHub's learned case for the record: %+v", state)
	}
}

// projectDefault makes repository the default repository of a project of its own.
func (h *harness) projectDefault(repository string) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, 'CI reconcile', 'alice', $2)
	`, fmt.Sprintf("CIR%d", h.projects()+1), repository); err != nil {
		h.t.Fatalf("make %s a project's default repository: %v", repository, err)
	}
}

// projects is how many projects the harness's database holds.
func (h *harness) projects() int {
	h.t.Helper()
	var count int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from projects`).Scan(&count); err != nil {
		h.t.Fatalf("count the projects: %v", err)
	}
	return count
}

// A project's default repository the App is installed on nowhere is named at WARN, with the other
// such repositories in one line, and at most once an hour: a pass inside the hour checks nothing,
// and the pass an hour on names it again. A repository the App is on, spelled in another case, is
// not named. The control is a check at every pass, which names it at the second pass too.
func TestAPassNamesAProjectDefaultTheAppIsMissingFromOnceAnHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.projectDefault("acme/widgets")
	h.projectDefault("acme/gone")
	const warning = "ci reconcile skipped a repository it holds no token for"

	h.pass()

	lines := h.lines(warning)
	if len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || number(t, lines[0], "count") != 1 {
		t.Fatalf("the first pass logged %v, want one line naming acme/gone alone", lines)
	}
	advance(AppCheckInterval - time.Second)
	h.pass()
	if lines := h.lines(warning); len(lines) != 1 {
		t.Fatalf("a pass inside the hour logged the warning again: %v", lines)
	}
	advance(time.Second)
	h.pass()
	if lines := h.lines(warning); len(lines) != 2 {
		t.Fatalf("the pass an hour on logged %d warnings in all, want two", len(lines))
	}
}

// A suspended installation is skipped without a mint and cannot cover a project
// default. A live installation whose mint fails is instead unreadable, and its
// failure does not prevent the pass from checking other accounts.
func TestAnInstallationWhoseRepositoriesCannotBeReadLeavesTheOthersChecked(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	reads := &readRecorder{}
	h.reconciler.GitHubReads = reads.record
	h.github.refuseInstallationMint(2, "Frozen", true)
	h.github.refuseInstallationMint(3, "Broken", false)
	h.projectDefault("acme/widgets")
	h.projectDefault("acme/gone")
	h.projectDefault("frozen/tools")
	h.projectDefault("broken/tools")
	const (
		missing    = "ci reconcile skipped a repository it holds no token for"
		suspended  = "ci reconcile skipped a repository whose App installation is suspended"
		unreadable = "ci reconcile did not read the repositories of an App installation"
	)

	h.pass()

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.CIReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed CI reconcile attempt", got)
	}
	cause := got[0].cause
	if !strings.Contains(cause, "the App installation on Frozen is suspended") || !strings.Contains(cause, "frozen/tools") {
		t.Errorf("the cause was %q, want a suspended installation cause for Frozen and frozen/tools", cause)
	}
	_, missingCause, _ := strings.Cut(cause, "installed on no repository")
	if !strings.Contains(missingCause, "acme/gone") || strings.Contains(strings.ToLower(missingCause), "frozen") {
		t.Errorf("the cause was %q, want only acme/gone named in the missing installation cause", cause)
	}
	if lines := h.lines(missing); len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || number(t, lines[0], "count") != 1 {
		t.Errorf("the pass logged %v, want one missing line naming acme/gone alone", lines)
	}
	if lines := h.lines(suspended); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["account"] != "Frozen" || lines[0]["defaults_unchecked"] != "frozen/tools" {
		t.Errorf("the pass logged %v, want one suspended warning naming Frozen and frozen/tools", lines)
	}
	lines := h.lines(unreadable)
	if len(lines) != 1 || number(t, lines[0], "installation") != 3 || lines[0]["account"] != "Broken" || lines[0]["defaults_unchecked"] != "broken/tools" {
		t.Fatalf("the pass logged %v, want one unreadable line naming installation 3 on Broken and broken/tools", lines)
	}
	if calls := h.github.sincePath(0, "/app/installations/2/access_tokens"); len(calls) != 0 {
		t.Fatalf("the pass tried to mint a token for a suspended installation: %v", calls)
	}
	advance(AppCheckInterval - time.Second)
	h.pass()
	if absent, frozen, unread := h.lines(missing), h.lines(suspended), h.lines(unreadable); len(absent) != 1 || len(frozen) != 1 || len(unread) != 1 {
		t.Fatalf("a pass inside the hour logged %d missing, %d suspended and %d unreadable lines in all, want one each", len(absent), len(frozen), len(unread))
	}
}

// A read request for a head whose `synchronize` delivery was lost: Dispatch's row still holds the
// pull request's old head, learned before the listener asked, and the request names the new one.
// The verify loop reads the requested head rather than deleting the request. The control is a
// rule that deletes every request whose head the row does not hold, under which the new head is
// never read.
func TestAReadRequestForAHeadTheRowHasNotLearnedIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	old, fresh := head(83), head(84)
	h.seedHead(gitHubRepository, old.number, old.sha, "open", longAgo)
	h.github.setCheckRuns(gitHubRepository, fresh.sha, atHead(gitHubRepository, fresh.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.writeReadRequest(fakePull{number: old.number, sha: fresh.sha})

	h.verifyPass()

	if asked := h.github.sincePath(0, runsOf(fresh)); len(asked) != 1 {
		t.Fatalf("the verify loop read the head the row has not learned %d times, want once", len(asked))
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the answered read request is left in the bucket: %+v", listed)
	}
}

// marksProject is the project of the issues a test gives its pull requests to (newIssue).
const marksProject = "CIM"

// exec runs one statement on the harness's database, failing the test on an error.
func (h *harness) exec(sql string, args ...any) pgconn.CommandTag {
	h.t.Helper()
	tag, err := h.pool.Exec(h.ctx, sql, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
	return tag
}

// newIssue makes an issue of marksProject, making the project with the first one, and answers its
// key: an issue a test gives pull requests to (attribute).
func (h *harness) newIssue() string {
	h.t.Helper()
	h.exec(`insert into projects (key, name, default_assignee) values ($1, 'CI marks', 'alice') on conflict (key) do nothing`, marksProject)
	h.issues++
	key := fmt.Sprintf("%s-%d", marksProject, h.issues)
	h.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, 'holds a pull request', '{"kind":"user","id":"alice"}', $4)`,
		key, marksProject, h.issues, fmt.Sprintf("U%04d", h.issues))
	return key
}

// attribute gives issue repository's pull request number: the row's issue_key, which is how a mark
// of the pull request (check_states_owe_pull_request) reaches an issue. The write marks the issue
// itself, so a test reads the marks made after it (lastMark).
func (h *harness) attribute(repository string, number int64, issue string) {
	h.t.Helper()
	if tag := h.exec(`update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, repository, number, issue); tag.RowsAffected() != 1 {
		h.t.Fatalf("attribute %s#%d to %s: %d rows written, want one", repository, number, issue, tag.RowsAffected())
	}
}

// issueInRepository is a new issue that holds repository's pull request number (newIssue,
// attribute).
func (h *harness) issueInRepository(repository string, number int64) string {
	h.t.Helper()
	issue := h.newIssue()
	h.attribute(repository, number, issue)
	return issue
}

// lastMark is the id of the newest mark check_states_owed holds, zero where it holds none: the
// marks a step makes are those after it (marksSince).
func (h *harness) lastMark() int64 {
	h.t.Helper()
	var id int64
	if err := h.pool.QueryRow(h.ctx, `select coalesce(max(id), 0) from check_states_owed`).Scan(&id); err != nil {
		h.t.Fatalf("read the newest mark: %v", err)
	}
	return id
}

// marksSince is how many marks each issue has had since the mark after, which lastMark read.
func (h *harness) marksSince(after int64) map[string]int {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `select issue_key, count(*) from check_states_owed where id > $1 group by issue_key`, after)
	if err != nil {
		h.t.Fatalf("read the marks: %v", err)
	}
	defer rows.Close()
	marks := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			h.t.Fatalf("read a mark: %v", err)
		}
		marks[issue] = count
	}
	if err := rows.Err(); err != nil {
		h.t.Fatalf("read the marks: %v", err)
	}
	return marks
}

// requireMarks fails the test unless the marks since after are want, by issue.
func (h *harness) requireMarks(after int64, want map[string]int, why string) {
	h.t.Helper()
	if got := h.marksSince(after); !maps.Equal(got, want) {
		h.t.Fatalf("%s: the issues marked since are %v, want %v", why, got, want)
	}
}

// failMarkOnce makes the first mark of issue after it fail (check_states_owed refuses the insert),
// and lets every later one through: a sequence moves whatever the transaction that draws from it
// does, so the failure does not come back when that transaction rolls back.
func (h *harness) failMarkOnce(issue string) {
	h.t.Helper()
	h.exec(`
		create sequence fail_mark_once;
		create function fail_mark_once() returns trigger language plpgsql as $$
		begin
			if nextval('fail_mark_once') = 1 then
				raise exception 'the test fails the first mark of %', new.issue_key;
			end if;
			return new;
		end $$;
		create trigger fail_mark_once before insert on check_states_owed
			for each row when (new.issue_key = '` + issue + `') execute function fail_mark_once();`)
}

// ciRow is what one pull request's head row says of its CI: the head stamped read (ci_read_sha),
// the head given up for good (ci_gave_up_sha), when the head's record leaves the CI bucket
// (ci_record_expires_at), and whether that time has passed on the database's clock.
type ciRow struct {
	read, gaveUp string
	expires      pgtype.Timestamptz
	passed       bool
}

func (h *harness) ciRow(repository string, number int64) ciRow {
	h.t.Helper()
	var row ciRow
	if err := h.pool.QueryRow(h.ctx, `
		select coalesce(ci_read_sha, ''), coalesce(ci_gave_up_sha, ''), ci_record_expires_at, coalesce(ci_record_expires_at <= now(), false)
		from pull_request_heads where repo = $1 and number = $2
	`, repository, number).Scan(&row.read, &row.gaveUp, &row.expires, &row.passed); err != nil {
		h.t.Fatalf("read the CI columns of %s#%d: %v", repository, number, err)
	}
	return row
}

// expiresWithin reports whether row's deadline is a finite time between from and to from now: a
// record's expiry, the bucket's MaxAge (an hour, startListener) after its put, lies within a
// minute or two of an hour on.
func (row ciRow) expiresWithin(from, to time.Duration) bool {
	now := time.Now()
	return row.expires.Valid && row.expires.InfinityModifier == pgtype.Finite &&
		row.expires.Time.After(now.Add(from)) && row.expires.Time.Before(now.Add(to))
}

func (row ciRow) passedForGood() bool {
	return row.expires.Valid && row.expires.InfinityModifier == pgtype.NegativeInfinity
}

// expireRecord stands for the bucket's MaxAge passing over the record of repository's pull request
// number at sha with no put renewing it: the server removes the key, as the purge here does, and
// the deadline a pass or the record watch put on the head's row has passed.
func (h *harness) expireRecord(repository string, number int64, sha string) {
	h.t.Helper()
	owner, name, ok := strings.Cut(repository, "/")
	if !ok {
		h.t.Fatalf("%q is no owner/name", repository)
	}
	if err := h.ciBucket().Purge(cistore.Key(owner, name, strconv.FormatInt(number, 10), sha)); err != nil {
		h.t.Fatalf("expire the record of %s#%d at %s: %v", repository, number, sha, err)
	}
	h.exec(`update pull_request_heads set ci_record_expires_at = now() - interval '1 second' where repo = $1 and number = $2`, repository, number)
}

// storeHeads stores the open pull requests from to to of repository, each at its own head (head),
// its event long ago, stamped read at that head where stamped says, with expires, an SQL
// expression of n, the pull request's number, as the deadline of its record: the rows passes took
// up and the deadlines record writes kept, stored at once for more heads than a pass takes.
func (h *harness) storeHeads(repository string, from, to int64, stamped bool, expires string) {
	h.t.Helper()
	h.exec(`
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
		  ci_read_sha, ci_read_version, ci_record_expires_at)
		select $1, n, lpad(to_hex(n), 40, '0'), 'topic-' || n, 'main', 'open', $2, now(),
		  case when $3::boolean then lpad(to_hex(n), 40, '0') end,
		  case when $3::boolean then 1 end, `+expires+`
		from generate_series($4::integer, $5::integer) n
	`, repository, longAgo, stamped, from, to)
}

// pushTo moves repository's pull request number from the head before to after, as the write of a
// `synchronize` event does (delivery.UpsertPullRequestHead with the event's before), which records
// before as a former head of the open pull request. The row keeps its issue. It may run on another
// goroutine than the test's, so it answers its error.
func (h *harness) pushTo(repository string, number int64, before, after string) error {
	read, at := time.Now(), time.Now()
	return delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: repository, Number: int(number), HeadSHA: after, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: "open", AttributionSource: "none", Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repository, number), EventAt: &at, CheckedAt: &read,
		FromEvent: true, Before: before,
	})
}

// push is pushTo on the test's goroutine, which also requires before recorded as a former head.
func (h *harness) push(repository string, number int64, before, after string) {
	h.t.Helper()
	if err := h.pushTo(repository, number, before, after); err != nil {
		h.t.Fatalf("push %s#%d from %s to %s: %v", repository, number, before, after, err)
	}
	h.requireFormerHead(repository, number, before)
}

func (h *harness) writeHeadAtSameSecond(before, after string, reopened bool) {
	h.t.Helper()
	if err := delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: gitHubRepository, Number: 7, HeadSHA: after, HeadRef: "topic-7", BaseRef: "main",
		State: "open", EventAt: &longAgo, FromEvent: before != "" || reopened, Before: before, Reopened: reopened,
	}); err != nil {
		h.t.Fatalf("write the pull request head from %s to %s: %v", before, after, err)
	}
}

func (h *harness) requireHeadAtSameSecond(sha string) {
	h.t.Helper()
	var stored string
	var at time.Time
	if err := h.pool.QueryRow(h.ctx, `select head_sha, event_at from pull_request_heads
		where repo = $1 and number = 7`, gitHubRepository).Scan(&stored, &at); err != nil || stored != sha || !at.Equal(longAgo) {
		h.t.Fatalf("stored head at the original event time = %s at %v, %v; want %s at %v", stored, at, err, sha, longAgo)
	}
}

// requireFormerHead fails the test unless sha is a former head of repository's pull request number
// (pull_request_former_heads), and the row holds another head.
func (h *harness) requireFormerHead(repository string, number int64, sha string) {
	h.t.Helper()
	var former bool
	if err := h.pool.QueryRow(h.ctx, `
		select exists (select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
		               where f.repo = $1 and f.number = $2 and f.head_sha = $3 and h.head_sha <> $3)
	`, repository, number, sha).Scan(&former); err != nil {
		h.t.Fatalf("read the former heads of %s#%d: %v", repository, number, err)
	}
	if !former {
		h.t.Fatalf("%s is no former head of %s#%d", sha, repository, number)
	}
}

func TestAMergedPullRequestsKeptFormerHeadIsNotReadAsOpen(t *testing.T) {
	t.Parallel()
	const number = 70
	database := storetest.Open(t)
	h := &harness{t: t, ctx: t.Context(), pool: database.Pool}
	before, after := head(number).sha, head(number+1).sha
	h.storeHeads(gitHubRepository, number, number, false, "null")
	h.push(gitHubRepository, number, before, after)

	requireHead := func(state string, former bool) {
		t.Helper()
		row, found, err := authoritativeHead(h.ctx, h.pool, gitHubRepository, number, before)
		if err != nil || !found || row.state != state || row.sha != after || row.former != former {
			t.Fatalf("read the former head with the pull request %s: row=%+v, found=%t, error=%v; want current head %s and former=%t",
				state, row, found, err, after, former)
		}
	}
	requireHead("open", true)

	h.exec(`update pull_request_heads set state = 'merged', event_at = now() where repo = $1 and number = $2`,
		gitHubRepository, number)
	h.requireFormerHead(gitHubRepository, number, before)
	requireHead("merged", false)
}

// pushWhileLocked starts a push of repository's pull request number from before to after (pushTo)
// on a goroutine of its own, from a hook that holds the lock of the pull request's head
// (writeUnderHeadLock), and returns once a session of this test's database waits on an advisory
// lock -- the push queued behind the one the hook holds -- or once the push has committed, which
// that lock would not let it do. It answers whether the push had committed (early), and the
// channel the push's error arrives on. Its one bound is the test binary's deadline.
func (h *harness) pushWhileLocked(repository string, number int64, before, after string) (early bool, done <-chan error) {
	h.t.Helper()
	pushed := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		pushed <- h.pushTo(repository, number, before, after)
		close(finished)
	}()
	testwait.Until(h.t, "a push queued behind the lock of the pull request's head, or its commit", func() (int, bool) {
		select {
		case <-finished:
			return 0, true
		default:
		}
		var waiting int
		if err := h.pool.QueryRow(h.ctx, `
			select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		`).Scan(&waiting); err != nil {
			h.t.Fatalf("read the sessions waiting on an advisory lock: %v", err)
		}
		return waiting, waiting > 0
	})
	select {
	case <-finished:
		return true, pushed
	default:
		return false, pushed
	}
}

// errNoProbe is a look into the bucket a probingWriter answers with a failure, as a bucket that
// does not answer.
var errNoProbe = errors.New("the CI bucket did not answer a look at a head's record")

// probingWriter is the CI record writer with every look a pass takes into the bucket for a head
// counted by the head (probes, keyed by probeKey), CarriesHead's and HasRecord's alike, and the
// looks of chosen heads answered as a test says: a failure (fail), or a record that carries the
// head, put now (carry).
type probingWriter struct {
	Writer

	mu      sync.Mutex
	probes  map[string]int
	failing map[string]bool
	carried map[string]bool
}

// probeKey is how a probingWriter names one head: the repository without case, its pull request
// and its commit.
func probeKey(repository string, number int64, sha string) string {
	return strings.ToLower(repository) + "#" + strconv.FormatInt(number, 10) + "@" + sha
}

// probeWrites makes the pass and the verify loop bind a probingWriter around the writer they bind.
func (h *harness) probeWrites() *probingWriter {
	h.t.Helper()
	probing := &probingWriter{probes: map[string]int{}, failing: map[string]bool{}, carried: map[string]bool{}}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		probing.Writer = bound
		return probing, nil
	}
	return probing
}

// look counts one look at a head and answers how the test has it answered.
func (w *probingWriter) look(owner, repo, number, sha string) (failing, carried bool) {
	key := strings.ToLower(owner+"/"+repo) + "#" + number + "@" + sha
	w.mu.Lock()
	defer w.mu.Unlock()
	w.probes[key]++
	return w.failing[key], w.carried[key]
}

func (w *probingWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	failing, carried := w.look(owner, repo, number, sha)
	switch {
	case failing:
		return cistore.Carriage{}, errNoProbe
	case carried:
		return cistore.Carriage{Carried: true, Created: time.Now()}, nil
	}
	return w.Writer.CarriesHead(owner, repo, number, sha)
}

func (w *probingWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	failing, carried := w.look(owner, repo, number, sha)
	switch {
	case failing:
		return false, time.Time{}, errNoProbe
	case carried:
		return true, time.Now(), nil
	}
	return w.Writer.HasRecord(ctx, owner, repo, number, sha)
}

// fail and carry answer every later look at the heads from to to of repository (head) so.
func (w *probingWriter) fail(repository string, from, to int64) {
	w.answer(w.failing, repository, from, to)
}

func (w *probingWriter) carry(repository string, from, to int64) {
	w.answer(w.carried, repository, from, to)
}

func (w *probingWriter) answer(answers map[string]bool, repository string, from, to int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for number := from; number <= to; number++ {
		answers[probeKey(repository, number, head(number).sha)] = true
	}
}

// looked is every head a look was taken at, by probeKey, with how many.
func (w *probingWriter) looked() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.probes)
}

// requestedAt is the requests the stand-in was sent since from that name sha, the commit a read of
// a head names in its path: what a pass or a verify read cost GitHub for that head.
func (h *harness) requestedAt(from int, sha string) []fakeRequest {
	h.t.Helper()
	var asked []fakeRequest
	for _, request := range h.github.received()[from:] {
		if strings.Contains(request.url, sha) {
			asked = append(asked, request)
		}
	}
	return asked
}

// A head's row keeps when the head's record leaves the CI bucket (ci_record_expires_at): a pass
// that stamps a head, or writes its record, moves that deadline to the record's expiry, the
// bucket's MaxAge after its latest put, and checks the head's record again only once the deadline
// has passed (checkExpired). So a healthy record is never looked at, however many there are, an
// expired head is read again from GitHub, and where no read brings a record the issues that hold
// its pull request are marked (check_states_owed), so the check states settler withdraws a state
// it computed from a record that is gone. Each row asserts the mark, or its absence, and the
// bucket's and the row's state; what the settler then publishes is the api package's tests'.
func TestPassRecoversExpiredStampedHeadsWithoutPollingHealthyOnes(t *testing.T) {
	t.Parallel()

	// A stamped head whose record lives on is not looked at, and one whose record expired is
	// read again and its record written, which the listener settles: the pass marks no issue, and
	// the settlement is what marks it (delivery's settlement intake). The controls are a pass that
	// looks at every stamped head, under which the healthy head is probed, and one that marks the
	// head it recovers, under which its issue is marked.
	t.Run("a record that lives on is never probed and an expired one is read again with no mark of the pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		healthy, expired := head(31), head(32)
		h.listHeads(healthy, expired)
		for _, pull := range []fakePull{healthy, expired} {
			h.post("check_run", webhookFor("check_run", runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), fmt.Sprintf("d%d", pull.number))
		}
		h.issueInRepository(gitHubRepository, expired.number)

		h.pass()

		for _, pull := range []fakePull{healthy, expired} {
			if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
				t.Fatalf("the head of #%d its webhook recorded is %+v, want it stamped with its record's expiry an hour on", pull.number, row)
			}
		}
		h.expireRecord(gitHubRepository, expired.number, expired.sha)
		h.github.setCheckRuns(gitHubRepository, expired.sha, runAt(expired, 2, "ci-ok", "completed", "success", "2026-11-05T04:01:00Z"))
		probes := h.probeWrites()
		settlements := h.subscribeTo(expired.number)
		mark, sent := h.lastMark(), h.github.count()

		h.pass()

		for _, pull := range []fakePull{healthy, head(990)} {
			if looked := probes.looked()[probeKey(gitHubRepository, pull.number, pull.sha)]; looked != 0 {
				t.Fatalf("the pass looked %d times at the record of #%d, whose deadline has not passed", looked, pull.number)
			}
		}
		if asked := h.github.sincePath(sent, runsOf(expired)); len(asked) != 1 {
			t.Fatalf("the pass read the expired head's check runs %d times, want once", len(asked))
		}
		if settled := h.settlement(settlements, "after the pass read the expired head again"); settled.Passed.Count != 1 {
			t.Fatalf("settlement = %+v, want ci-ok passed", settled)
		}
		h.requireMarks(mark, map[string]int{}, "a recovery that writes a record leaves its marks to the record's own writes")
		if row := h.ciRow(gitHubRepository, expired.number); row.read != "" || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the recovered head is %+v, want it unread (no webhook marked the record the read wrote) with the new record's expiry", row)
		}
	})

	for _, row := range []struct {
		name   string
		legacy bool
	}{
		{"an expired deadline", false},
		{"a stamp kept with no deadline", true},
	} {
		t.Run("a pass that ends after its check leaves "+row.name+" for the next pass", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			pull := head(33)
			h.listHeads(pull)
			h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
			issue := h.issueInRepository(gitHubRepository, pull.number)
			h.pass()
			h.expireRecord(gitHubRepository, pull.number, pull.sha)
			if row.legacy {
				h.exec(`update pull_request_heads set ci_record_expires_at = null where repo = $1 and number = $2`, gitHubRepository, pull.number)
			}
			if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha {
				t.Fatalf("the head is %+v before the pass, want it stamped", got)
			}
			ctx, cancel := context.WithCancel(h.ctx)
			h.reconciler.hooks = &passHooks{expiryChecked: cancel}
			mark, sent := h.lastMark(), h.github.count()

			h.reconciler.Pass(ctx)

			if got := h.ciRow(gitHubRepository, pull.number); got.read != "" || !got.expires.Valid || !got.passed {
				t.Fatalf("the head after the interrupted pass is %+v, want it unread with its deadline passed", got)
			}
			h.requireMarks(mark, map[string]int{}, "the interrupted pass")
			if asked := h.requestedAt(sent, pull.sha); len(asked) != 0 {
				t.Fatalf("the interrupted pass read the head from GitHub: %+v", asked)
			}

			if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
				t.Fatalf("record a limit on the App: %v", err)
			}
			replacement := h.replica()
			replacement.Pass(h.ctx)

			h.requireMarks(mark, map[string]int{issue: 1}, "the replacement pass under the limit")
			if got := h.ciRow(gitHubRepository, pull.number); got.read != "" || !got.passedForGood() {
				t.Fatalf("the head after the replacement pass is %+v, want it unread with its deadline passed for good", got)
			}
			replacement.Pass(h.ctx)
			h.requireMarks(mark, map[string]int{issue: 1}, "a second pass under the limit")
			if asked := h.github.count() - sent; asked != 0 {
				t.Fatalf("the replacement passes sent GitHub %d requests, want none: %+v", asked, h.github.received()[sent:])
			}
		})
	}

	// A record a webhook writes again, with its newer deadline, between the check that found the
	// record gone and the clear after the mark keeps that deadline: the clear is made only where
	// the row still holds the deadline the check read. When that record expires in its turn, the
	// next pass under the limit marks the issue again. The control is a clear on the head alone,
	// under which the refreshed deadline is lost and the head is not checked again.
	t.Run("a clear after a mark keeps the deadline of a record written again", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(34)
		h.listHeads(pull)
		h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
		issue := h.issueInRepository(gitHubRepository, pull.number)
		h.pass()
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("record a limit on the App: %v", err)
		}
		refreshed := false
		h.reconciler.hooks = &passHooks{beforeClear: func(cleared unreadHead) {
			if cleared.sha != pull.sha || refreshed {
				return
			}
			refreshed = true
			// The webhook of a rerun writes the record again, and the record watch its deadline.
			h.post("check_run", webhookFor("check_run", runAt(pull, 2, "ci-ok", "completed", "success", "2026-11-05T04:01:00Z"), pull.number), "d2")
			h.exec(`update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, now() + interval '1 hour') where repo = $1 and number = $2`,
				gitHubRepository, pull.number)
		}}
		mark := h.lastMark()

		h.pass()

		if !refreshed {
			t.Fatal("the pass under the limit made no clear after a mark of the expired head")
		}
		h.requireMarks(mark, map[string]int{issue: 1}, "the pass that found the record gone")
		if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head after the clear is %+v, want its stamp and the refreshed record's deadline untouched", row)
		}

		h.reconciler.hooks = nil
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		mark = h.lastMark()
		h.pass()
		h.requireMarks(mark, map[string]int{issue: 1}, "the pass after the refreshed record expired")
		if row := h.ciRow(gitHubRepository, pull.number); !row.passedForGood() || row.read != "" {
			t.Fatalf("the head after its refreshed record expired is %+v, want it unread with its deadline passed for good", row)
		}
	})

	// An expired head whose rerun GitHub still runs is read again and its record written holding
	// the running run, with no mark of the pass: a record that is not ready to settle marks its
	// issues through the record watch. The control is a pass that marks the head it recovers.
	t.Run("an expired head whose rerun runs is written with no mark of the pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(35)
		h.listHeads(pull)
		h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
		h.issueInRepository(gitHubRepository, pull.number)
		h.pass()
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		h.github.setCheckRuns(gitHubRepository, pull.sha, unfinished(runAt(pull, 2, "ci-ok", "in_progress", "", "2026-11-05T04:01:00Z")))
		mark := h.lastMark()

		h.pass()

		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].Status != "in_progress" || state.Checks["ci-ok"].CheckRunID != 2 {
			t.Fatalf("the expired head's record after the pass is %+v, want the rerun in progress", state)
		}
		h.requireMarks(mark, map[string]int{}, "a recovery that writes a record")
		if row := h.ciRow(gitHubRepository, pull.number); !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the recovered head is %+v, want the new record's expiry", row)
		}
	})

	for _, row := range []struct {
		name           string
		lands, limited bool
		apply          func(h *harness, pull fakePull)
	}{
		{name: "GitHub's 500 leaves its deadline passed", apply: func(h *harness, pull fakePull) {
			h.github.answerStatus(runsOf(pull), http.StatusInternalServerError)
		}},
		{name: "a read that lands moves its deadline on", lands: true, apply: func(h *harness, pull fakePull) {
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"),
				runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"))
		}},
		{name: "a limit on the App leaves its row as it was", limited: true, apply: func(h *harness, _ fakePull) {
			if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
				h.t.Fatalf("record a limit on the App: %v", err)
			}
		}},
	} {
		t.Run("a record still there past its deadline: "+row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			pull := head(40)
			h.listHeads(pull)
			h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
			h.issueInRepository(gitHubRepository, pull.number)
			h.pass()
			if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha {
				t.Fatalf("the head its webhook recorded is %+v, want it stamped", got)
			}
			h.expireRecord(gitHubRepository, pull.number, pull.sha)
			h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"), pull.number), "d2")
			before := h.ciRow(gitHubRepository, pull.number)
			row.apply(h, pull)
			mark, sent := h.lastMark(), h.github.count()

			h.pass()

			h.requireMarks(mark, map[string]int{}, "a pass over a head whose record is still there past its deadline")
			got := h.ciRow(gitHubRepository, pull.number)
			if row.limited {
				if asked := h.github.count() - sent; asked != 0 {
					t.Fatalf("the pass under the limit sent GitHub %d requests, want none: %+v", asked, h.github.received()[sent:])
				}
				if got.read != pull.sha || !got.passed || !got.expires.Time.Equal(before.expires.Time) {
					t.Fatalf("the head after the pass under the limit is %+v, want it as it was, %+v", got, before)
				}
				return
			}
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the pass read the head's check runs %d times, want once: a head whose record is still there past its deadline is read whole", len(asked))
			}
			if !row.lands {
				if got.read != "" || !got.passed || !got.expires.Time.Equal(before.expires.Time) {
					t.Fatalf("the head after the failed read is %+v, want it unread with the deadline it held, %s, still passed", got, before.expires.Time)
				}
				return
			}
			if got.read != pull.sha || !got.expiresWithin(55*time.Minute, 65*time.Minute) {
				t.Fatalf("the head after the read that landed is %+v, want it stamped with its record's new expiry an hour on", got)
			}
			if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].CheckRunID != 1 || state.Checks["unit"].CheckRunID != 2 {
				t.Fatalf("the record after the read that landed is %+v, want both runs", state)
			}
		})
	}

	t.Run("a record still there past its deadline whose read failed waits out the failure's retry", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		advance := h.clockAt(h.ciClock.Now())
		h.besideAListenerThatMarksRecords()
		pull := head(43)
		h.listHeads(pull)
		h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
		h.pass()
		if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha {
			t.Fatalf("the head its webhook recorded is %+v, want it stamped", got)
		}
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"), pull.number), "d2")
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"),
			runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"))
		h.github.failNext(runsOf(pull))
		sent := h.github.count()

		h.pass()

		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
			t.Fatalf("the pass read the head's check runs %d times, want once", len(asked))
		}
		if got := h.ciRow(gitHubRepository, pull.number); got.read != "" || !got.passed {
			t.Fatalf("the head after the failed read is %+v, want it unread with its deadline still passed", got)
		}

		sent = h.github.count()
		h.pass()
		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
			t.Fatalf("a pass inside the failed read's retry read the head's check runs %d times, want none", len(asked))
		}

		advance(verifyRetryAfter(1))
		sent = h.github.count()
		h.pass()
		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
			t.Fatalf("the pass after the failed read's retry read the head's check runs %d times, want once", len(asked))
		}
		if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha || !got.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head after the read that landed is %+v, want it stamped with its record's new expiry an hour on", got)
		}
	})

	for _, row := range []struct {
		name  string
		reads int
		leave func(h *harness, pull fakePull)
	}{
		{name: "its read fails", reads: 1, leave: func(h *harness, pull fakePull) { h.github.failNext(runsOf(pull)) }},
		{name: "a limit on the App ends the pass", leave: func(h *harness, _ fakePull) {
			if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
				h.t.Fatalf("record a limit on the App: %v", err)
			}
		}},
	} {
		t.Run("a record made again after "+row.name+" at a head whose record was gone is read whole", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			h.besideAListenerThatMarksRecords()
			pull := head(42)
			h.listHeads(pull)
			h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
			issue := h.issueInRepository(gitHubRepository, pull.number)
			h.pass()
			if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha {
				t.Fatalf("the head its webhook recorded is %+v, want it stamped", got)
			}
			h.expireRecord(gitHubRepository, pull.number, pull.sha)
			row.leave(h, pull)
			mark, sent := h.lastMark(), h.github.count()

			h.pass()

			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != row.reads {
				t.Fatalf("the pass read the head's check runs %d times, want %d", len(asked), row.reads)
			}
			h.requireMarks(mark, map[string]int{issue: 1}, "the pass that left a head whose record is gone")
			left := h.ciRow(gitHubRepository, pull.number)
			if left.read != "" || !left.passedForGood() {
				t.Errorf("the head the pass left is %+v, want it unread with its deadline passed for good", left)
			}
			bind := h.reconciler.Open
			h.reconciler.Open = func() (Writer, error) { return nil, errors.New("the test binds no CI record writer") }
			h.pass()
			h.reconciler.Open = bind
			h.requireMarks(mark, map[string]int{issue: 1}, "a pass that bound no writer")
			if got := h.ciRow(gitHubRepository, pull.number); got != left {
				t.Errorf("the head after a pass that bound no writer is %+v, want it as the pass before left it, %+v", got, left)
			}

			h.clearLimits()
			h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"), pull.number), "d2")
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"),
				runAt(pull, 2, "unit", "completed", "success", "2026-11-05T04:01:00Z"))
			advance(verifyRetryAfter(1))
			sent = h.github.count()

			h.pass()

			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the next pass that reads read the head's check runs %d times, want once: a record made again after its deadline is read whole", len(asked))
			}
			if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].CheckRunID != 1 || state.Checks["unit"].CheckRunID != 2 {
				t.Fatalf("the record after the whole read is %+v, want both runs", state)
			}
			if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha || !got.expiresWithin(55*time.Minute, 65*time.Minute) {
				t.Fatalf("the head after the whole read is %+v, want it stamped with its record's new expiry an hour on", got)
			}
		})
	}

	t.Run("a stamp kept with no deadline whose record is still there takes its record's expiry with no read", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(41)
		h.listHeads(pull)
		h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
		h.pass()
		h.exec(`update pull_request_heads set ci_record_expires_at = null where repo = $1 and number = $2`, gitHubRepository, pull.number)
		if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha || got.expires.Valid {
			t.Fatalf("the head is %+v before the pass, want it stamped with no deadline", got)
		}
		sent := h.github.count()

		h.pass()

		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
			t.Fatalf("the pass read the head's check runs %d times, want none: no deadline passed", len(asked))
		}
		if got := h.ciRow(gitHubRepository, pull.number); got.read != pull.sha || !got.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head after the pass is %+v, want it stamped with its record's expiry an hour on", got)
		}
	})

	for _, exit := range []struct {
		name  string
		apply func(h *harness, pull fakePull)
	}{
		{"GitHub's 500", func(h *harness, pull fakePull) { h.github.answerStatus(runsOf(pull), http.StatusInternalServerError) }},
		{"a rate limit GitHub answers", func(h *harness, pull fakePull) { h.github.rateLimitNext(runsOf(pull)) }},
		{"a write that does not land", func(h *harness, pull fakePull) {
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 3, "ci-ok", "completed", "success", "2026-11-05T05:01:00Z"))
			h.failWrites(1)
		}},
	} {
		for _, stamped := range []bool{true, false} {
			name := exit.name + " at a head never stamped"
			if stamped {
				name = exit.name + " at a stamped head whose record expired"
			}
			t.Run(name+" marks its issue", func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, verdictAppID)
				h.besideAListenerThatMarksRecords()
				pull := head(36)
				h.listHeads(pull)
				issue := h.issueInRepository(gitHubRepository, pull.number)
				if stamped {
					h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
					h.pass()
					h.expireRecord(gitHubRepository, pull.number, pull.sha)
				}
				exit.apply(h, pull)
				mark, sent := h.lastMark(), h.github.count()

				h.pass()

				if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
					t.Fatalf("the pass asked for the head's check runs %d times, want once", len(asked))
				}
				h.requireMarks(mark, map[string]int{issue: 1}, "a read that wrote no record of a head the bucket holds none of")
				if row := h.ciRow(gitHubRepository, pull.number); row.read != "" || row.passedForGood() != stamped || (!stamped && row.expires.Valid) {
					t.Fatalf("the head after the mark is %+v, want it unread, with its deadline passed for good where its record expired and with none where it held none (stamped %t)", row, stamped)
				}
			})
		}
	}

	// The same way out marks nothing where the bucket still holds a record of the head -- here one
	// no webhook marked, so the pass reads the head -- whose own writes mark its issues, and the
	// row takes that record's expiry; nor where the pull request moved on while GitHub answered, a
	// move that marks its issues itself.
	t.Run("GitHub's 500 at a head the bucket holds a record of marks nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		h.listHead()
		h.putOlderListenerRecord(cistore.State{
			Checks: map[string]cistore.Check{
				"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z"},
			},
			Suites:      map[string]cistore.Suite{},
			LastEventAt: h.ciClock.Now().UnixMilli(),
		})
		h.issueInRepository(gitHubRepository, 7)
		h.github.answerStatus(checkRunsPath, http.StatusInternalServerError)
		mark := h.lastMark()

		h.pass()

		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
			t.Fatalf("the pass asked for the head's check runs %d times, want once", len(asked))
		}
		h.requireMarks(mark, map[string]int{}, "a read that failed at a head the bucket holds a record of")
		if row := h.ciRow(gitHubRepository, 7); !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head after the failed read is %+v, want the deadline of the record the bucket holds", row)
		}
	})
	t.Run("GitHub's 500 at a head whose pull request moved on meanwhile marks nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull, pushed := head(37), head(38)
		h.listHeads(pull)
		h.issueInRepository(gitHubRepository, pull.number)
		// The newest mark once the push has committed, which the stand-in's goroutine reads.
		var moved atomic.Int64
		h.github.onRequest(runsOf(pull), func() {
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, pushed.sha); err != nil {
				t.Errorf("push #%d on while GitHub answers: %v", pull.number, err)
			}
			var newest int64
			if err := h.pool.QueryRow(h.ctx, `select coalesce(max(id), 0) from check_states_owed`).Scan(&newest); err != nil {
				t.Errorf("read the newest mark: %v", err)
			}
			moved.Store(newest)
		})
		h.github.answerStatus(runsOf(pull), http.StatusInternalServerError)

		h.pass()

		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		h.requireMarks(moved.Load(), map[string]int{}, "a read that failed at a head its pull request left while GitHub answered")
	})

	// A head GitHub refuses for good (404) is given up: stamped at its head and marked given up
	// (ci_gave_up_sha), so no pass reads it again at that commit, beside a listener that marks
	// records (unreadHeadsQuery) and beside the older one (openHeadsQuery) alike; and the issue
	// that holds its pull request is marked, whether or not the bucket holds a record of the head.
	// The deadline is cleared only where it holds none; it is never set to infinity, which the
	// bucket's own MaxAge would make a lie. The controls are the older listener's round as it was,
	// which reads the given-up head again, and a give-up that marks only where no record is held,
	// under which the head whose record a webhook wrote is not marked.
	for _, row := range []struct {
		name            string
		marking, record bool
	}{
		{"beside a listener that marks records, with no record", true, false},
		{"beside a listener that marks records, with a record", true, true},
		{"beside the older listener, with no record", false, false},
		{"beside the older listener, with a record", false, true},
	} {
		t.Run("a head GitHub refuses for good is given up and marked "+row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			if row.marking {
				h.besideAListenerThatMarksRecords()
			}
			h.listHead()
			if row.record {
				h.putOlderListenerRecord(cistore.State{
					Checks: map[string]cistore.Check{
						"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z"},
					},
					Suites:      map[string]cistore.Suite{},
					LastEventAt: h.ciClock.Now().UnixMilli(),
				})
			}
			// The deadline a record watch kept for an earlier record of the head.
			h.exec(`update pull_request_heads set ci_record_expires_at = now() + interval '30 minutes' where repo = $1 and number = 7`, gitHubRepository)
			issue := h.issueInRepository(gitHubRepository, 7)
			h.github.answerStatus(checkRunsPath, http.StatusNotFound)
			mark := h.lastMark()

			h.pass()

			if line := h.passLine(); line["listener_marks"] != row.marking || number(t, line, "heads_given_up") != 1 {
				t.Fatalf("the pass line is %v, want listener_marks %t and one head given up", line, row.marking)
			}
			got := h.ciRow(gitHubRepository, 7)
			if got.read != headSHA || got.gaveUp != headSHA {
				t.Fatalf("the refused head is %+v, want it stamped and given up at %s", got, headSHA)
			}
			if got.expires.Valid && got.expires.InfinityModifier != pgtype.Finite {
				t.Fatalf("the refused head's deadline is %+v, want no infinity on a bucket with a MaxAge", got.expires)
			}
			if row.record && !got.expiresWithin(25*time.Minute, 35*time.Minute) {
				t.Fatalf("the refused head whose record the bucket holds is %+v, want its deadline kept", got)
			}
			if !row.record && got.expires.Valid {
				t.Fatalf("the refused head the bucket holds no record of is %+v, want its deadline cleared", got)
			}
			h.requireMarks(mark, map[string]int{issue: 1}, "the give-up")

			sent := h.github.count()
			advance(UnrecordedRetryMax)
			h.pass()
			advance(Interval)
			h.pass()
			if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 0 {
				t.Fatalf("the passes after the give-up read the given-up head %d times, want none", len(asked))
			}
			h.requireMarks(mark, map[string]int{issue: 1}, "the passes after the give-up")
		})
	}

	// A give-up whose mark fails stamps nothing either: the stamp and its mark commit together or
	// not at all, so the head stays one the next pass takes up, and that pass gives it up again
	// with no read of GitHub, whose refusal no later read mends. It stamps the head given up, marks
	// the issue that holds its pull request, so the check states settler withdraws the state it
	// computed from the record that expired, and clears the deadline of that record. The control
	// is a give-up that commits its stamp alone, after which no pass takes the head up again and
	// the issue is never marked.
	t.Run("a give-up whose mark fails is made again at the next pass with no read of GitHub", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(39)
		h.listHeads(pull)
		h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "d1")
		issue := h.issueInRepository(gitHubRepository, pull.number)
		h.pass()
		if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha {
			t.Fatalf("the head its webhook recorded is %+v, want it stamped", row)
		}
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		h.github.answerStatus(runsOf(pull), http.StatusNotFound)
		h.failMarkOnce(issue)
		mark, sent := h.lastMark(), h.github.count()

		h.pass()

		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
			t.Fatalf("the pass read the expired head's check runs %d times, want once, which GitHub refused", len(asked))
		}
		failed := h.lines("ci reconcile did not mark the issues that hold a pull request whose head's record is gone")
		if len(failed) != 1 || !strings.Contains(fmt.Sprint(failed[0]["error"]), "the test fails the first mark of "+issue) {
			t.Fatalf("the lines that named a failed mark are %v, want one, of the mark the test failed", failed)
		}
		h.requireMarks(mark, map[string]int{}, "the give-up whose mark failed")
		refused := h.github.count()

		h.pass()

		h.requireMarks(mark, map[string]int{issue: 1}, "the pass after the give-up whose mark failed")
		if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || row.gaveUp != pull.sha || row.expires.Valid {
			t.Fatalf("the refused head after the pass is %+v, want it stamped and given up at %s with no deadline", row, pull.sha)
		}
		if asked := h.requestedAt(refused, pull.sha); len(asked) != 0 {
			t.Fatalf("the pass after the failed mark sent GitHub %d requests for the refused head, want none: %+v", len(asked), asked)
		}
	})

	// Under a limit on the App already in force the pass reads GitHub nothing, and checks only the
	// heads whose deadline has passed: 500 heads whose records live on, ahead of an expired 501st
	// in the order of the heads' reads, are not looked at once, and the 501st, a stamped expired
	// head and the expired one of a commit two repositories hold open are each marked once. A
	// second pass under the limit marks nothing more. The control is a check of every open head
	// in the order of their reads, which reaches 500 healthy ones and stops short of the 501st.
	t.Run("a limit in force marks the expired heads with no look at a healthy one", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		const gadgets = "Acme/Gadgets"
		h.storeHeads(gitHubRepository, 1001, 1500, false, `now() + interval '1 hour'`)
		h.storeHeads(gitHubRepository, 1501, 1501, false, `now() - interval '1 minute'`)
		h.storeHeads(gitHubRepository, 1601, 1601, true, `now() - interval '2 minutes'`)
		h.storeHeads(gitHubRepository, 1700, 1700, false, `now() + interval '1 hour'`)
		h.storeHeads(gadgets, 1700, 1700, false, `now() - interval '3 minutes'`)
		shared := head(1700)
		h.post("check_run", webhookFor("check_run", runAt(shared, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), shared.number), "d1700")
		unstamped, stamped, pair := h.issueInRepository(gitHubRepository, 1501), h.issueInRepository(gitHubRepository, 1601), h.newIssue()
		h.attribute(gitHubRepository, 1700, pair)
		h.attribute(gadgets, 1700, pair)
		probes := h.probeWrites()
		if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("record a limit on the App: %v", err)
		}
		mark := h.lastMark()

		h.pass()

		if sent := h.github.count(); sent != 0 {
			t.Fatalf("the pass under the limit sent GitHub %d requests: %+v", sent, h.github.received())
		}
		want := map[string]int{
			probeKey(gitHubRepository, 1501, head(1501).sha): 1,
			probeKey(gitHubRepository, 1601, head(1601).sha): 1,
			probeKey(gadgets, 1700, shared.sha):              1,
		}
		if looked := probes.looked(); !maps.Equal(looked, want) {
			t.Fatalf("the pass under the limit looked at %v, want the three expired heads once each and no other", looked)
		}
		h.requireMarks(mark, map[string]int{unstamped: 1, stamped: 1, pair: 1}, "the pass under the limit")
		for _, expired := range []struct {
			repository string
			number     int64
		}{{gitHubRepository, 1501}, {gitHubRepository, 1601}, {gadgets, 1700}} {
			if row := h.ciRow(expired.repository, expired.number); row.read != "" || !row.passedForGood() {
				t.Fatalf("the expired head %s#%d after the mark is %+v, want it unread with its deadline passed for good", expired.repository, expired.number, row)
			}
		}
		if row := h.ciRow(gitHubRepository, 1700); !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head whose record lives on is %+v, want its deadline untouched", row)
		}

		h.pass()
		h.requireMarks(mark, map[string]int{unstamped: 1, stamped: 1, pair: 1}, "a second pass under the limit")
		if looked := probes.looked(); !maps.Equal(looked, want) {
			t.Fatalf("the second pass under the limit looked at %v, want no look more", looked)
		}
	})

	// An overflowed record carries its head, which the pass stamps with the record's own expiry,
	// finite on a bucket with a MaxAge; once that record expires the pass reads the head again, and
	// GitHub's answer, now within the bound, lands. The control is a stamp of an overflowed head
	// with an infinite deadline, under which the head is never checked again.
	t.Run("an overflowed record keeps a finite deadline and its head is read again once it expires", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.listHead()
		// Job names at the envelope text cap, in a character that costs six bytes in the record: 60
		// of them pass the record's 384 KiB bound.
		runs := make([]object, 0, 60)
		longName := strings.Repeat("<", 2044)
		for i := range 60 {
			runs = append(runs, checkRun(int64(1000+i), fmt.Sprintf("%s%04d", longName, i), "completed", "success", otherApp, "2026-11-30T05:33:00Z"))
		}
		h.github.setCheckRuns(gitHubRepository, headSHA, runs...)

		h.pass()

		if state, _, ok := h.record(); !ok || !state.Overflowed {
			t.Fatalf("the record after a read past its bound is %+v (held %t), want it overflowed", state, ok)
		}
		if row := h.ciRow(gitHubRepository, 7); row.read != headSHA || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the overflowed head is %+v, want it stamped with its record's finite expiry", row)
		}
		h.expireRecord(gitHubRepository, 7, headSHA)
		h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-30T06:00:00Z"))

		h.pass()

		if state, _, ok := h.record(); !ok || state.Overflowed || state.Checks["ci-ok"].Conclusion != "success" {
			t.Fatalf("the record after its expiry and a read is %+v (held %t), want ci-ok's success and no overflow", state, ok)
		}
		if row := h.ciRow(gitHubRepository, 7); !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head read again is %+v, want the new record's expiry", row)
		}
	})

	for _, row := range []struct {
		name    string
		failing bool
	}{
		{"whose look fails", true},
		{"whose records live on", false},
	} {
		t.Run("more due heads "+row.name+" than a pass takes do not starve the expired head behind them", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			h.storeHeads(gitHubRepository, 2001, 2501, true, `now() - interval '1 hour' + make_interval(secs => n - 2001)`)
			behind := head(2600)
			h.storeHeads(gitHubRepository, 2600, 2600, true, `now() - interval '1 second'`)
			h.github.setCheckRuns(gitHubRepository, behind.sha, runAt(behind, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
			held := h.newIssue()
			h.exec(`update pull_request_heads set issue_key = $2 where repo = $1 and number between 2001 and 2501`, gitHubRepository, held)
			behindIssue := h.issueInRepository(gitHubRepository, behind.number)
			probes := h.probeWrites()
			if row.failing {
				probes.fail(gitHubRepository, 2001, 2501)
			} else {
				probes.carry(gitHubRepository, 2001, 2501)
			}
			moved := func() int {
				t.Helper()
				var count int
				if err := h.pool.QueryRow(h.ctx, `
					select count(*) from pull_request_heads
					where repo = $1 and number between 2001 and 2501 and ci_record_expires_at > now() + interval '1 minute'
				`, gitHubRepository).Scan(&count); err != nil {
					t.Fatalf("count the heads whose deadline moved on: %v", err)
				}
				return count
			}
			mark := h.lastMark()

			h.pass()

			if got := moved(); got != UnreadPerPass {
				t.Fatalf("the first pass moved on %d deadlines, want %d", got, UnreadPerPass)
			}
			read := UnreadPerPass
			if row.failing {
				read = 0
			}
			if got := h.github.byRoute()[checkRunsRoute]; got != read {
				t.Fatalf("the first pass read the check runs of %d heads, want %d: a head whose record lives on past its deadline is read whole", got, read)
			}
			if asked := h.github.sincePath(0, runsOf(behind)); len(asked) != 0 {
				t.Fatalf("the first pass read the head behind the due heads %d times, want none yet", len(asked))
			}
			if row.failing {
				h.requireMarks(mark, map[string]int{held: UnreadPerPass}, "the first pass, whose looks failed")
			} else {
				h.requireMarks(mark, map[string]int{}, "the first pass, whose records live on")
			}

			h.pass()

			if got := moved(); got != UnreadPerPass+1 {
				t.Fatalf("the second pass left %d deadlines moved on, want %d", got, UnreadPerPass+1)
			}
			if asked := h.github.sincePath(0, runsOf(behind)); len(asked) != 1 {
				t.Fatalf("the second pass read the expired head behind the due heads %d times, want once", len(asked))
			}
			if state := h.stateAt(gitHubRepository, behind.number, behind.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
				t.Fatalf("the expired head's record after the second pass is %+v, want ci-ok's success", state)
			}
			want := map[string]int{}
			if row.failing {
				want[held] = UnreadPerPass + 1
			}
			h.requireMarks(mark, want, "the two passes")
			if marks := h.marksSince(mark); marks[behindIssue] != 0 {
				t.Fatalf("the recovery of the expired head marked its issue %d times, want none", marks[behindIssue])
			}
		})
	}
}

// A pass writes nothing of a head its pull request moved away from: it checks, against the row
// that wins across the names of the repository, that the head is still current right before it
// asks GitHub anything, and again under the lock of the pull request's head before it writes what
// GitHub answered. So a push after the pass listed the head costs GitHub nothing for it, a push
// while GitHub answers writes nothing of it, and a push that comes while the pass holds the lock
// waits until the write has ended. The controls are a pass that reads every head it listed, under
// which the first row reads the moved head, and a write with no lock or no final check, under which
// the second row writes the moved head's record and the third's push commits while the pass writes.
func TestPassSkipsAHeadThatMovedAfterSelection(t *testing.T) {
	t.Parallel()
	pushed := head(4242)

	t.Run("a push after the pass listed the head", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		other, moved := head(41), head(42)
		h.seedHead(gitHubRepository, other.number, other.sha, "open", longAgo.Add(time.Hour))
		h.seedHead(gitHubRepository, moved.number, moved.sha, "open", longAgo)
		for _, pull := range []fakePull{other, moved} {
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
		}
		var listed []unreadHead
		h.reconciler.hooks = &passHooks{headsListed: func(heads []unreadHead) {
			listed = heads
			h.push(gitHubRepository, moved.number, moved.sha, pushed.sha)
		}}
		sent := h.github.count()

		h.pass()

		if len(listed) != 2 || listed[0].sha != other.sha || listed[1].sha != moved.sha {
			t.Fatalf("the pass listed %+v, want the other head and then the moved one", listed)
		}
		if asked := h.requestedAt(sent, moved.sha); len(asked) != 0 {
			t.Fatalf("the pass read the head its pull request left after it was listed: %+v", asked)
		}
		if state := h.stateAt(gitHubRepository, moved.number, moved.sha); state != nil {
			t.Fatalf("the pass wrote a record of the head its pull request left: %+v", state)
		}
		if asked := h.github.sincePath(sent, runsOf(other)); len(asked) != 1 {
			t.Fatalf("the pass read the other head %d times, want once", len(asked))
		}
	})

	t.Run("a push while GitHub answers", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(44)
		h.listHeads(pull)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
		h.github.onRequest(runsOf(pull), func() {
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, pushed.sha); err != nil {
				t.Errorf("push #%d on while GitHub answers: %v", pull.number, err)
			}
		})

		h.pass()

		if asked := h.github.sincePath(0, runsOf(pull)); len(asked) != 1 {
			t.Fatalf("the pass read the head %d times, want once", len(asked))
		}
		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
			t.Fatalf("the pass wrote a record of the head its pull request left while GitHub answered: %+v", state)
		}
		if !h.logged("ci reconcile wrote nothing of a head it read: its pull request moved on while GitHub answered") {
			t.Fatalf("the pass did not say it wrote nothing of the moved head:\n%s", h.logs.String())
		}
	})

	t.Run("a push that waits on the lock until the write has ended", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.besideAListenerThatMarksRecords()
		pull := head(45)
		h.listHeads(pull)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
		var done <-chan error
		early := false
		h.reconciler.hooks = &passHooks{headLocked: func(_ string, number int, sha string) {
			if sha == pull.sha {
				early, done = h.pushWhileLocked(gitHubRepository, int64(number), pull.sha, pushed.sha)
			}
		}}

		h.pass()

		if done == nil {
			t.Fatal("the pass wrote the head's record holding no lock of the pull request's head")
		}
		if early {
			t.Fatal("the push committed while the pass held the lock of the pull request's head")
		}
		if err := testwait.Receive(t, "the push that waited on the lock", done); err != nil {
			t.Fatalf("the push after the write: %v", err)
		}
		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
			t.Fatalf("the head's record is %+v, want the write made under the lock, before the push", state)
		}
	})
}

// A refusal on one window holds the pass's reads of the head it stopped until the window's limit
// ends, as the verify loop's are held. The pass's check before a read reads only the App's and the
// installation's own rows, and a whole read sends the head's check runs before its check suites,
// so a head the hold stopped would be read again at every pass inside the hold, its check runs
// sent on the other window and thrown away. Two passes inside Y's hold ask GitHub for the head's
// check runs once, and the hold counts as no failure of the head.
func TestAWindowHoldStopsThePassesReadsOfAHeadUntilItEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	held := head(43)
	h.listHeads(held)
	h.github.setCheckRuns(gitHubRepository, held.sha, atHead(gitHubRepository, held.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.holdOnTwoWindows(runsOf(held), suitesOf(held))
	before := h.github.count()

	h.pass()
	h.pass()

	if runs, suites := len(h.github.sincePath(before, runsOf(held))), len(h.github.sincePath(before, suitesOf(held))); runs != 1 || suites != 1 {
		t.Fatalf("two passes inside Y's hold asked GitHub for the head's check runs %d times and its check suites %d times, want each once: the read Y refused, and none after it", runs, suites)
	}
	remembered := false
	for key, wait := range h.reconciler.headWaits {
		if key.sha == held.sha {
			remembered = true
			if wait.failures != 0 || !wait.retryAt.After(h.reconciler.clock()) {
				t.Fatalf("the head held by Y is remembered as %+v, want no failure and a read again once the hold ends", wait)
			}
		}
	}
	if !remembered {
		t.Fatal("the pass remembers nothing of the head Y's hold stopped, so its next pass reads it again")
	}
}

// A window's hold longer than the pass's memory of a head holds the head for all of it. Beside the
// listener of the release before, the pass forgets a head UnrecordedRetryMax after its last read,
// and GitHub's wait is not cut to that: a head it forgot would be read again inside the hold, its
// check runs sent on X and thrown away at Y's hold. Y resets seven hours on and refuses the head's
// check suites once; a pass UnrecordedRetryMax and a minute later, on the Reconciler's clock, asks
// GitHub for nothing.
func TestAWindowHoldLongerThanThePassesMemoryHoldsTheHeadThroughIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	held := head(43)
	h.listHeads(held)
	h.github.setCheckRuns(gitHubRepository, held.sha, atHead(gitHubRepository, held.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.holdOnTwoWindows(runsOf(held), suitesOf(held))
	h.github.answerOnWindow(suitesOf(held), 7*time.Hour)
	advance := h.clockAt(h.ciClock.Now())
	before := h.github.count()

	h.pass()
	advance(UnrecordedRetryMax + time.Minute)
	h.pass()

	if runs, suites := len(h.github.sincePath(before, runsOf(held))), len(h.github.sincePath(before, suitesOf(held))); runs != 1 || suites != 1 {
		t.Fatalf("a pass %s into Y's seven-hour hold asked GitHub for the head's check runs %d times and its check suites %d times in all, want each once", UnrecordedRetryMax+time.Minute, runs, suites)
	}
}

// A head whose CI record expires during a window's hold keeps its wait. The pass leaves such a head
// unread and forgets its wait so that it reads it like any unread head; a wait it forgot inside the
// hold would read the head again there, its check runs sent on X and thrown away at Y's hold. Y
// resets seven hours on and refuses the head's check suites once; the head's record deadline then
// passes with no record in the bucket, and a pass twenty minutes on asks GitHub for nothing, and
// still holds the head's wait.
func TestARecordThatExpiresDuringAWindowHoldKeepsTheHeadsWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	held := head(44)
	h.listHeads(held)
	h.github.setCheckRuns(gitHubRepository, held.sha, atHead(gitHubRepository, held.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.holdOnTwoWindows(runsOf(held), suitesOf(held))
	h.github.answerOnWindow(suitesOf(held), 7*time.Hour)
	advance := h.clockAt(h.ciClock.Now())
	before := h.github.count()

	h.pass()
	expired, err := h.reconciler.Pool.Exec(h.ctx, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where head_sha = $1`, held.sha)
	if err != nil || expired.RowsAffected() != 1 {
		t.Fatalf("set the head's record deadline passed: %v, %d rows", err, expired.RowsAffected())
	}
	advance(20 * time.Minute)
	h.pass()

	if runs, suites := len(h.github.sincePath(before, runsOf(held))), len(h.github.sincePath(before, suitesOf(held))); runs != 1 || suites != 1 {
		t.Fatalf("a pass after the head's record expired inside Y's hold asked GitHub for its check runs %d times and its check suites %d times in all, want each once", runs, suites)
	}
	kept := false
	for key, wait := range h.reconciler.headWaits {
		kept = kept || key.sha == held.sha && wait.held(h.reconciler.clock())
	}
	if !kept {
		t.Fatal("the pass forgot the wait of a head Y's hold still holds once its record expired")
	}
}

// A stamped head a rate limit holds is waited on beside either listener, however long ago it was
// read. Beside a listener that marks records the pass neither waits on nor orders a stamped head,
// and forgets it UnrecordedRetryMax after its read; a stamped head a hold stopped is one the pass
// reads again, and a head it forgot inside the hold would be read there. Once the limit ends, the
// stamped head is forgotten as before.
func TestAStampedHeadARateLimitHoldsIsWaitedOnBesideEitherListener(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := headKey{repo: gitHubRepository, number: 7, sha: headSHA}
	held := headWait{readAt: now.Add(-UnrecordedRetryMax - time.Hour), retryAt: now.Add(time.Hour), limitUntil: now.Add(time.Hour), stamped: true}
	for _, marks := range []bool{true, false} {
		r := &Reconciler{headWaits: map[headKey]headWait{key: held}}
		pending := r.waitingHeads(now, marks, nil)
		if !slices.Equal(pending.waitSHAs, []string{headSHA}) {
			t.Errorf("beside a listener that marks records %t, the pass waits on %v, want the held head", marks, pending.waitSHAs)
		}
		if _, kept := r.headWaits[key]; !kept {
			t.Errorf("beside a listener that marks records %t, the pass forgot the held head", marks)
		}
	}
	r := &Reconciler{headWaits: map[headKey]headWait{key: held}}
	if pending := r.waitingHeads(now.Add(2*time.Hour), true, nil); len(pending.waitSHAs) != 0 {
		t.Errorf("control: once the limit ended, the pass waits on %v, want nothing", pending.waitSHAs)
	}
	if _, kept := r.headWaits[key]; kept {
		t.Error("control: once the limit ended, the pass still remembers the stamped head")
	}
}

// A window's hold that stops a head ends that installation's heads for the pass, and not the pass.
// The App is on two installations: 1, whose repositories Acme/Widgets and Acme/Gadgets hold heads A
// and B, and 2, whose Other/Tools holds head C, taken up in that order, and a CI-results run of
// installation 1 waits to be read. On installation 1 GitHub charges a head's check runs to window Y
// and its check suites to X, and X is spent: the client's last answer on the suites route named X,
// and X's row is in the shared ledger. A sends its one check runs read on Y and is held before its
// suites read; B sends neither read, keeps its stamp and counts no failure, though its own check
// runs read would go out on Y; C is read and recorded; and the CI-results run is read in the same
// pass, which reports no limit that ended it. So it goes where B falls in the pass's second head
// phase, after the CI-results runs, and where B's installation lookup fails: B may be of the held
// installation, and its token call would look it up again. Two controls fail it: a pass that goes
// on head by head without leaving installation 1 sends B's check runs read, and one that ends at
// X's hold reaches neither C nor the run.
func TestAWindowHoldEndsTheHeldInstallationsHeadsAndNotThePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		secondPhase   bool
		lookupFails   bool
		lookupLimited bool
	}{
		{name: "B in the first head phase"},
		{name: "B in the second head phase", secondPhase: true},
		{name: "B's installation lookup fails", lookupFails: true},
		{name: "B's installation lookup meets the App's limit", lookupLimited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			const gadgets, tools = gitHubOwner + "/Gadgets", "Other/Tools"
			type taken struct {
				repository string
				pull       fakePull
			}
			a := taken{gitHubRepository, fakePull{number: 1, sha: fmt.Sprintf("%040x", 0xa)}}
			b := taken{gadgets, fakePull{number: 2, sha: fmt.Sprintf("%040x", 0xb)}}
			c := taken{tools, fakePull{number: 3, sha: fmt.Sprintf("%040x", 0xc)}}
			runsPath := func(head taken) string {
				return "/repos/" + head.repository + "/commits/" + head.pull.sha + "/check-runs"
			}
			suitesPath := func(head taken) string {
				return "/repos/" + head.repository + "/commits/" + head.pull.sha + "/check-suites"
			}
			primed := taken{gitHubRepository, fakePull{number: 4, sha: fmt.Sprintf("%040x", 0xd)}}

			h.reconciler.startRead = true
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.github.setRepository(gadgets, gadgets, repositoryID+1)
			h.github.setRepository(tools, tools, repositoryID+2)
			h.github.installOn(tools, 2)
			h.github.mu.Lock()
			h.github.countable, h.github.used = true, 1
			h.github.mu.Unlock()
			for _, head := range []taken{a, b, primed} {
				h.github.answerOnWindow(runsPath(head), 40*time.Minute)
				h.github.answerOnWindow(suitesPath(head), 15*time.Minute)
			}
			for i, head := range []taken{a, b, c} {
				h.github.setCheckRuns(head.repository, head.pull.sha,
					atHead(head.repository, head.pull.sha, checkRun(int64(300+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
			}
			h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateCounter(githubrate.NewCounterWithClock(h.github.clock.Now)))
			h.seedHead(a.repository, a.pull.number, a.pull.sha, "open", longAgo.Add(2*time.Minute))
			h.seedHead(b.repository, b.pull.number, b.pull.sha, "open", longAgo.Add(time.Minute))
			if !row.lookupLimited {
				newCIResultsRuns(t, h).add(8001, "completed")
				h.seedHead(c.repository, c.pull.number, c.pull.sha, "open", longAgo)
			}

			token, err := h.reconciler.GitHub.RepositoryToken(h.ctx, gitHubOwner, gitHubName)
			if err != nil {
				t.Fatalf("installation 1's token: %v", err)
			}
			if _, status, _, err := h.reconciler.GitHub.Read(h.ctx, token, suitesPath(primed)); err != nil || status != http.StatusOK {
				t.Fatalf("the read that names X on the suites route: %d, %v", status, err)
			}
			x := githubapp.WindowScope(githubapp.InstallationScope(1), githubrate.Core, h.github.clock.Now().Add(15*time.Minute))
			if _, err := h.reconciler.Limits.Record(h.ctx, x, 15*time.Minute, githubrate.CausePrimaryLimit); err != nil {
				t.Fatalf("record X's hold: %v", err)
			}
			if row.secondPhase {
				h.reconciler.PassTimeout = Interval
				h.boundByTheTest()
				h.github.onRequest(runsPath(a), func() { h.bound.Advance(Interval - Interval/CIResultsShare) })
			}
			if row.lookupFails {
				h.github.failNext("/repos/" + gadgets + "/installation")
			}
			if row.lookupLimited {
				h.github.rateLimitNext("/repos/" + gadgets + "/installation")
			}
			bStamp := h.ciReadSHA(b.repository, b.pull.number)
			from := h.github.count()

			h.pass()

			sent := func(path string) int { return len(h.github.sincePath(from, path)) }
			if runsA, suitesA := sent(runsPath(a)), sent(suitesPath(a)); runsA != 1 || suitesA != 0 {
				t.Fatalf("A's check runs were read %d times and its check suites %d times, want once and none: held at the suites, X's", runsA, suitesA)
			}
			if runsB, suitesB := sent(runsPath(b)), sent(suitesPath(b)); runsB != 0 || suitesB != 0 {
				t.Fatalf("B's check runs were read %d times and its check suites %d times, want neither: the pass left installation 1 at A", runsB, suitesB)
			}
			if row.lookupLimited {
				if line := h.passLine(); line["rate_limited"] != true || line["rate_limit_scope"] != githubapp.AppScope {
					t.Fatalf("the pass line = %v, want a limit on the App's budget that ended the pass at B", line)
				}
				return
			}
			if runsC, suitesC := sent(runsPath(c)), sent(suitesPath(c)); runsC != 1 || suitesC != 1 {
				t.Fatalf("C's check runs were read %d times and its check suites %d times, want each once: installation 2 holds nothing", runsC, suitesC)
			}
			if h.stateAt(c.repository, c.pull.number, c.pull.sha) == nil {
				t.Fatal("the pass wrote no record of C")
			}
			if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the CI-results run's read = %+v, %t; want it recorded in the same pass", stored, found)
			}
			if line := h.passLine(); line["rate_limited"] == true {
				t.Fatalf("the pass line reports a limit that ended the pass: %v", line)
			}
			if stamp := h.ciReadSHA(b.repository, b.pull.number); stamp != bStamp {
				t.Fatalf("B's stamp moved from %q to %q, want it as it was", bStamp, stamp)
			}
			for key, wait := range h.reconciler.headWaits {
				switch key.sha {
				case b.pull.sha:
					t.Fatalf("the pass remembers B as %+v, want nothing: B met no hold and no failure", wait)
				case a.pull.sha:
					if wait.failures != 0 || !wait.retryAt.After(h.reconciler.clock()) {
						t.Fatalf("A is remembered as %+v, want no failure and a read again once X's hold ends", wait)
					}
				}
			}
			if left := h.lines(installationLeftLine); len(left) != 1 || left[0]["installation"] != float64(1) || left[0]["rate_limit_scope"] != x {
				t.Fatalf("the pass logged %v, want one line leaving installation 1 at X's hold", left)
			}
			if row.secondPhase {
				received := h.github.received()[from:]
				listing := slices.IndexFunc(received, func(request fakeRequest) bool { return strings.Contains(request.url, "/actions/workflows/") })
				readC := slices.IndexFunc(received, func(request fakeRequest) bool { return strings.HasPrefix(request.url, runsPath(c)) })
				if listing < 0 || readC < listing {
					t.Fatalf("control: the pass read C at request %d and listed the CI-results runs at %d, want C after the runs, in the second head phase", readC, listing)
				}
			}
		})
	}
}
