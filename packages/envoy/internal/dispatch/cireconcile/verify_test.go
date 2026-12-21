package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// endingRecorder is the listener's CI store as its webhook handler takes it, with the writes of
// one named check made to fail inside the store itself: each is handed to the store under a
// context that has already ended, so the store's write gives up, as it does while the bus does
// not answer, and the handler answers GitHub 503.
type endingRecorder struct {
	*cistore.Store
	check string
}

func (r endingRecorder) Record(ctx context.Context, observation contracts.CIObservation) error {
	if observation.CheckName == r.check {
		ended, cancel := context.WithCancel(ctx)
		cancel()
		ctx = ended
	}
	return r.Store.Record(ctx, observation)
}

// failWebhookWritesOf mounts the listener's webhook handler over a store whose writes of check
// fail (endingRecorder), and mountWebhook mounts it over the store itself again.
func (h *harness) failWebhookWritesOf(check string) {
	h.t.Helper()
	h.webhook = webhook.GitHubHandler(webhookSecret, "@legion", h.verdict, h.bus, endingRecorder{Store: h.listener, check: check}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
}

func (h *harness) mountWebhook() {
	h.webhook = webhook.GitHubHandler(webhookSecret, "@legion", h.verdict, h.bus, h.listener, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
}

// subscribeTo listens for the settlements of pull request number of the harness's repository.
func (h *harness) subscribeTo(number int64) *nats.Subscription {
	h.t.Helper()
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d.checks", gitHubOwner, gitHubName, number)
	sub, err := h.bus.Conn.SubscribeSync(subject)
	if err != nil {
		h.t.Fatalf("subscribe to %s: %v", subject, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// runAt is one check run of pull's head.
func runAt(pull fakePull, id int64, name, status, conclusion, observedAt string) object {
	return atHead(gitHubRepository, pull.sha, checkRun(id, name, status, conclusion, otherApp, observedAt))
}

// requests is every verify request the bucket holds, as the verify loop lists them (listing).
func (h *harness) requests() []contracts.CIVerifyRequest {
	h.t.Helper()
	got := h.listing()
	if got.Err != nil {
		h.t.Fatalf("list the verify requests: %v", got.Err)
	}
	return got.Requests
}

// waitForRequest waits until the bucket holds a verify request of the harness's head past after,
// the revision of an earlier one (zero for any), and answers it.
func (h *harness) waitForRequest(after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return h.waitForRequestOf(headSHA, after)
}

// waitForRequestOf is waitForRequest for the head at sha. The listener writes a request from its
// summary loop, which runs on ciClock, so each try that finds none moves that clock on to the next
// moment the loop arms within a debounce and a tick (drivenUntil), as settlement does.
func (h *harness) waitForRequestOf(sha string, after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		h.t.Fatalf("list the verify requests: %v", err)
	}
	return drivenUntil(h, "a verify request past the head's previous revision", func() (contracts.CIVerifyRequest, bool) {
		requests, err := writer.VerifyRequests(h.ctx)
		if err != nil {
			h.t.Fatalf("list the verify requests: %v", err)
		}
		for _, request := range requests {
			if request.Head.SHA == sha && request.Revision > after {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
}

// waitForState waits until the head's record is one done holds of, and answers it. The record is
// the summary loop's to write as well as the passes', and the loop writes only as ciClock moves, so
// each read done does not hold of moves that clock on as settlement does (drivenUntil).
func (h *harness) waitForState(why string, done func(cistore.State) bool) cistore.State {
	h.t.Helper()
	return drivenUntil(h, why, func() (cistore.State, bool) {
		state, _, ok := h.record()
		return state, ok && done(state)
	})
}

// The listener could not write the creation of a queued run (it answered GitHub 503), and then
// wrote the completion of another check: the record holds one finished check and nothing else,
// which settled before verify. With verify on, the listener claims the ready head and asks; it
// publishes nothing until a verify read that began after the request, and that read finds the
// queued run in GitHub's answer, writes it, and the head stays open. Once GitHub finishes the run
// and its webhook lands, the head settles after a verify read of its own.
func TestARefusedCreationWebhookIsFoundByTheVerifyReadAndTheHeadStaysOpen(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()

	queued := unfinished(checkRun(2, "test", "queued", "", otherApp, "2026-11-22T00:02:06Z"))
	h.failWebhookWritesOf("test")
	if code, answer := h.serve("check_run", webhookBody("check_run", queued), "d1"); code != http.StatusServiceUnavailable {
		t.Fatalf("the webhook whose write failed answered %d (%s), want 503", code, answer)
	}
	lint := checkRun(3, "lint", "completed", "success", otherApp, "2026-11-22T00:02:30Z")
	h.post("check_run", webhookBody("check_run", lint), "d2")

	request := h.waitForRequest(0)
	h.noSettlement(settlements, "before any verify read")

	h.github.setCheckRuns(gitHubRepository, headSHA, queued, lint)
	h.verifyPass()

	h.noSettlement(settlements, "after the verify read that found the queued run")
	state := h.waitForState("the verify read was not answered", func(st cistore.State) bool { return st.VerifiedRev >= request.Revision })
	if got := state.Checks["test"]; got.CheckRunID != 2 || got.Status != "queued" {
		t.Fatalf("the record holds test as %+v, want run 2 queued", got)
	}

	done := checkRun(2, "test", "completed", "success", otherApp, "2026-11-22T00:09:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, done, lint)
	h.mountWebhook()
	h.post("check_run", webhookBody("check_run", done), "d3")
	h.waitForRequest(request.Revision)
	h.noSettlement(settlements, "before the verify read of the finished head")
	h.verifyPass()

	settled := h.settlement(settlements, "after the verify read of the finished head")
	if settled.Passed.Count != 2 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want test and lint passed", settled)
	}
}

// A verify read that fails, or that reads the check runs and then fails on the check suites,
// answers nothing: the record's VerifiedRev stays as it was, the request stays for a later read,
// and the head is not published.
func TestAVerifyReadThatFailsOrStopsPartWayWritesNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
	}{
		{name: "the check runs listing fails", path: checkRunsPath},
		{name: "the check suites listing fails after the runs were read", path: checkSuitesPath},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newVerifyHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
			h.post("check_run", webhookBody("check_run", run), "d1")
			request := h.waitForRequest(0)

			// GitHub's 502, which a later read may not meet: one failure, which ends no episode.
			h.github.answerStatus(row.path, http.StatusBadGateway)
			before := h.github.count()
			h.verifyPass()
			// The read reached the listing that failed, and every listing before it answered: the
			// answer was cut there, not before GitHub was asked.
			if asked := h.github.sincePath(before, row.path); len(asked) == 0 {
				t.Fatalf("the verify pass never asked GitHub for %s", row.path)
			}

			h.noSettlement(settlements, "after a verify read that did not complete")
			if state, _, _ := h.record(); state.VerifiedRev != 0 {
				t.Fatalf("the record's VerifiedRev is %d after a read that did not complete, want 0", state.VerifiedRev)
			}
			if !slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
				t.Fatalf("the request at revision %d is gone after a read that did not complete", request.Revision)
			}
		})
	}
}

// A verify read GitHub answers complete and empty -- no check run, no check suite -- is an answer
// all the same: it writes the request's revision as VerifiedRev, the head settles on what the
// record holds, and the request is deleted.
func TestAnEmptyCompleteVerifyReadAnswersTheRequest(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)

	h.verifyPass()

	settled := h.settlement(settlements, "after an empty, complete verify read")
	if settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if state, _, _ := h.record(); state.VerifiedRev != request.Revision {
		t.Fatalf("the record's VerifiedRev is %d, want the request's %d", state.VerifiedRev, request.Revision)
	}
	if left := h.requests(); len(left) != 0 {
		t.Fatalf("the answered request is still held: %+v", left)
	}
}

// With verify off, a head settles from its webhooks alone, as it did before verify, and the
// listener writes no verify request.
func TestWithVerifyOffAHeadSettlesFromItsWebhooksAndNoRequestIsWritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookBody("check_run", run), "d1")

	if settled := h.settlement(settlements, "with verify off"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if requests := h.requests(); len(requests) != 0 {
		t.Fatalf("the listener wrote verify requests with verify off: %+v", requests)
	}
}

// A ready head is published by the first verify pass that follows its request: the passes are
// driven here, one per head, so the verdict is the order of events and not the time the runner
// took. The time on the listener's clock from the pass's start to the publication is logged for
// each head.
func TestAReadyHeadIsPublishedByTheFirstVerifyPassAfterItsRequest(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := []fakePull{head(21), head(22), head(23)}
	h.listHeads(pulls...)
	for i, pull := range pulls {
		settlements := h.subscribeTo(pull.number)
		run := runAt(pull, int64(100+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		h.waitForRequestOf(pull.sha, 0)
		if i == 0 {
			h.noSettlementAt(settlements, "before any verify pass", gitHubOwner, gitHubName, fmt.Sprint(pull.number))
		}
		began := h.ciClock.Now()
		h.verifyPass()
		if settled := h.settlement(settlements, fmt.Sprintf("after the verify pass for pull request %d", pull.number)); settled.Passed.Count != 1 {
			t.Fatalf("settlement of pull request %d = %+v, want ci-ok passed", pull.number, settled)
		}
		t.Logf("pull request %d: published %s of the listener's clock after the verify pass began", pull.number, h.ciClock.Now().Sub(began))
	}
}

// A verify read whose write of what GitHub answered fails writes no answer: the record holds no
// verified_rev, the request stays, and nothing is published. A later answer -- here another
// Dispatch process, whose writes land -- publishes.
func TestAFailedWriteOfTheReadLeavesNoAnswerUntilALaterOneLands(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	failing := h.failWrites(1)

	h.verifyPass()

	if failing.records != 0 {
		t.Fatalf("the verify read made no write of its runs that the bus refused (%d refusals left)", failing.records)
	}
	h.noSettlement(settlements, "after a verify read whose write failed")
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d after the write of the read failed, want 0", state.VerifiedRev)
	}
	if !slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is gone after the write of the read failed", request.Revision)
	}

	h.replica().Verify(h.ctx)
	if settled := h.settlement(settlements, "after a later answer landed"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
}

// verifyGaveUp is the verify loop's ERROR line when it gives an episode up (permanentVerifyFailure).
const verifyGaveUp = "ci verify gave up an episode: no later read of the head mends its failure"

// verifyHeld is the verify loop's INFO line when it holds its answer on a check suite (judgeSuites).
const verifyHeld = "ci verify held its answer: GitHub still runs a check suite of the head"

// A GitHub that fails every read of a head for longer than ten minutes does not end it: each
// failed answer is read again after a wait that doubles from verifyRetry up to verifyRetryMax, so
// the head is read 0, 1, 3, 7, 15 and 23 minutes after the first read (the pass's clock moves 30
// seconds at each pass here, and the listener's request stays), with no ERROR and no answer; and
// the first read after GitHub answers again, at 31 minutes, writes the answer, and the head is
// published.
func TestAVerifyReadFailingPastTenMinutesBacksOffDoublingAndAnswersOnceGitHubDoes(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	start := h.ciClock.Now()
	clock := start
	h.reconciler.now = func() time.Time { return clock }
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.github.answerStatus(checkRunsPath, http.StatusBadGateway)

	// reads is the clock's offset from start at each pass that read the head's check runs.
	var reads []time.Duration
	passesUntil := func(offset time.Duration) {
		for ; clock.Sub(start) <= offset; clock = clock.Add(30 * time.Second) {
			before := h.github.count()
			h.verifyPass()
			if len(h.github.sincePath(before, checkRunsPath)) != 0 {
				reads = append(reads, clock.Sub(start))
			}
		}
	}
	const minute = time.Minute
	passesUntil(25 * minute)
	if want := []time.Duration{0, minute, 3 * minute, 7 * minute, 15 * minute, 23 * minute}; !slices.Equal(reads, want) {
		t.Fatalf("with GitHub failing every read, the verify loop read the head at %v; want %v", reads, want)
	}
	if lines := h.lines(verifyGaveUp); len(lines) != 0 {
		t.Fatalf("the verify loop gave up %d times on failures a later read may mend", len(lines))
	}
	if !slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is gone while GitHub failed every read", request.Revision)
	}
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d while GitHub failed every read, want 0", state.VerifiedRev)
	}
	h.noSettlement(settlements, "while GitHub failed every read")

	h.github.answerStatus(checkRunsPath, 0)
	reads = nil
	passesUntil(31 * minute)
	if want := []time.Duration{31 * minute}; !slices.Equal(reads, want) {
		t.Fatalf("once GitHub answered again, the verify loop read the head at %v; want %v", reads, want)
	}
	if state, _, _ := h.record(); state.VerifiedRev != request.Revision {
		t.Fatalf("the record's VerifiedRev is %d after GitHub answered again, want the request's %d", state.VerifiedRev, request.Revision)
	}
	if settled := h.settlement(settlements, "after GitHub answered again"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
}

// A failure no later read mends gives its episode up at once, and for good: here GitHub answers
// the head's check runs 404. The first read logs one ERROR naming the head and deletes the
// request; the episode's request, written again before every pass for 31 minutes, past each point
// where a failure a later read may mend is read again, and after GitHub answers again, is deleted
// unread each time. A new observation of the head starts a new episode, which is read afresh and
// publishes.
func TestAPermanentVerifyFailureGivesItsEpisodeUpAtOnceUntilANewEpisode(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	start := h.ciClock.Now()
	clock := start
	h.reconciler.now = func() time.Time { return clock }
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	// The request's own value, as a listener of an earlier release wrote it again at each timeout.
	js, err := h.bus.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	requestKey := "verify." + cistore.Key(request.Head.Owner, request.Head.Repo, request.Head.Number, request.Head.SHA)
	asked, err := kv.Get(requestKey)
	if err != nil {
		t.Fatalf("read the request: %v", err)
	}
	h.github.answerStatus(checkRunsPath, http.StatusNotFound)

	h.verifyPass()
	if lines := h.lines(verifyGaveUp); len(lines) != 1 {
		t.Fatalf("a read GitHub answered 404 logged %d give-ups, want 1", len(lines))
	}
	if slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is still held after a failure no read mends", request.Revision)
	}
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d after the episode was given up, want 0", state.VerifiedRev)
	}

	before := h.github.count()
	for clock = clock.Add(30 * time.Second); clock.Sub(start) <= 31*time.Minute; clock = clock.Add(30 * time.Second) {
		if clock.Sub(start) == 16*time.Minute {
			h.github.answerStatus(checkRunsPath, 0)
		}
		rewritten, err := kv.Put(requestKey, asked.Value())
		if err != nil {
			t.Fatalf("write the request again: %v", err)
		}
		// The loop lists from a watch that follows the bucket a moment behind its writes
		// (cistore.VerifyWatch), so the pass is run once a listing holds the request.
		h.waitForRequest(rewritten - 1)
		h.verifyPass()
		if slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == rewritten }) {
			t.Fatalf("the request of the given-up episode written again at revision %d is still held at %v", rewritten, clock.Sub(start))
		}
	}
	if read := h.github.sincePath(before, checkRunsPath); len(read) != 0 {
		t.Fatalf("the verify loop read the head %d times for requests of an episode it gave up", len(read))
	}
	if lines := h.lines(verifyGaveUp); len(lines) != 1 {
		t.Fatalf("the given-up episode logged %d give-ups in all, want 1", len(lines))
	}
	h.noSettlement(settlements, "after the verify loop gave the episode up")

	// A new observation re-arms the record: the listener's next claim is a new episode.
	lint := checkRun(2, "lint", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run, lint)
	h.post("check_run", webhookBody("check_run", lint), "d2")
	renewed := h.waitForRequest(request.Revision)
	if renewed.Episode == request.Episode {
		t.Fatalf("the request after a new observation asks for episode %d, the given-up one's", renewed.Episode)
	}
	h.verifyPass()
	if settled := h.settlement(settlements, "after the new episode's answer"); settled.Passed.Count != 2 {
		t.Fatalf("settlement = %+v, want ci-ok and lint passed", settled)
	}
}

// A check-runs listing that names another page after maxPages writes no answer,
// logs one ERROR and deletes the verify request.
func TestAVerifyListingThatDoesNotEndWithinMaxPagesIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	runs := make([]object, 0, maxPages*100+1)
	for i := range maxPages*100 + 1 {
		runs = append(runs, checkRun(int64(1000+i), fmt.Sprintf("job-%d", i), "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	}
	h.github.setCheckRuns(gitHubRepository, headSHA, runs...)

	h.verifyPass()

	if lines := h.lines(verifyGaveUp); len(lines) != 1 {
		t.Fatalf("a listing past %d pages logged %d give-ups, want 1", maxPages, len(lines))
	}
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d after a listing that did not end, want 0", state.VerifiedRev)
	}
	if slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is still held after a failure no read mends", request.Revision)
	}
}

// The failures that end an episode at once are the ones every later read meets again.
func TestPermanentVerifyFailuresAreTheOnesNoLaterReadMends(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		err       error
		permanent bool
	}{
		{"the App is not installed", fmt.Errorf("token: %w", githubapp.ErrNoInstallation), true},
		{"a page past the response limit", &githubapp.ResponseTooLargeError{Limit: 1 << 20}, true},
		{"a listing past maxPages", errTooManyPages, true},
		{"the answer's own write past the record's bound", fmt.Errorf("mark verified: %w", bus.ErrTooLarge), true},
		{"GitHub's 403 or 404 on the head's read", fmt.Errorf("check runs: %w: Acme/Widgets", githubapp.ErrRepositoryUnreadable), true},
		{"GitHub's 404", &githubapp.StatusError{Status: http.StatusNotFound}, true},
		{"GitHub's 410", &githubapp.StatusError{Status: http.StatusGone}, true},
		{"GitHub's 502", &githubapp.StatusError{Status: http.StatusBadGateway}, false},
		{"GitHub's 403 on a token", &githubapp.StatusError{Status: http.StatusForbidden}, false},
		{"a write that did not land", errWriteNotLanded, false},
	} {
		if got := permanentVerifyFailure(row.err); got != row.permanent {
			t.Errorf("%s: permanentVerifyFailure = %v, want %v", row.name, got, row.permanent)
		}
	}
}

// While another App's check suite of the head has not completed and has runs in it, the verify
// read writes what it read and no answer, since no read shows that such an App has finished
// creating its checks; once the suite completes, the next read answers the request and the head is
// published.
func TestAVerifyReadHoldsItsAnswerWhileAnotherAppsSuiteOfTheHeadHasNotCompleted(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	clock := h.ciClock.Now()
	h.reconciler.now = func() time.Time { return clock }
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	running := checkSuite(901, "in_progress", "", otherApp, "2026-11-22T00:05:01Z")
	running["latest_check_runs_count"] = 1
	h.github.setCheckSuites(gitHubRepository, headSHA, running)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)

	h.verifyPass()

	h.noSettlement(settlements, "while another App's suite of the head has not completed")
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d while another App's suite of the head has not completed, want 0", state.VerifiedRev)
	}
	held := h.lines(verifyHeld)
	if len(held) == 0 {
		t.Fatal("the verify read logged no held answer")
	}
	if line := held[len(held)-1]; line["suite"] != "901" || line["reason"] != "another App's suite has not completed" {
		t.Fatalf("the last held line names suite %v for %q, want suite 901 for %q", line["suite"], line["reason"], "another App's suite has not completed")
	}

	h.github.setCheckSuites(gitHubRepository, headSHA, checkSuite(901, "completed", "success", otherApp, "2026-11-22T00:06:00Z"))
	clock = clock.Add(verifyRetry + time.Second)
	h.verifyPass()
	if settled := h.settlement(settlements, "once the suite completed"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if state, _, _ := h.record(); state.VerifiedRev < request.Revision {
		t.Fatalf("the record's VerifiedRev is %d, want at least the request's %d", state.VerifiedRev, request.Revision)
	}
}

// A GitHub Actions check suite GitHub leaves in_progress after every run of it on the head
// completed holds the verify answer only until those runs are quiet: once 2 minutes
// (actionsSuiteQuiet) have passed since its newest change -- the latest of its updated_at and its
// runs' completed_at -- a read that finds no run of it unfinished and none added since the read
// before answers, and logs the suite and its newest change on one INFO line. A run completed, or
// the suite updated, within the quiet time holds the answer until a read after the quiet end; so
// does a run GitHub still runs, a run GitHub added since the last read, and another App's suite
// that has not completed.
func TestTheVerifyLoopAnswersPastAGitHubActionsSuiteLeftOpenOnlyOnceItsRunsAreQuiet(t *testing.T) {
	t.Parallel()
	const (
		answeredPast = "ci verify answered past an open GitHub Actions suite whose runs all completed"
		// stuck is a GitHub Actions suite GitHub left in_progress after its one run completed, and
		// stuckID is its id as a line names it.
		stuck   = 129499110207
		stuckID = "129499110207"
	)
	readAt := harnessStart
	// at is the moment by after readAt, as GitHub writes it.
	at := func(by time.Duration) string { return readAt.Add(by).Format(time.RFC3339) }
	// suite is a check suite of the head with runs in it, of the App appID whose slug is slug.
	suite := func(id int64, status string, appID int, slug string, runs int, updatedAt string) object {
		listed := checkSuite(id, status, "", appID, updatedAt)
		listed["app"] = object{"id": appID, "slug": slug}
		listed["latest_check_runs_count"] = runs
		return listed
	}
	// run is a check run of the App appID in the suite suiteID, which succeeded at completedAt
	// where its status is completed.
	run := func(id int64, name, status string, appID int, suiteID int64, completedAt string) object {
		conclusion := ""
		if status == "completed" {
			conclusion = "success"
		}
		listed := checkRun(id, name, status, conclusion, appID, completedAt)
		listed["check_suite"] = object{"id": suiteID}
		return listed
	}
	// begin is one row's head: GitHub lists runs and suites for it, the reconciler's clock stands at
	// readAt, and the webhook of posted, a completed run, has the listener ask for a verify read.
	begin := func(t *testing.T, posted object, runs, suites []object) (*harness, contracts.CIVerifyRequest, func(time.Duration)) {
		t.Helper()
		h := newVerifyHarness(t, verdictAppID)
		h.listHead()
		advance := h.clockAt(readAt)
		h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
		h.github.setCheckSuites(gitHubRepository, headSHA, suites...)
		h.post("check_run", webhookBody("check_run", posted), "d1")
		return h, h.waitForRequest(0), advance
	}
	verified := func(h *harness) uint64 {
		state, _, _ := h.record()
		return state.VerifiedRev
	}
	// heldBy fails the row unless the verify loop has written no answer and answered past no suite,
	// and its last held line names suite for reason; it answers that line.
	heldBy := func(t *testing.T, h *harness, suite, reason string) map[string]any {
		t.Helper()
		if got := verified(h); got != 0 {
			t.Fatalf("the record's VerifiedRev is %d, want 0: the verify read answered\n%s", got, h.logs.String())
		}
		if past := h.lines(answeredPast); len(past) != 0 {
			t.Fatalf("the verify loop logged answering past a suite with no answer written: %v", past)
		}
		lines := h.lines(verifyHeld)
		if len(lines) == 0 {
			t.Fatalf("the verify read logged no held answer\n%s", h.logs.String())
		}
		line := lines[len(lines)-1]
		if line["suite"] != suite || line["reason"] != reason {
			t.Fatalf("the last held line names suite %v for %q, want suite %s for %q", line["suite"], line["reason"], suite, reason)
		}
		return line
	}
	// answeredPastStuck fails the row unless the verify loop answered request and logged one line
	// answering past the stuck suite, whose newest change is newest.
	answeredPastStuck := func(t *testing.T, h *harness, request contracts.CIVerifyRequest, newest string) {
		t.Helper()
		if got := verified(h); got < request.Revision {
			t.Fatalf("the record's VerifiedRev is %d, want at least the request's %d: the verify read did not answer\n%s", got, request.Revision, h.logs.String())
		}
		lines := h.lines(answeredPast)
		if len(lines) != 1 {
			t.Fatalf("the verify loop logged %d lines answering past a suite, want 1: %v", len(lines), lines)
		}
		want := map[string]any{"level": "INFO", "repository": gitHubRepository, "pr": pullNumber, "sha": headSHA, "suite": stuckID, "newest_change": newest}
		for field, value := range want {
			if got := lines[0][field]; got != value {
				t.Errorf("the answered-past line's %s is %v, want %v", field, got, value)
			}
		}
	}

	t.Run("a suite whose runs completed more than 2 minutes before the read is answered past", func(t *testing.T) {
		t.Parallel()
		completed := at(-3 * time.Minute)
		report := run(1, "quality-report", "completed", actionsApp, stuck, completed)
		h, request, _ := begin(t, report, []object{report}, []object{
			suite(stuck, "in_progress", actionsApp, "github-actions", 1, completed),
			suite(129499110300, "queued", otherApp, "legion-implementer", 0, completed),
			suite(129499110301, "queued", otherApp+1, "legion-reviewer", 0, completed),
		})

		h.verifyPass()

		answeredPastStuck(t, h, request, completed)
		if h.logged(verifyHeld) {
			t.Fatalf("the verify read held its answer\n%s", h.logs.String())
		}
	})

	t.Run("a run completed within the quiet time holds the answer until a read after its end", func(t *testing.T) {
		t.Parallel()
		completed := at(-90 * time.Second)
		report := run(1, "quality-report", "completed", actionsApp, stuck, completed)
		h, request, advance := begin(t, report, []object{report}, []object{suite(stuck, "in_progress", actionsApp, "github-actions", 1, at(-10*time.Minute))})

		h.verifyPass()

		// The quiet time ends 30 seconds after the read, before verifyRetry: the head is read
		// again then.
		if line := heldBy(t, h, stuckID, "the suite changed within the quiet time"); line["retry_in"] != "30s" {
			t.Fatalf("the held line's retry_in is %v, want 30s, the rest of the quiet time", line["retry_in"])
		}
		advance(30*time.Second + time.Second)
		h.verifyPass()
		answeredPastStuck(t, h, request, completed)
	})

	t.Run("a suite updated within the quiet time holds the answer", func(t *testing.T) {
		t.Parallel()
		report := run(1, "quality-report", "completed", actionsApp, stuck, at(-5*time.Minute))
		h, _, _ := begin(t, report, []object{report}, []object{suite(stuck, "in_progress", actionsApp, "github-actions", 1, at(-time.Minute))})

		h.verifyPass()

		heldBy(t, h, stuckID, "the suite changed within the quiet time")
	})

	t.Run("a run of the suite GitHub still runs holds the answer", func(t *testing.T) {
		t.Parallel()
		report := run(1, "quality-report", "completed", actionsApp, stuck, at(-5*time.Minute))
		running := unfinished(run(2, "test", "in_progress", actionsApp, stuck, at(-5*time.Minute)))
		h, _, _ := begin(t, report, []object{report, running}, []object{suite(stuck, "in_progress", actionsApp, "github-actions", 2, at(-5*time.Minute))})

		h.verifyPass()

		heldBy(t, h, stuckID, "a run of the suite has not completed")
	})

	t.Run("another App's suite that has not completed holds the answer", func(t *testing.T) {
		t.Parallel()
		const acme = 129499110400
		lint := run(1, "lint", "completed", otherApp, acme, at(-5*time.Minute))
		h, _, _ := begin(t, lint, []object{lint}, []object{suite(acme, "in_progress", otherApp, "acme-ci", 1, at(-5*time.Minute))})

		h.verifyPass()

		heldBy(t, h, fmt.Sprint(acme), "another App's suite has not completed")
	})

	t.Run("a run GitHub added to the suite since the last read holds the answer", func(t *testing.T) {
		t.Parallel()
		build := run(1, "build", "completed", actionsApp, stuck, at(-3*time.Minute))
		lint := run(2, "lint", "completed", actionsApp, stuck, at(-time.Minute))
		h, _, advance := begin(t, build, []object{build, lint}, []object{suite(stuck, "in_progress", actionsApp, "github-actions", 2, at(-3*time.Minute))})
		h.verifyPass()
		heldBy(t, h, stuckID, "the suite changed within the quiet time")

		// GitHub adds a third run, which completes 30 seconds after the first read. The next read,
		// 3 minutes after the first and past the quiet end it set (1 minute after it), finds every
		// run and the suite's unchanged updated_at more than 2 minutes old.
		deploy := run(3, "deploy", "completed", actionsApp, stuck, at(30*time.Second))
		h.github.setCheckRuns(gitHubRepository, headSHA, build, lint, deploy)
		h.github.setCheckSuites(gitHubRepository, headSHA, suite(stuck, "in_progress", actionsApp, "github-actions", 3, at(-3*time.Minute)))
		advance(3 * time.Minute)

		h.verifyPass()

		heldBy(t, h, stuckID, "GitHub added a run to the suite since the last read")
	})

	t.Run("a run GitHub added that the listener asks about in a new episode holds the answer", func(t *testing.T) {
		t.Parallel()
		build := run(1, "build", "completed", actionsApp, stuck, at(-3*time.Minute))
		lint := run(2, "lint", "completed", actionsApp, stuck, at(-time.Minute))
		h, request, advance := begin(t, build, []object{build, lint}, []object{suite(stuck, "in_progress", actionsApp, "github-actions", 2, at(-3*time.Minute))})
		h.verifyPass()
		heldBy(t, h, stuckID, "the suite changed within the quiet time")

		// GitHub adds a third run, which completes 30 seconds after the first read, and its webhook
		// reaches the listener 3 minutes after that read, so the listener asks in a new episode. The
		// run ids the first read found outlive its episode: the read of the new request, past the
		// quiet end, finds every run and the suite's unchanged updated_at more than 2 minutes old,
		// and still holds on the run it had not seen.
		deploy := run(3, "deploy", "completed", actionsApp, stuck, at(30*time.Second))
		h.github.setCheckRuns(gitHubRepository, headSHA, build, lint, deploy)
		h.github.setCheckSuites(gitHubRepository, headSHA, suite(stuck, "in_progress", actionsApp, "github-actions", 3, at(-3*time.Minute)))
		advance(3 * time.Minute)
		h.post("check_run", webhookBody("check_run", deploy), "d2")
		renewed := h.waitForRequest(request.Revision)
		if renewed.Episode == request.Episode {
			t.Fatalf("the listener asked again in episode %d, the first request's, want a new episode", renewed.Episode)
		}

		h.verifyPass()

		heldBy(t, h, stuckID, "GitHub added a run to the suite since the last read")
	})
}

const (
	verifyRetired      = "ci verify retired an obsolete episode"
	verifyFormerEnded  = "ci verify ended the episode of a former head"
	verifyStillWaiting = "checks verify still unanswered; the listener keeps the head's claim until Dispatch answers"
	listenerVerifyHeld = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"
	// listenerVerifyDeferred is the listener's line for a request whose answer Dispatch defers to
	// a rate limit's end (cistore.Writer.MarkDeferred).
	listenerVerifyDeferred = "checks verify request deferred; Dispatch waits for a GitHub rate limit to end"
	listenerVerifyGaveUp   = "checks verify gave up; the head is not announced until Dispatch answers a later episode"
	namedPullPath          = "/repos/" + gitHubRepository + "/pulls/" + pullNumber
)

// runningSuiteHarness starts the listener's real wait with finished runs but a suite GitHub
// still runs. requests observes actual puts on the verify key, not the watch's listings.
func runningSuiteHarness(t *testing.T, options ...cistore.Option) (h *harness, settlements, requests *nats.Subscription) {
	t.Helper()
	h = newHarnessBeforeTheListener(t, verdictAppID)
	h.verify = true
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.startListener(options...)
	h.listHead()
	settlements = h.subscribe()
	requests = h.proofRequestObserver(pullNumber)
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	running := checkSuite(901, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z")
	running["latest_check_runs_count"] = 1
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, running)
	h.post("check_run", webhookBody("check_run", run), "running-suite")
	return h, settlements, requests
}

// advanceSummaryTo runs every summary pass due by until, waiting for each completed pass before
// moving again. It then moves the idle clock to until without passing an armed summary decision.
func (h *harness) advanceSummaryTo(until time.Time) {
	h.t.Helper()
	testwait.Until(h.t, "the listener's summary clock at "+until.String(), func() (time.Time, bool) {
		for h.driveLoop(until) {
		}
		_, moved := h.ciClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if now.After(until) {
				return now, true
			}
			if len(armed) > 0 && !armed[0].After(until) {
				return now, false
			}
			return until, true
		})
		return h.ciClock.Now(), moved
	})
}

func (h *harness) verifyRequestWrites(sub *nats.Subscription) int {
	h.t.Helper()
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush observed verify requests: %v", err)
	}
	pending, _, err := sub.Pending()
	if err != nil {
		h.t.Fatalf("count observed verify requests: %v", err)
	}
	writes := 0
	for range pending {
		message, err := sub.NextMsgWithContext(h.giveUp)
		if err != nil {
			h.t.Fatalf("read an observed verify request: %v", err)
		}
		if message.Header.Get("KV-Operation") != "" {
			continue
		}
		var request struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(message.Data, &request); err != nil || request.Kind != "verify" {
			h.t.Fatalf("an observed verify put is not a request: kind %q, error %v", request.Kind, err)
		}
		writes++
	}
	return writes
}

func (h *harness) assertRunningSuiteReads(whole, pulls int) {
	h.t.Helper()
	counts := h.github.byRoute()
	for route, want := range map[string]int{
		installationRoute: 1, tokenRoute: 1, checkRunsRoute: whole, checkSuitesRoute: whole, pullRoute: pulls,
	} {
		if got := counts[route]; got != want {
			h.t.Errorf("GitHub received %d requests on %s, want %d", got, route, want)
		}
	}
	if got, want := h.github.count(), 2+2*whole+pulls; got != want {
		h.t.Errorf("GitHub received %d total requests, want %d: %v", got, want, counts)
	}
	for _, request := range h.github.received() {
		if request.ifNoneMatch != "" {
			h.t.Errorf("a running-suite read was conditional: %+v", request)
		}
		if request.route == pullRoute && request.url != namedPullPath {
			h.t.Errorf("the named pull read used %s, want %s", request.url, namedPullPath)
		}
	}
}

func TestAClosedPullRequestRetiresItsRunningSuiteVerifyEpisode(t *testing.T) {
	t.Parallel()
	checkObsoleteRunningSuite(t, "closed", headSHA)
}

func TestAMovedPullRequestRetiresItsRunningSuiteVerifyEpisode(t *testing.T) {
	t.Parallel()
	checkObsoleteRunningSuite(t, "open", head(8).sha)
}

// Each obsolete episode stops before its first timeout, then its successor asks at the listener's
// real backoff. Past 31 minutes, the old ten-minute give-up and ERROR point, only three episodes
// have asked or read GitHub, at the first take-up and after the five- and ten-minute stops.
func checkObsoleteRunningSuite(t *testing.T, pullState, pullSHA string) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, pullState, pullSHA)
	request := h.waitForRequest(0)
	if request.ClaimID == "" {
		t.Fatal("the real listener wrote no claim ID")
	}
	started := h.ciClock.Now()
	var stopped cistore.State
	for episode, backoff := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		if episode > 0 {
			previous := request
			h.advanceSummaryTo(time.UnixMilli(stopped.VerifyRetryAt))
			request = h.waitForRequest(previous.Revision)
			if request.Episode == previous.Episode || request.ClaimID == previous.ClaimID {
				t.Fatalf("a successor reused its retired episode or claim: previous %+v, successor %+v", previous, request)
			}
		}
		before, _, _ := h.record()
		readAt := h.ciClock.Now()

		h.verifyPass()

		stopped, _, _ = h.record()
		if stopped.Claim != nil || stopped.Generation <= request.Episode || stopped.SettledEmitted ||
			stopped.VerifiedRev != 0 || stopped.VerifyStopped != before.Claim.Hash ||
			stopped.VerifyStops != episode+1 || stopped.Hash() != before.Hash() {
			t.Fatalf("the obsolete episode was not stopped without an answer or snapshot change: before %+v, after %+v", before, stopped)
		}
		if want := readAt.Add(backoff).UnixMilli(); stopped.VerifyRetryAt != want {
			t.Fatalf("stop %d retries at %d, want %d", episode+1, stopped.VerifyRetryAt, want)
		}
		testwait.Until(t, "the retired request removed from the verify watch", func() (listed, bool) {
			got := h.listing()
			return got, got.Err == nil && !got.holdsHead(request.Head)
		})
		h.noSettlement(settlements, "after retiring an obsolete running-suite episode")
		lines := h.lines(verifyRetired)
		if len(lines) != episode+1 {
			t.Fatalf("retirements logged = %d, want %d", len(lines), episode+1)
		}
		line := lines[episode]
		if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["pr"] != pullNumber ||
			line["sha"] != headSHA || number(t, line, "request") != int(request.Revision) ||
			number(t, line, "episode") != int(request.Episode) || number(t, line, "stop_revision") == 0 ||
			line["pull_state"] != pullState || line["pull_head_sha"] != pullSHA ||
			line["pull_read_at"] != readAt.UTC().Format(time.RFC3339Nano) {
			t.Fatalf("retirement logged incomplete or wrong evidence: %v", line)
		}
	}
	h.advanceSummaryTo(started.Add(31 * time.Minute))
	h.verifyPass()
	h.noSettlement(settlements, "past the old give-up point with obsolete running suites")
	if got := h.verifyRequestWrites(writes); got != 3 {
		t.Fatalf("the listener wrote %d verify requests, want three episodes with one request each", got)
	}
	if errors := strings.Count(h.loopLogs.String(), "ERROR"); errors != 0 {
		t.Fatalf("retired episodes logged %d listener errors:\n%s", errors, h.loopLogs.String())
	}
	if got := len(h.lines(verifyRetired)); got != 3 {
		t.Fatalf("retirements logged = %d, want three", got)
	}
	h.assertRunningSuiteReads(3, 3)
}

// A verify request of a former head, which the listener's real claim waits on, ends its episode
// with no answer and no read of GitHub, as the listener's protocol has Dispatch end an episode it
// will not answer: Dispatch stops the episode on the record (cistore.Writer.RetireVerify) and
// deletes the request, and the listener drops its wait with no give-up ERROR. The verify loop
// marks nothing itself: the stop is a write of the record, which Dispatch's CI record watch marks
// (api's TestEveryWriteAStateIsComputedFromMarksTheIssue, "a verify pass at a former head"). The
// control is a verify loop that deletes the request unanswered with no stop, under which the
// listener logs its give-up ERROR.
func TestAVerifyRequestOfAFormerHeadEndsItsEpisodeWithNoGiveUp(t *testing.T) {
	t.Parallel()
	h, settlements, _ := runningSuiteHarness(t)
	h.issueInRepository(gitHubRepository, 7)
	request := h.waitForRequest(0)
	if request.ClaimID == "" {
		t.Fatal("the real listener wrote no claim ID")
	}
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	mark, sent := h.lastMark(), h.github.count()

	h.verifyPass()

	if requests := h.requestedAt(sent, headSHA); len(requests) != 0 {
		t.Fatalf("the verify loop read the former head from GitHub: %+v", requests)
	}
	h.requireMarks(mark, map[string]int{}, "the verify request of the former head, whose stop the record watch marks")
	h.requireProofStop(request)
	h.requireProofRequestGone(request)
	if lines := h.lines(verifyFormerEnded); len(lines) != 1 || number(t, lines[0], "stop_revision") == 0 {
		t.Fatalf("the end of the former head's episode logged %v, want one line naming its stop's revision", lines)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(2 * time.Minute))
	h.noSettlement(settlements, "after the former head's episode ended")
	if strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) || strings.Contains(h.loopLogs.String(), "ERROR") {
		t.Fatalf("the listener gave the former head's episode up with an ERROR:\n%s", h.loopLogs.String())
	}
}

func TestACurrentPullRequestKeepsItsRunningSuiteVerifyRequest(t *testing.T) {
	t.Parallel()
	checkHeldRunningSuite(t, false)
}

func TestAClaimlessVerifyRequestKeepsItsRunningSuiteHold(t *testing.T) {
	t.Parallel()
	checkHeldRunningSuite(t, true)
}

// A failed read of a head writes no hold, so a head Dispatch held and then cannot read still
// alerts: the listener's ten-minute ERROR comes ten to twelve minutes after the last hold it found.
// Dispatch holds the head on its running suite until minute five, when GitHub starts to answer 502
// to the head's check-suite listing.
func TestAHeadDispatchCannotReadAlertsTenMinutesAfterItsLastHold(t *testing.T) {
	t.Parallel()
	h, settlements, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	var errorMinutes, holdMinutes []int
	errorLines, holdLines := 0, 0
	for minute := 0; minute <= 30; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		if minute == 5 {
			h.github.answerStatus(checkSuitesPath, http.StatusBadGateway)
		}
		h.verifyPass()
		h.noSettlement(settlements, "while the head is held, then unreadable")
		if got := strings.Count(h.loopLogs.String(), verifyStillWaiting); got > errorLines {
			errorMinutes, errorLines = append(errorMinutes, minute), got
		}
		if got := h.proofEpisodeHolds(request.Revision); got > holdLines {
			holdMinutes, holdLines = append(holdMinutes, minute), got
		}
	}
	if len(h.lines(verifyHeld)) == 0 || !h.logged("ci verify did not answer a verify request") || len(holdMinutes) == 0 {
		t.Fatalf("Dispatch held %d times, failed a read %v, and the listener found its hold at minutes %v; want each:\n%s",
			len(h.lines(verifyHeld)), h.logged("ci verify did not answer a verify request"), holdMinutes, h.logs.String())
	}
	lastHold := holdMinutes[len(holdMinutes)-1]
	if lastHold > 6 || len(errorMinutes) == 0 || errorMinutes[0] < lastHold+10 || errorMinutes[0] > lastHold+12 {
		t.Fatalf("the listener found Dispatch's hold at minutes %v and logged its ten-minute ERROR at minutes %v; want no hold found after minute 6 and the first ERROR 10 to 12 minutes after the last:\n%s",
			holdMinutes, errorMinutes, h.loopLogs.String())
	}
}

// verifyHoldUnwritten is the WARN of a held answer whose hold changed no record
// (cistore.Writer.MarkHeld answered false), which the listener then counts as no answer.
const verifyHoldUnwritten = "ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request"

// A hold that changes no record is logged at WARN. The record already carries a hold of a later
// request of the head's stream, so Dispatch's hold of the listener's request writes nothing; in
// the control row the record carries no hold, and Dispatch's lands with no WARN.
func TestAHoldThatChangesNoRecordIsLogged(t *testing.T) {
	t.Parallel()
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("the record holds a later request's hold: %v", later), func(t *testing.T) {
			t.Parallel()
			h, settlements, _ := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			request := h.waitForRequest(0)
			want := request.Revision
			if later {
				writer, err := h.reconciler.Open()
				if err != nil {
					t.Fatalf("bind a writer: %v", err)
				}
				want = request.Revision + 1000
				if marked, err := writer.MarkHeld(h.ctx, request.Head, want, request.Stream); err != nil || !marked {
					t.Fatalf("hold the later request %d: marked %v, %v", want, marked, err)
				}
			}
			h.verifyPass()
			h.noSettlement(settlements, "while the head is held")
			if len(h.lines(verifyHeld)) != 1 || h.logged(verifyHoldUnwritten) != later {
				t.Fatalf("Dispatch held %d times and logged the unwritten hold %v, want once and %v:\n%s",
					len(h.lines(verifyHeld)), h.logged(verifyHoldUnwritten), later, h.logs.String())
			}
			if state, _, _ := h.record(); state.VerifyHeldRev != want || state.VerifyHeldStream != request.Stream {
				t.Fatalf("the record holds request %d of stream %d, want %d of %d", state.VerifyHeldRev, state.VerifyHeldStream, want, request.Stream)
			}
		})
	}
}

// Each process remembers its own attempts. A replacement over the same store makes one read
// at its first pass, then preserves the thirty-minute bound while the same request remains held.
func TestARestartedDispatchBoundsItsRunningSuiteCurrentnessReads(t *testing.T) {
	t.Parallel()
	h, settlements, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	h.verifyPass()
	restarted := h.replica()
	for minute := 0; minute <= 30; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		restarted.Verify(h.ctx)
		want := 2
		if minute == 30 {
			want = 3
		}
		if got := h.github.countPath(namedPullPath); got != want {
			t.Fatalf("minute %d after restart: %d named-pull reads, want %d", minute, got, want)
		}
		if got := h.listing(); !got.holds(request.Head, request.Revision) {
			t.Fatalf("minute %d after restart: the held request changed: %+v", minute, got)
		}
	}
	h.noSettlement(settlements, "while the replacement process keeps the running-suite hold")
}

// A handover starts the new process's bound at its own read, not its predecessor's.
// A reads at minute zero, B at twenty, and a close at twenty-one is read by B at fifty.
func TestAStaggeredHandoverStartsItsOwnCurrentnessReadBound(t *testing.T) {
	t.Parallel()
	h, settlements, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	h.verifyPass()
	h.advanceSummaryTo(started.Add(20 * time.Minute))
	replacement := h.replica()
	replacement.Logger = h.reconciler.Logger
	replacement.Verify(h.ctx)
	if got := h.github.countPath(namedPullPath); got != 2 {
		t.Fatalf("the two processes made %d initial reads, want one each", got)
	}
	for minute := 21; minute <= 50; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		if minute == 21 {
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
		}
		replacement.Verify(h.ctx)
		want := 2
		if minute == 50 {
			want = 3
		}
		if got := h.github.countPath(namedPullPath); got != want {
			t.Fatalf("minute %d after the first process's read: %d named-pull reads, want %d", minute, got, want)
		}
		state, _, _ := h.record()
		if minute < 50 {
			if state.Claim == nil || state.VerifyStopped != "" || !h.listing().holds(request.Head, request.Revision) {
				t.Fatalf("minute %d: the request retired before B's bound: %+v", minute, state)
			}
		} else if state.Claim != nil || state.VerifyStopped == "" || state.Generation <= request.Episode || state.VerifiedRev != 0 {
			t.Fatalf("minute fifty: the obsolete request did not stop without an answer: %+v", state)
		}
	}
	lines := h.lines(verifyRetired)
	wantAt := started.Add(50 * time.Minute).UTC().Format(time.RFC3339Nano)
	if len(lines) != 1 || lines[0]["pull_read_at"] != wantAt || number(t, lines[0], "request") != int(request.Revision) {
		t.Fatalf("the replacement's retirement evidence = %v, want request %d read at %s", lines, request.Revision, wantAt)
	}
	h.noSettlement(settlements, "after a staggered replacement retires the obsolete episode")
}

// Current heads keep the same request past the earlier ten-minute give-up, with the existing
// whole reads each minute. Each read holds the answer and writes the hold on the record, so the
// listener logs held lines and no ten-minute ERROR: GitHub still running the head's suite is no
// failure of Dispatch's. An old request with no claim ID keeps that same behavior even when GitHub
// says closed, and spends no named-pull read on a stop it cannot make.
func checkHeldRunningSuite(t *testing.T, claimless bool) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	wantWrites, wantPulls := 1, 2
	if claimless {
		revision := h.mustPutVerifyRequest(h.ciBucket(), request.Head, request.Episode)
		request = h.waitListed(request.Head, revision)
		if request.ClaimID != "" {
			t.Fatalf("the legacy request unexpectedly names claim %q", request.ClaimID)
		}
		h.github.setPull(gitHubRepository, 7, "closed", headSHA)
		wantWrites, wantPulls = 2, 0
	} else {
		// Even a row saying closed cannot retire a request whose own fresh read says current.
		h.seedHead(gitHubRepository, 7, headSHA, "closed", longAgo)
		h.github.setPull(gitHubRepository, 7, "open", headSHA)
	}
	before, _, _ := h.record()
	started := h.ciClock.Now()
	for minute := 0; minute <= 31; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		h.verifyPass()
		h.noSettlement(settlements, "while a running-suite request keeps its hold")
		if got := h.listing(); !got.holds(request.Head, request.Revision) {
			t.Fatalf("minute %d: the held request changed or disappeared: %+v", minute, got)
		}
		state, _, _ := h.record()
		if state.Claim == nil || state.Claim.ID != before.Claim.ID || state.Generation != request.Episode ||
			state.VerifiedRev != 0 || state.VerifyStopped != "" || state.SettledEmitted {
			t.Fatalf("minute %d: a held request lost its claim or gained an answer or stop: %+v", minute, state)
		}
		want := 1 + minute/30
		if claimless {
			want = 0
		}
		if got := h.github.countPath(namedPullPath); got != want {
			t.Fatalf("minute %d: named pull reads = %d, want %d", minute, got, want)
		}
	}
	if got := h.verifyRequestWrites(writes); got != wantWrites {
		t.Fatalf("the listener and legacy fixture wrote %d verify requests, want %d with no rewrites", got, wantWrites)
	}
	if got := strings.Count(h.loopLogs.String(), verifyStillWaiting); got != 0 {
		t.Fatalf("the held request logged %d ten-minute errors, want none:\n%s", got, h.loopLogs.String())
	}
	if got := strings.Count(h.loopLogs.String(), listenerVerifyHeld); got == 0 {
		t.Fatalf("the listener logged no look at the request that found Dispatch's hold:\n%s", h.loopLogs.String())
	}
	if strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) || len(h.lines(verifyRetired)) != 0 {
		t.Fatalf("a held episode was given up or retired:\n%s\n%s", h.loopLogs.String(), h.logs.String())
	}
	h.assertRunningSuiteReads(32, wantPulls)
}

// A commit status listing GitHub refuses costs the verify answer the head's statuses alone, as it
// costs the walk: the answer is written and the head is published.
func TestARefusedStatusListingCostsTheVerifyAnswerItsStatusesAlone(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	h.github.refuseStatuses(gitHubRepository, headSHA)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	h.waitForRequest(0)
	before := h.github.count()

	h.verifyPass()

	if asked := h.github.sincePath(before, "/repos/"+gitHubRepository+"/commits/"+headSHA+"/status"); len(asked) == 0 {
		t.Fatal("the verify read never asked GitHub for the head's statuses")
	}
	if settled := h.settlement(settlements, "after a verify read whose status listing GitHub refused"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want ci-ok passed", settled)
	}
	if !h.logged("ci reconcile read no commit status of a head") {
		t.Fatal("the refused status listing was named at no WARN")
	}
}

// A rate limit a verify read meets writes no answer and counts as no failure of the head: the
// request stays, nothing is published, and the episode is not brought nearer its end. A limit on
// one installation's budget, which a check-runs listing meets, ends no pass: the answer reports
// that the pass goes on to the next request, whose installation may be another.
func TestARateLimitOnAVerifyReadWritesNoAnswerAndCountsNoFailure(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.github.rateLimitNext(checkRunsPath)
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}
	before := h.github.count()

	goesOn, _ := h.reconciler.verify(h.ctx, writer, request)

	if asked := h.github.sincePath(before, checkRunsPath); len(asked) == 0 {
		t.Fatal("the verify read never met the limit: it did not ask for the head's check runs")
	}
	if !goesOn {
		t.Fatal("a limit on the installation's budget ended the verify pass; only one on the App's budget does")
	}
	h.noSettlement(settlements, "after a verify read a rate limit stopped")
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("the record's VerifiedRev is %d after a rate-limited read, want 0", state.VerifiedRev)
	}
	if !slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is gone after a rate-limited read", request.Revision)
	}
	if failed := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]; failed.failures != 0 || h.logged("ci verify did not answer a verify request") {
		t.Fatalf("a rate-limited read counted as %d failed answers", failed.failures)
	}
}

// holdOnTwoWindows makes the stand-in answer as GitHub answers an installation whose core counter
// keeps two windows, the endpoint choosing which one charges a call: a head's check runs (runs)
// land on X, which resets in 40 minutes, and its check suites (suites) on Y, which resets in 15
// minutes and refuses the next of them once, its limit spent. The Reconciler's client counts on a
// rate Counter of its own, as every Dispatch process's does, so its route memory knows which window
// each route last answered on (githubrate.Counter.LastWindow).
func (h *harness) holdOnTwoWindows(runs, suites string) {
	h.t.Helper()
	h.github.mu.Lock()
	h.github.countable, h.github.used = true, 1
	h.github.mu.Unlock()
	h.github.answerOnWindow(runs, 40*time.Minute)
	h.github.answerOnWindow(suites, 15*time.Minute)
	h.github.rateLimitNext(suites)
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateCounter(githubrate.NewCounterWithClock(h.github.clock.Now)))
}

// A refusal on one window holds the verify loop's reads of the head until the window's limit ends.
// The loop's check before a read reads only the App's and the installation's own rows, and a whole
// read sends the head's check runs before its check suites, so a head a window's hold stopped would
// be read again at every pass, its check runs sent on the other window and thrown away. Four
// passes inside Y's hold ask GitHub for the head's check runs once; the hold counts as no failure of
// the head, and the request stays.
func TestAWindowHoldStopsTheVerifyLoopsReadsOfAHeadUntilItEnds(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
	before := h.github.count()

	for range 4 {
		h.verifyPass()
	}

	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("four verify passes inside Y's hold asked GitHub for the head's check runs %d times and its check suites %d times, want each once: the read Y refused, and none after it", runs, suites)
	}
	if failed := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]; failed.failures != 0 || !failed.retryAt.After(h.reconciler.clock()) {
		t.Fatalf("the head held by Y is remembered as %+v, want no failure and a read again once the hold ends", failed)
	}
	if !slices.ContainsFunc(h.requests(), func(listed contracts.CIVerifyRequest) bool { return listed.Revision == request.Revision }) {
		t.Fatalf("the request at revision %d is gone after its reads were held", request.Revision)
	}
}

// A window's hold on a verify head lasts through a new episode of the head. A new check run inside
// the hold makes the listener ask again in a new episode, and the verify loop asks a new episode
// afresh, whatever the last one met; but no read inside the hold can complete: its check runs
// would be sent on X and thrown away, and its check suites held at Y. Two passes after the new
// episode, inside Y's hold, ask GitHub for nothing more, and the head's record carries the hold's
// deferral for the new episode's request, at the same end: the listener counts a deferral only of
// the request it names, so without it the new request would log its ERRORs inside the hold.
func TestAWindowHoldOfAVerifyHeadLastsThroughANewEpisode(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
	before := h.github.count()
	h.verifyPass()
	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("the first verify pass asked GitHub for the check runs %d times and the check suites %d times, want each once (Y refuses the suites)", runs, suites)
	}
	lint := checkRun(2, "lint", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run, lint)
	h.post("check_run", webhookBody("check_run", lint), "d2")
	renewed := h.waitForRequest(request.Revision)
	if renewed.Episode == request.Episode {
		t.Fatalf("the listener asked again in episode %d, the first request's, want a new episode", renewed.Episode)
	}

	h.verifyPass()
	h.verifyPass()

	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("verify passes inside Y's hold, after a new episode, asked GitHub for the head's check runs %d times and its check suites %d times, want each once: the head's read is held until Y's limit ends", runs, suites)
	}
	if state := h.stateAt(gitHubRepository, 7, headSHA); state == nil || state.VerifyHeldRev != renewed.Revision || state.VerifyDeferredUntil == 0 {
		t.Fatalf("the head's record is %+v, want it to carry a deferral of the new episode's request %d", state, renewed.Revision)
	}
}

// A read request's head is held the same way: once a window's refusal stops its read, the verify
// loop reads it again only after the window's limit ends, and four passes inside Y's hold ask
// GitHub for its check runs once. The request stays, with no failure counted.
func TestAWindowHoldStopsAReadRequestsReadsUntilItEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.pass()
	running := unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-30T01:00:00Z"))
	h.post("check_run", webhookBody("check_run", running), "d1")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
	before := h.github.count()

	for range 4 {
		h.verifyPass()
	}

	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("four verify passes inside Y's hold asked GitHub for the read request's check runs %d times and its check suites %d times, want each once", runs, suites)
	}
	if failed := h.reconciler.readFailed[verifyHeadKey(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "7", SHA: headSHA})]; failed.failures != 0 || !failed.retryAt.After(h.reconciler.clock()) {
		t.Fatalf("the read request held by Y is remembered as %+v, want no failure and a read again once the hold ends", failed)
	}
	if listed := h.readRequests(); len(listed) != 1 {
		t.Fatalf("the bucket lists %d read requests after the held reads, want the one written", len(listed))
	}
}

// A window's hold longer than an hour holds the head for all of it. GitHub's wait is not cut to an
// hour, and the verify loop forgets a failed head an hour after its failure (verifyForget): a hold
// it forgot would read the head again inside it, its check runs sent on X and thrown away at Y's
// hold. Y resets two hours on and refuses the head's check suites once; passes 70 minutes later,
// on the loop's clock, still ask GitHub for nothing, count no failure and give nothing up, for a
// verify request and for a read request alike.
func TestAWindowHoldLongerThanAnHourHoldsTheHeadThroughIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read bool
	}{
		{"a verify request", false},
		{"a read request", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var h *harness
			if row.read {
				h = newHarness(t, verdictAppID)
				h.listHead()
				h.pass()
				running := unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-30T01:00:00Z"))
				h.post("check_run", webhookBody("check_run", running), "d1")
				h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
				h.writeReadRequest(fakePull{number: 7, sha: headSHA})
			} else {
				h = newVerifyHarness(t, verdictAppID)
				h.listHead()
				run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
				h.github.setCheckRuns(gitHubRepository, headSHA, run)
				h.post("check_run", webhookBody("check_run", run), "d1")
				h.waitForRequest(0)
			}
			h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
			h.github.answerOnWindow(checkSuitesPath, 2*time.Hour)
			advance := h.clockAt(h.ciClock.Now())
			before := h.github.count()

			h.verifyPass()
			advance(70 * time.Minute)
			h.verifyPass()
			h.verifyPass()

			if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
				t.Fatalf("verify passes 70 minutes into Y's two-hour hold asked GitHub for the head's check runs %d times and its check suites %d times, want each once", runs, suites)
			}
			failures := h.reconciler.verifyFailed
			if row.read {
				failures = h.reconciler.readFailed
			}
			failed, held := failures[verifyHeadKey(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "7", SHA: headSHA})]
			if !held || failed.failures != 0 || failed.gaveUp || !failed.limitUntil.After(h.reconciler.clock()) {
				t.Fatalf("the head held by Y is remembered as %+v (%t), want no failure, no give-up and the hold still to end", failed, held)
			}
		})
	}
}

// A window's hold on the verify loop's read of a request's own pull request holds the head's reads
// until it ends. GitHub still runs a check suite of the head, so the loop holds its answer and reads
// the pull request by its number (retireObsolete); Y refuses that read for two hours. The running
// suite's own retry, and the thirty minutes between such pull request reads, both pass well inside
// the hold: a loop that kept only the suite's retry would read the head whole again there, its
// check runs and suites sent and its pull request read held. Passes 70 minutes on ask GitHub for
// nothing, count no failure and give nothing up.
func TestAHoldOnTheNamedPullRequestReadHoldsTheVerifyHeadUntilItEnds(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.holdOnTwoWindows(checkRunsPath, namedPullPath)
	h.github.answerOnWindow(namedPullPath, 2*time.Hour)
	advance := h.clockAt(h.ciClock.Now())
	before := h.github.count()

	h.verifyPass()
	if pulls := len(h.github.sincePath(before, namedPullPath)); pulls != 1 {
		t.Fatalf("control: the first verify pass read the pull request %d times, want once, refused by Y", pulls)
	}
	advance(70 * time.Minute)
	h.verifyPass()
	h.verifyPass()

	runs, suites, pulls := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)), len(h.github.sincePath(before, namedPullPath))
	if runs != 1 || suites != 1 || pulls != 1 {
		t.Fatalf("verify passes 70 minutes into Y's two-hour hold asked GitHub for the head's check runs %d times, its check suites %d times and its pull request %d times, want each once", runs, suites, pulls)
	}
	failed, held := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]
	if !held || failed.failures != 0 || failed.gaveUp || !failed.limitUntil.After(h.reconciler.clock()) {
		t.Fatalf("the head held by Y is remembered as %+v (%t), want no failure, no give-up and the hold still to end", failed, held)
	}
}

// countingLeases is a lease pool that counts the leases asked of it and grants none.
type countingLeases struct {
	mu    sync.Mutex
	asked int
}

func (l *countingLeases) Acquire(context.Context) (*pgxpool.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked++
	return nil, errors.New("this test grants no lease")
}

func (l *countingLeases) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

// A verify pass that lists no request takes no lease, so a Dispatch whose listeners all run with
// ENVOY_CI_VERIFY off takes no lease connection for the loop; a pass that lists one answers it
// under the loop's lease, and a lease it cannot take answers nothing.
func TestTheVerifyLoopTakesItsLeaseOnlyWhenARequestWaits(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	leases := &countingLeases{}
	h.reconciler.VerifyLeases = leases

	h.verifyPass()
	if asked := leases.count(); asked != 0 {
		t.Fatalf("a verify pass with no request asked for the lease %d times", asked)
	}

	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	h.waitForRequest(0)
	h.verifyPass()
	if asked := leases.count(); asked != 1 {
		t.Fatalf("a verify pass with a request asked for the lease %d times, want once", asked)
	}
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("a verify pass that held no lease answered: VerifiedRev %d", state.VerifiedRev)
	}
}

// A verify pass whose delete of the request it answered the bus does not answer ends that delete
// at cistore.RecordWait (4 s) on the writer's clock and lets its ci-verify lease go there: the pass
// holds the lease while it answers, under a context with no deadline, and the delete would
// otherwise wait the bucket handle's own bound, the client's request wait (10 s in production,
// here an hour, which no row reaches). The reply hold withholds the answer to the delete of the
// head's verify request, the writer runs on a fake clock the row moves, and the lease is the
// database's, taken as the loop takes it (duty.Exclusive): a probe of the same lease from another
// connection is refused while the delete waits and taken once the pass has ended.
//
// The control is DoneVerifying with no RecordWait of its own: nothing is armed on the writer's
// clock for the delete, and the row fails at its wait for that timer, the lease still held.
func TestAVerifyPassLetsItsLeaseGoWhenADeleteIsNotAnsweredWithinRecordWait(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	h := newVerifyHarnessOn(t, verdictAppID, hold.URL(), bus.WithRequestWait(time.Hour))
	h.listHead()
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	leases, err := callers.For("CI verify test pass")
	if err != nil {
		t.Fatalf("reserve the pass's caller of the lease pool: %v", err)
	}
	probe, err := callers.For("CI verify test probe")
	if err != nil {
		t.Fatalf("reserve the probe's caller of the lease pool: %v", err)
	}
	h.reconciler.VerifyLeases = leases
	writerClock := clocktest.New(h.ciClock.Now())
	requests := cistore.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() { requests.End(h.natsGiveUp) })
	h.reconciler.Open = func() (Writer, error) {
		return cistore.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests, cistore.WithWriterClock(writerClock))
	}
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	h.waitForRequest(0)
	held := hold.Hold("$KV." + bus.CIStateBucket + ".verify." + cistore.Key(gitHubOwner, gitHubName, "7", headSHA))
	t.Cleanup(hold.Restore)
	bound := writerClock.Now().Add(cistore.RecordWait)
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.verifyPass()
	}()
	testwait.Receive(t, "the pass's delete of the request it answered, its answer withheld", held.Withheld())
	writerClock.AwaitArmedAt(t, "the delete's RecordWait", bound)
	if ran := duty.Exclusive(t.Context(), nil, probe, VerifyLease, time.Time{}, 0, func(context.Context) {}); ran {
		t.Fatal("the probe took the ci-verify lease while the pass's delete waited, want it held by the pass")
	}
	writerClock.Set(bound)
	testwait.Receive(t, "the verify pass to end once its delete's RecordWait passed", passed)
	if ran := duty.Exclusive(t.Context(), nil, probe, VerifyLease, time.Time{}, 0, func(context.Context) {}); !ran {
		t.Fatal("the probe could not take the ci-verify lease once the pass had ended, want it let go")
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "ci verify did not delete a verify request") || !strings.Contains(logs, context.DeadlineExceeded.Error()) {
		t.Fatalf("the pass logged no delete that ended at its bound:\n%s", logs)
	}
}

// writeReadRequest writes the read request the listener's summary loop writes for a head it holds
// on a run whose end may be lost (cistore's requestRead): the key `read.<record key>` and a value
// naming the head. The loop writes it only once a record is quiet for ten minutes, which no test
// waits out, so the test writes it as the loop does.
func (h *harness) writeReadRequest(pull fakePull) {
	h.t.Helper()
	h.writeReadRequestOf(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: fmt.Sprint(pull.number), SHA: pull.sha})
}

// writeReadRequestOf is writeReadRequest for a head of any repository, under the name the request
// names it by: a listener's record written in another case than Dispatch's row asks under its own
// name.
func (h *harness) writeReadRequestOf(head contracts.CIHead) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	value := fmt.Sprintf(`{"kind":"read","owner":%q,"repo":%q,"number":%q,"sha":%q}`, head.Owner, head.Repo, head.Number, head.SHA)
	if _, err := kv.Create("read."+cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), []byte(value)); err != nil {
		h.t.Fatalf("write the read request of %s/%s#%s: %v", head.Owner, head.Repo, head.Number, err)
	}
}

// readRequests is every read request the bucket holds, as the verify loop lists them.
func (h *harness) readRequests() []contracts.CIReadRequest {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		h.t.Fatalf("open a writer: %v", err)
	}
	requests, err := writer.ReadRequests(h.ctx)
	if err != nil {
		h.t.Fatalf("list the read requests: %v", err)
	}
	return requests
}

// A read request is answered by a whole read of the head and deleted: the listener held the head
// on a run whose completion webhook never came, the verify loop reads GitHub, writes the run ended
// over the running one, and the head settles. The next pass line reports what the read requests
// cost GitHub since the line before it (read_requests_read, read_request_requests), and the line
// after that reports none.
func TestAReadRequestIsAnsweredByAWholeReadAndDeleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.pass()
	settlements := h.subscribe()
	running := unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-30T01:00:00Z"))
	h.post("check_run", webhookBody("check_run", running), "d1")
	h.noSettlement(settlements, "while the record holds a running deploy")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})
	if listed := h.readRequests(); len(listed) != 1 {
		t.Fatalf("the bucket lists %d read requests, want the one written", len(listed))
	}

	h.verifyPass()

	if settled := h.settlement(settlements, "after the read request was answered"); settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the answered read request is still in the bucket: %+v", listed)
	}
	h.pass()
	line := h.passLine()
	if number(t, line, "read_requests_read") != 1 || number(t, line, "read_request_requests") != 2 {
		t.Fatalf("the pass line is %v, want one read request read in two requests", line)
	}
	h.pass()
	if line := h.passLine(); number(t, line, "read_requests_read") != 0 || number(t, line, "read_request_requests") != 0 {
		t.Fatalf("the pass line after it is %v, want the counts started again", line)
	}
}

// A read request of a head Dispatch's own row says is no longer the head of an open pull request
// -- the pull request closed, or moved on to another commit after the listener asked -- is deleted
// with no GitHub read: nothing waits on that head's settlement. The control is a request of a head
// still open at its commit, which the same verify pass reads.
func TestAReadRequestOfAClosedOrMovedHeadIsDeletedUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	closed, moved, open := head(81), head(82), head(83)
	h.seedHead(gitHubRepository, closed.number, closed.sha, "closed", longAgo)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	for _, pull := range []fakePull{closed, moved, open} {
		h.writeReadRequest(pull)
	}
	// The pull request moves on after the listener asked: its row learns another head. The verify
	// loop takes the row's head as learned after the request where its event is later than the
	// moment the bucket stored the request (openHead), so the event is that moment plus a minute:
	// both sides of the comparison are the NATS server's stamp, and neither is the test's clock.
	var asked time.Time
	for _, request := range h.readRequests() {
		if request.Head.SHA == moved.sha {
			asked = request.Created
		}
	}
	if asked.IsZero() {
		t.Fatalf("the bucket lists no read request of #%d with the moment it stored it", moved.number)
	}
	h.seedHead(gitHubRepository, moved.number, head(84).sha, "open", asked.Add(time.Minute))

	h.verifyPass()

	for _, pull := range []fakePull{closed, moved} {
		if asked := h.github.sincePath(0, runsOf(pull)); len(asked) != 0 {
			t.Fatalf("the verify loop read #%d, whose row says it is no open head at that commit: %+v", pull.number, asked)
		}
	}
	if asked := h.github.sincePath(0, runsOf(open)); len(asked) != 1 {
		t.Fatalf("the verify loop read the open head %d times, want once", len(asked))
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("read requests are left in the bucket: %+v", listed)
	}
}

// settleThroughVerify answers the listener's verify requests of the harness's head, one verify
// pass for each, until it publishes a settlement, and answers that settlement. A read that writes
// what the record lacked moves the record's snapshot, so the claim it answered gives way and the
// listener asks again; three requests bound it. After each verify pass the summary loop brings one
// of two things, a settlement or its next request, and each read that finds neither moves the
// loop's clock on (drivenUntil).
func (h *harness) settleThroughVerify(settlements *nats.Subscription) cistore.Summary {
	h.t.Helper()
	// answer is what the summary loop brought after a verify pass: a settlement waiting, or the
	// listener's next request.
	type answer struct {
		Settled bool
		Request contracts.CIVerifyRequest
	}
	request := h.waitForRequest(0)
	writer, err := h.reconciler.Open()
	if err != nil {
		h.t.Fatalf("list the verify requests: %v", err)
	}
	for range 3 {
		h.verifyPass()
		next := drivenUntil(h, fmt.Sprintf("a settlement of the head, or a verify request past revision %d", request.Revision), func() (answer, bool) {
			waiting, _, err := settlements.Pending()
			if err != nil {
				h.t.Fatalf("read the settlements waiting: %v", err)
			}
			if waiting > 0 {
				return answer{Settled: true}, true
			}
			requests, err := writer.VerifyRequests(h.ctx)
			if err != nil {
				h.t.Fatalf("list the verify requests: %v", err)
			}
			for _, asked := range requests {
				if asked.Head.SHA == headSHA && asked.Revision > request.Revision {
					return answer{Request: asked}, true
				}
			}
			return answer{}, false
		})
		if next.Settled {
			return h.settlement(settlements, fmt.Sprintf("after the verify pass that answered the request at revision %d", request.Revision))
		}
		request = next.Request
	}
	h.t.Fatal("three verify passes published no settlement")
	return cistore.Summary{}
}

// A required commit status that lands a few seconds before its head's last check run completes --
// as a repository's `ci` status from GitHub Actions does today -- reaches the settlement: the
// listener drops `status` webhooks, and with ENVOY_CI_VERIFY on, the verify read
// before each announcement takes the head's statuses where the token holds Commit statuses
// (readWhole). The status it writes moves the record's snapshot, so the claim gives way, the
// listener asks again for the new snapshot, and the settlement it then publishes names the status.
// The control is the same head under a token without Commit statuses: the read takes no statuses,
// and the settlement names none.
func TestARequiredStatusThatLandsBeforeTheLastRunEndsIsInTheSettlement(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		statuses bool
	}{
		{"a token with Commit statuses", true},
		{"a token without them, the control", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			if c.statuses {
				h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
			}
			h.listHead()
			settlements := h.subscribe()
			build := checkRun(1, "build", "completed", "success", otherApp, "2026-11-30T01:05:00Z")
			test := checkRun(2, "test", "completed", "success", otherApp, "2026-11-30T01:05:04Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, build, test)
			h.github.setStatuses(gitHubRepository, headSHA,
				object{"id": 1, "context": "ci", "state": "success", "created_at": "2026-11-30T01:05:00Z", "target_url": "https://example.invalid/ci", "description": "green"})
			h.post("check_run", webhookBody("check_run", build), "d1")
			h.post("check_run", webhookBody("check_run", test), "d2")

			settled := h.settleThroughVerify(settlements)

			if settled.Passed.Count != 2 {
				t.Fatalf("settlement = %+v, want build and test passed", settled)
			}
			named := len(settled.Statuses) == 1 && settled.Statuses[0].Context == "ci" && settled.Statuses[0].State == "success"
			if c.statuses && !named {
				t.Fatalf("the settlement names statuses %+v, want the required ci status, success", settled.Statuses)
			}
			if !c.statuses && len(settled.Statuses) != 0 {
				t.Fatalf("a read under a token without Commit statuses put statuses %+v in the settlement", settled.Statuses)
			}
		})
	}
}

// The verify loop lists the read requests at most once a ReadRequestInterval: a listing makes a
// watch of the read keys of its own, which walks the CI stream. A request written after a listing
// waits for the listing a minute on, while each verify pass between lists the verify requests from
// the process's one watch. The control is a listing at every verify pass, which answers the second
// request at once.
func TestTheVerifyLoopListsTheReadRequestsAtMostOnceAMinute(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	first, second := head(91), head(92)
	for _, pull := range []fakePull{first, second} {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-30T05:33:00Z")))
	}
	h.writeReadRequest(first)

	h.verifyPass()
	if asked := h.github.sincePath(0, runsOf(first)); len(asked) != 1 {
		t.Fatalf("the first verify pass read the requested head %d times, want once", len(asked))
	}

	h.writeReadRequest(second)
	advance(ReadRequestInterval - time.Second)
	h.verifyPass()
	if asked := h.github.sincePath(0, runsOf(second)); len(asked) != 0 {
		t.Fatalf("a verify pass inside the minute read the second request's head %d times, want none", len(asked))
	}
	if listed := h.readRequests(); len(listed) != 1 {
		t.Fatalf("the bucket holds %d read requests inside the minute, want the second one still waiting", len(listed))
	}

	advance(time.Second)
	h.verifyPass()
	if asked := h.github.sincePath(0, runsOf(second)); len(asked) != 1 {
		t.Fatalf("the verify pass a minute on read the second request's head %d times, want once", len(asked))
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("read requests are left after the listing a minute on: %+v", listed)
	}
}

// storeRow stores repository's pull request number open at sha, its event at eventAt, held by
// issue ("" for none), written straight to the table, so no writer's own spelling rule moves it.
func (h *harness) storeRow(repository string, number int64, sha string, eventAt time.Time, issue string) {
	h.t.Helper()
	h.exec(`
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, issue_key)
		values ($1, $2, $3, 'topic', 'main', 'open', $4, now(), nullif($5, ''))
	`, repository, number, sha, eventAt, issue)
}

// storeFormer stores sha as a former head of repository's pull request number, as a `synchronize`
// push that replaced it records one.
func (h *harness) storeFormer(repository string, number int64, sha string) {
	h.t.Helper()
	h.exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`, repository, number, sha)
}

// requestVerify writes a verify request of head, as a listener holding the head's settlement
// writes one, and answers it as the verify loop lists it.
func (h *harness) requestVerify(head contracts.CIHead) contracts.CIVerifyRequest {
	h.t.Helper()
	return h.waitListed(head, h.mustPutVerifyRequest(h.ciBucket(), head, 1))
}

// requestVerifyClaimed is requestVerify for a request that names claimID, as a listener that mints
// claim IDs writes one: only such a request's episode can be ended (cistore.Writer.RetireVerify).
func (h *harness) requestVerifyClaimed(head contracts.CIHead, claimID string) contracts.CIVerifyRequest {
	h.t.Helper()
	value, err := json.Marshal(map[string]any{
		"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA,
		"generation": 1, "claim_id": claimID,
	})
	if err != nil {
		h.t.Fatalf("encode the verify request of %+v: %v", head, err)
	}
	revision, err := h.ciBucket().Put(verifyRequestKey(head), value)
	if err != nil {
		h.t.Fatalf("write the verify request of %+v: %v", head, err)
	}
	return h.waitListed(head, revision)
}

// requireNoVerifyRequest fails the test while the verify loop's listing still holds a request of
// head: an answered or given-up request is deleted, and the listing lets it go at once.
func (h *harness) requireNoVerifyRequest(head contracts.CIHead, why string) {
	h.t.Helper()
	if got := h.listing(); got.Err != nil || got.holdsHead(head) {
		h.t.Fatalf("%s: the verify requests listed are %+v (error %v), want none of %+v", why, got.Requests, got.Err, head)
	}
}

// Neither a read request nor a verify request of a former head of an open pull request -- a head a
// `synchronize` push replaced -- is read from GitHub, nor is anything of it written: a request of a
// head already replaced is deleted unread, and a verify request marks the issue that holds the
// pull request first, so the check states settler publishes what the record holds there, and then
// has its episode ended (cistore.Writer.RetireVerify) and is deleted; one that names no claim, an
// episode no retirement may end, keeps its hold and is marked once. A push while GitHub answers
// writes nothing, the final check being made under the lock of the pull request's head, also where
// the rows could not be read before GitHub was asked, and where they cannot be read under the lock
// though they were before; a push that comes while that lock is held waits until the record and
// the answer are written. A permanent refusal at a current head marks the issue before the request
// is deleted, and a verification that is answered marks nothing, its settlement being the
// listener's. The controls are a verify loop that reads every request's head, under which the
// first row reads H1; one that deletes the request with no retirement, under which the second row
// deletes it; one that writes with no final check, under which the third and fourth rows write H1's
// record; one that writes with no lock where the first read of the rows failed, under which the
// fifth row writes it; one that writes where the read under the lock failed, under which the sixth
// row writes it; and one that marks on every answer, under which the last row is marked.
func TestVerifySkipsFormerHeadReadAndMarksHoldingIssues(t *testing.T) {
	t.Parallel()
	pull, pushed := head(51), head(5151)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "51", SHA: pull.sha}
	// formerClaim is the claim a verify request of the former head names, so its episode can end.
	const formerClaim = "former-head-claim"
	arrange := func(t *testing.T) (*harness, string) {
		t.Helper()
		h := newHarness(t, verdictAppID)
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		issue := h.issueInRepository(gitHubRepository, pull.number)
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			runAt(pull, 1, "lint", "completed", "success", "2026-11-05T03:01:00Z"),
			runAt(pull, 2, "test", "completed", "success", "2026-11-05T03:02:00Z"))
		return h, issue
	}
	// lint is the record a webhook wrote, which a verify request is the answer to.
	lint := runAt(pull, 1, "lint", "completed", "success", "2026-11-05T03:01:00Z")

	t.Run("the requests of a head a push already replaced are not read", func(t *testing.T) {
		t.Parallel()
		h, issue := arrange(t)
		h.push(gitHubRepository, pull.number, pull.sha, pushed.sha)
		h.writeReadRequest(pull)
		h.requestVerifyClaimed(asked, formerClaim)
		mark, sent := h.lastMark(), h.github.count()

		h.verifyPass()

		if requests := h.requestedAt(sent, pull.sha); len(requests) != 0 {
			t.Fatalf("the verify loop read the former head from GitHub: %+v", requests)
		}
		if listed := h.readRequests(); len(listed) != 0 {
			t.Fatalf("the read request of the former head is left in the bucket: %+v", listed)
		}
		h.requireNoVerifyRequest(asked, "after the verify pass")
		h.requireMarks(mark, map[string]int{issue: 1}, "the verify request of the former head")
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
			t.Fatalf("the verify loop wrote a record of the former head: %+v", state)
		}
	})

	t.Run("a verify request of a former head that names no claim keeps its hold and is marked once", func(t *testing.T) {
		t.Parallel()
		h, issue := arrange(t)
		h.push(gitHubRepository, pull.number, pull.sha, pushed.sha)
		request := h.requestVerify(asked)
		mark, sent := h.lastMark(), h.github.count()

		h.verifyPass()
		h.verifyPass()

		if requests := h.requestedAt(sent, pull.sha); len(requests) != 0 {
			t.Fatalf("the verify loop read the former head from GitHub: %+v", requests)
		}
		if got := h.listing(); got.Err != nil || !got.holds(asked, request.Revision) {
			t.Fatalf("the request that names no claim is gone: the verify requests listed are %+v (error %v)", got.Requests, got.Err)
		}
		h.requireMarks(mark, map[string]int{issue: 1}, "two passes over the request that names no claim")
		if !h.logged("ci verify left the request of a former head with its listener") {
			t.Fatalf("the verify loop did not say it left the request with its listener:\n%s", h.logs.String())
		}
	})

	t.Run("a push while GitHub answers a read request writes nothing of the head", func(t *testing.T) {
		t.Parallel()
		h, _ := arrange(t)
		h.post("check_run", webhookFor("check_run", unfinished(runAt(pull, 2, "test", "in_progress", "", "2026-11-05T03:01:30Z")), pull.number), "d1")
		h.writeReadRequest(pull)
		h.github.onRequest(runsOf(pull), func() {
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, pushed.sha); err != nil {
				t.Errorf("push #%d on while GitHub answers: %v", pull.number, err)
			}
		})

		h.verifyPass()

		if requests := h.github.sincePath(0, runsOf(pull)); len(requests) != 1 {
			t.Fatalf("the verify loop read the head %d times, want once", len(requests))
		}
		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["test"].Status != "in_progress" {
			t.Fatalf("the former head's record is %+v, want test still in progress: nothing GitHub answered is written", state)
		}
		if listed := h.readRequests(); len(listed) != 0 {
			t.Fatalf("the read request is left in the bucket: %+v", listed)
		}
		if !h.logged("ci verify wrote nothing of a held head it read: its pull request moved on while GitHub answered") {
			t.Fatalf("the verify loop did not say it wrote nothing of the head:\n%s", h.logs.String())
		}
	})

	t.Run("a push while GitHub answers a verify request writes no record and no answer and marks the issue", func(t *testing.T) {
		t.Parallel()
		h, issue := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		h.requestVerifyClaimed(asked, formerClaim)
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

		h.verifyPass()

		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil {
			t.Fatal("the former head's record is gone")
		}
		if _, written := state.Checks["test"]; written || state.VerifiedRev != 0 {
			t.Fatalf("the former head's record is %+v, want neither the missed test nor an answer written", state)
		}
		h.requireMarks(moved.Load(), map[string]int{issue: 1}, "the verify request whose head became a former head")
		h.requireNoVerifyRequest(asked, "after the verify pass")
	})

	t.Run("a push while GitHub answers a verify request whose rows were unreadable before writes nothing", func(t *testing.T) {
		t.Parallel()
		h, issue := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		h.requestVerifyClaimed(asked, formerClaim)
		h.hideProofRows()
		var moved atomic.Int64
		h.github.onRequest(runsOf(pull), func() {
			if _, err := h.pool.Exec(h.ctx, `alter table unavailable_pull_request_heads rename to pull_request_heads`); err != nil {
				t.Errorf("make the rows readable again while GitHub answers: %v", err)
			}
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, pushed.sha); err != nil {
				t.Errorf("push #%d on while GitHub answers: %v", pull.number, err)
			}
			var newest int64
			if err := h.pool.QueryRow(h.ctx, `select coalesce(max(id), 0) from check_states_owed`).Scan(&newest); err != nil {
				t.Errorf("read the newest mark: %v", err)
			}
			moved.Store(newest)
		})

		h.verifyPass()

		if requests := h.github.sincePath(0, runsOf(pull)); len(requests) != 1 {
			t.Fatalf("the verify loop read the head %d times, want once: its first read of the rows failed", len(requests))
		}
		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil {
			t.Fatal("the former head's record is gone")
		}
		if _, written := state.Checks["test"]; written || state.VerifiedRev != 0 {
			t.Fatalf("the former head's record is %+v, want neither the missed test nor an answer written", state)
		}
		h.requireMarks(moved.Load(), map[string]int{issue: 1}, "the verify request whose head became a former head")
		h.requireNoVerifyRequest(asked, "after the verify pass")
	})

	t.Run("a push while GitHub answers and a failed read under the lock write nothing and keep the request", func(t *testing.T) {
		t.Parallel()
		h, _ := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		request := h.requestVerifyClaimed(asked, formerClaim)
		h.github.onRequest(runsOf(pull), func() {
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, pushed.sha); err != nil {
				t.Errorf("push #%d on while GitHub answers: %v", pull.number, err)
			}
			if _, err := h.pool.Exec(h.ctx, `alter table pull_request_heads rename to unavailable_pull_request_heads`); err != nil {
				t.Errorf("make the rows unreadable while GitHub answers: %v", err)
			}
		})

		h.verifyPass()

		if requests := h.github.sincePath(0, runsOf(pull)); len(requests) != 1 {
			t.Fatalf("the verify loop read the head %d times, want once", len(requests))
		}
		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil {
			t.Fatal("the head's record is gone")
		}
		if _, written := state.Checks["test"]; written || state.VerifiedRev != 0 {
			t.Fatalf("the head's record is %+v, want neither the missed test nor an answer written", state)
		}
		if got := h.listing(); got.Err != nil || !got.holds(asked, request.Revision) {
			t.Fatalf("the request is gone: the verify requests listed are %+v (error %v)", got.Requests, got.Err)
		}
		if !h.logged("ci verify did not answer a verify request: the pull request's head was not read under its lock") {
			t.Fatalf("the verify loop did not say it answered nothing:\n%s", h.logs.String())
		}
	})

	t.Run("a push that waits on the lock until the record and the answer are written", func(t *testing.T) {
		t.Parallel()
		h, _ := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		request := h.requestVerify(asked)
		var done <-chan error
		early := false
		h.reconciler.hooks = &passHooks{headLocked: func(_ string, number int, sha string) {
			if sha == pull.sha {
				early, done = h.pushWhileLocked(gitHubRepository, int64(number), pull.sha, pushed.sha)
			}
		}}

		h.verifyPass()

		if done == nil {
			t.Fatal("the verify loop wrote the head's record holding no lock of the pull request's head")
		}
		if early {
			t.Fatal("the push committed while the verify loop held the lock of the pull request's head")
		}
		if err := testwait.Receive(t, "the push that waited on the lock", done); err != nil {
			t.Fatalf("the push after the answer: %v", err)
		}
		h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil || state.Checks["test"].Conclusion != "success" || state.VerifiedRev < request.Revision {
			t.Fatalf("the head's record is %+v, want the missed test and the answer at revision %d, written before the push", state, request.Revision)
		}
	})

	t.Run("a refusal for good at a current head marks the issue before the request is deleted", func(t *testing.T) {
		t.Parallel()
		h, issue := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		h.requestVerify(asked)
		h.github.answerStatus(runsOf(pull), http.StatusNotFound)
		mark := h.lastMark()

		h.verifyPass()

		if lines := h.lines(verifyGaveUp); len(lines) != 1 {
			t.Fatalf("a read GitHub answered 404 logged %d give-ups, want 1", len(lines))
		}
		h.requireMarks(mark, map[string]int{issue: 1}, "the refused verification")
		h.requireNoVerifyRequest(asked, "after the give-up")
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != 0 {
			t.Fatalf("the head's record is %+v, want no answer written", state)
		}
	})

	t.Run("an answered verification marks nothing", func(t *testing.T) {
		t.Parallel()
		h, _ := arrange(t)
		h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
		request := h.requestVerify(asked)
		mark := h.lastMark()

		h.verifyPass()

		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil || state.Checks["test"].Conclusion != "success" || state.VerifiedRev < request.Revision {
			t.Fatalf("the head's record is %+v, want the missed test and the answer at revision %d", state, request.Revision)
		}
		h.requireMarks(mark, map[string]int{}, "the answered verification")
		h.requireNoVerifyRequest(asked, "after the answer")
	})
}

// formerRequestNames is every name a request or the row of the test below spells the repository
// by, each of which the stand-in answers a read of the former head under, so a read under any of
// them is one the test counts.
var formerRequestNames = []string{"acme/tools", "Acme/Tools"}

// A read request and a verify request of a former head written in another case than the pull
// request's row are judged by the row that wins across every case spelling of the repository
// (authoritativeHead), read before anything of it is tested: neither the verify loop nor a pass
// reads the former head from GitHub or writes anything of it, both requests are deleted, and the
// verify request marks the issue that holds the pull request before it goes. The control is a match
// of lower(repo) against names kept in their own case, which reads the former head.
func TestARequestInAnotherCaseForAFormerHeadIsNotReadFromGitHub(t *testing.T) {
	t.Parallel()
	const number = 70
	former, current := head(7001), head(7002)
	h := newHarness(t, verdictAppID)
	issue := h.newIssue()
	h.storeRow("acme/tools", number, current.sha, longAgo, issue)
	h.storeFormer("acme/tools", number, former.sha)
	for _, name := range formerRequestNames {
		h.github.setRepository(name, name, repositoryID)
		h.github.setCheckRuns(name, former.sha, atHead(name, former.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	}
	asked := contracts.CIHead{Owner: "Acme", Repo: "Tools", Number: strconv.Itoa(number), SHA: former.sha}
	h.writeReadRequestOf(asked)
	h.requestVerifyClaimed(asked, "former-head-claim")
	mark := h.lastMark()

	h.verifyPass()

	if requests := h.requestedAt(0, former.sha); len(requests) != 0 {
		t.Fatalf("the verify loop read the former head from GitHub: %+v", requests)
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the read request is left in the bucket: %+v", listed)
	}
	h.requireNoVerifyRequest(asked, "after the verify pass")
	h.requireMarks(mark, map[string]int{issue: 1}, "the verify request of the former head")

	h.pass()

	if requests := h.requestedAt(0, former.sha); len(requests) != 0 {
		t.Fatalf("the pass read the former head from GitHub: %+v", requests)
	}
	for _, name := range formerRequestNames {
		if record := h.stateAt(name, number, former.sha); record != nil {
			t.Fatalf("a record of the former head was written under %s: %+v", name, record)
		}
	}
}
