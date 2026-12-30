package cireconcile

import (
	"cmp"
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

type endingRecorder struct {
	*cirecordtest.Store
	check string
}

func (r endingRecorder) Record(ctx context.Context, observation contracts.CIObservation) (cirecord.Decision, error) {
	if observation.CheckName == r.check {
		ended, cancel := context.WithCancel(ctx)
		cancel()
		ctx = ended
	}
	return r.Store.Record(ctx, observation)
}

func (h *harness) failWebhookWritesOf(check string) {
	h.t.Helper()
	h.webhook = webhooktest.GitHubHandler(webhookSecret, "@legion", h.verdict, h.bus, endingRecorder{Store: h.listener, check: check})
}

func (h *harness) mountWebhook() {
	h.webhook = webhooktest.GitHubHandler(webhookSecret, "@legion", h.verdict, h.bus, h.listener)
}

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

func runAt(pull fakePull, id int64, name, status, conclusion, observedAt string) object {
	return atHead(gitHubRepository, pull.sha, checkRun(id, name, status, conclusion, otherApp, observedAt))
}

func (h *harness) requests() []contracts.CIVerifyRequest {
	h.t.Helper()
	got := h.listing()
	if got.Err != nil {
		h.t.Fatalf("list the verify requests: %v", got.Err)
	}
	return got.Requests
}

func (h *harness) waitForRequest(after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return h.waitForRequestOf(headSHA, after)
}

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

func (h *harness) waitForState(why string, done func(cirecord.State) bool) cirecord.State {
	h.t.Helper()
	return drivenUntil(h, why, func() (cirecord.State, bool) {
		state, _, ok := h.record()
		return state, ok && done(state)
	})
}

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
	state := h.waitForState("the verify read was not answered", func(st cirecord.State) bool { return st.VerifiedRev >= request.Revision })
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

			h.github.answerStatus(row.path, http.StatusBadGateway)
			before := h.github.count()
			h.verifyPass()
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

func TestAVerifyRequestIsStillAnsweredAfterWorkflowListingFailure(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusForbidden} {
		t.Run(fmt.Sprintf("status=%d", status), func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			pull := fakePull{number: 7, sha: headSHA}
			run := actionsRun(pull, 1, "ci-ok")
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
			h.post("check_run", webhookBody("check_run", run), "d1")
			suite := checkSuite(900, "completed", "success", githubActionsApp, run["completed_at"].(string))
			suite["latest_check_runs_count"] = 1
			h.post("check_suite", webhookBody("check_suite", suite), "suite-completed")
			request := h.waitForRequest(0)

			h.github.answerStatus(workflowRunsPath, status)
			before := h.github.count()
			h.verifyPass()

			if got := h.workflowRunListings(before, pull); got != 1 {
				t.Fatalf("the verify pass listed workflow runs %d times, want once", got)
			}
			settled := h.settlement(settlements, "after a verify read whose workflow listing failed")
			if settled.Passed.Count != 1 {
				t.Fatalf("settlement = %+v, want ci-ok passed", settled)
			}
			state, _, ok := h.record()
			if !ok || state.VerifiedRev != request.Revision {
				t.Fatalf("record = (%+v, ok=%t), want VerifiedRev %d", state, ok, request.Revision)
			}
			if facts, found := state.SuiteFacts["900"]; found {
				t.Fatalf("failed workflow listing wrote suite 900 facts or Listed mark: %+v", facts)
			}
			if left := h.requests(); len(left) != 0 {
				t.Fatalf("the answered verify request is still held: %+v", left)
			}
		})
	}
}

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

type settlementPublisherFunc func(contracts.Envelope) error

func (publish settlementPublisherFunc) Publish(event contracts.Envelope) error {
	return publish(event)
}

func newSettlementAckTimeoutHarness(t *testing.T, stored bool, configure ...func(*harness)) (*harness, contracts.CIVerifyRequest, contracts.Envelope, <-chan contracts.Envelope) {
	t.Helper()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	h.verify = true
	for _, apply := range configure {
		apply(h)
	}
	first := make(chan contracts.Envelope, 1)
	retried := make(chan contracts.Envelope, 1)
	timedOut := false
	h.startListenerWithPublisher(settlementPublisherFunc(func(event contracts.Envelope) error {
		if timedOut {
			select {
			case retried <- event:
			default:
			}
			return h.bus.Publish(event)
		}
		timedOut = true
		if stored {
			if err := h.bus.Publish(event); err != nil {
				t.Errorf("store the first settlement: %v", err)
				return err
			}
		}
		first <- event
		return errors.Join(envoybustest.ErrUnacknowledged, context.DeadlineExceeded)
	}))
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.verifyPass()
	event := drivenUntil(h, "the first publish whose acknowledgement times out", func() (contracts.Envelope, bool) {
		select {
		case event := <-first:
			return event, true
		default:
			return contracts.Envelope{}, false
		}
	})
	if runs, suites := len(h.github.sincePath(0, checkRunsPath)), len(h.github.sincePath(0, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("initial verification made %d check-run and %d check-suite GETs, want one of each", runs, suites)
	}
	if state, _, ok := h.record(); !ok || state.SettledEmitted {
		t.Fatalf("settlement marked before the acknowledgement: found %t, state %+v", ok, state)
	}
	return h, request, event, retried
}

func (h *harness) awaitSettlementRetry(request contracts.CIVerifyRequest) bool {
	h.t.Helper()
	reasked := drivenUntil(h, "the retry to settle or request another GitHub read", func() (bool, bool) {
		for _, pending := range h.requests() {
			if pending.Head.SHA == headSHA && pending.Revision > request.Revision {
				return true, true
			}
		}
		state, _, ok := h.record()
		return false, ok && state.SettledEmitted
	})
	h.verifyPass()
	return reasked
}

func TestSettlementAckTimeoutDoesNotRereadGitHub(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		stored  bool
		restart bool
	}{
		{name: "stored", stored: true},
		{name: "not_stored"},
		{name: "stored_before_takeover", stored: true, restart: true},
		{name: "not_stored_before_takeover", restart: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			h, request, event, attempts := newSettlementAckTimeoutHarness(t, scenario.stored)
			before := len(h.github.received())
			if got, err := h.bus.LastStoredSequence(h.natsGiveUp, checksSubject); err != nil || (got != 0) != scenario.stored {
				t.Fatalf("the first publish left stream sequence %d (%v), want stored=%t", got, err, scenario.stored)
			}
			if scenario.restart {
				h.stopLoop()
				h.ciClock.Advance(5 * time.Minute)
				confirmed := make(chan contracts.Envelope, 1)
				h.startListenerWithPublisher(settlementPublisherFunc(func(retry contracts.Envelope) error {
					if err := h.bus.Publish(retry); err != nil {
						return err
					}
					select {
					case confirmed <- retry:
					default:
					}
					return nil
				}))
				attempts = confirmed
			}
			reasked := h.awaitSettlementRetry(request)
			if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 0 || suites != 0 {
				t.Fatalf("publish retry made %d check-run and %d check-suite GETs, want zero of each", runs, suites)
			}
			if requests := h.github.received()[before:]; len(requests) != 0 {
				t.Fatalf("publish retry sent unexpected GitHub requests: %+v", requests)
			}
			if reasked {
				t.Fatal("publish retry queued another GitHub verification")
			}
			if state, _, ok := h.record(); !ok || !state.SettledEmitted || state.Generation != request.Episode {
				t.Fatalf("unchanged head settled=%t found=%t at generation %d, want it settled at generation %d",
					state.SettledEmitted, ok, state.Generation, request.Episode)
			}
			retry := testwait.Receive(t, "the retried settlement", attempts)
			if got, want := envoybustest.StoredMsgID(retry), envoybustest.StoredMsgID(event); got != want {
				t.Fatalf("retry sent JetStream message ID %q, want %q", got, want)
			}
			if retry.DedupeKey != event.DedupeKey {
				t.Fatalf("retry sent dedupe key %q, want %q", retry.DedupeKey, event.DedupeKey)
			}
			info, err := h.bus.JS().StreamInfo(envoybustest.StreamConfig().Name, &nats.StreamInfoRequest{SubjectsFilter: checksSubject})
			if err != nil {
				t.Fatalf("read the stream's settlement count: %v", err)
			}
			if got := info.State.Subjects[checksSubject]; got != 1 {
				t.Fatalf("stream stored %d settlements, want exactly one", got)
			}
			message, err := h.bus.LastStoredMessage(h.natsGiveUp, checksSubject)
			if err != nil {
				t.Fatalf("read the stored settlement: %v", err)
			}
			var published contracts.Envelope
			if err := json.Unmarshal(message.Data, &published); err != nil {
				t.Fatalf("decode the stored settlement: %v", err)
			}
			if published.EventID != event.EventID || message.MsgID != envoybustest.StoredMsgID(event) || published.Payload != event.Payload {
				t.Fatalf("retry stored event %s with message ID %q, want original event %s with message ID %q and identical payload",
					published.EventID, message.MsgID, event.EventID, envoybustest.StoredMsgID(event))
			}
		})
	}
}

func TestSettlementAckTimeoutRetriesTheOriginalPayloadAfterAMergeWindowRun(t *testing.T) {
	t.Parallel()
	h, request, first, attempts := newSettlementAckTimeoutHarness(t, false, func(h *harness) {
		h.mergeWindowApp = strconv.Itoa(otherApp)
	})
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run",
		checkRun(2, "merge-window", "completed", "success", otherApp, "2026-11-22T00:06:00Z")), "d2")

	h.awaitSettlementRetry(request)
	retry := testwait.Receive(t, "the retry after the merge-window run", attempts)
	if retry.Payload != first.Payload {
		t.Fatalf("retry changed the original payload:\nfirst: %s\nretry: %s", first.Payload, retry.Payload)
	}
	h.settlement(settlements, "the original publication")
	followup := h.settlement(settlements, "the settlement including the merge-window run")
	if !slices.ContainsFunc(followup.CheckRuns, func(run cirecord.CheckRunRef) bool { return run.ID == 2 && run.Name == "merge-window" }) {
		t.Fatalf("the follow-up omitted the merge-window run: %+v", followup.CheckRuns)
	}
	if runs, suites := len(h.github.sincePath(0, checkRunsPath)), len(h.github.sincePath(0, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("both publications made %d check-run and %d check-suite GETs, want one of each", runs, suites)
	}
}

func TestSettlementAckTimeoutDoesNotRepeatAnAnsweredRequestWhoseDeleteFailed(t *testing.T) {
	t.Parallel()
	var refused []uint64
	h, request, _, _ := newSettlementAckTimeoutHarness(t, true, func(h *harness) {
		open := h.reconciler.Open
		h.reconciler.Open = func() (Writer, error) {
			writer, err := open()
			if err != nil {
				return nil, err
			}
			return &proofWriter{Writer: writer, deleteRequest: func(_ context.Context, asked contracts.CIVerifyRequest) error {
				refused = append(refused, asked.Revision)
				return context.DeadlineExceeded
			}}, nil
		}
	})
	if !slices.Equal(refused, []uint64{request.Revision}) || !holdsRequest(h.requests(), request) {
		t.Fatalf("failed delete left requests %+v after refusing revisions %v, want answered revision %d retained",
			h.requests(), refused, request.Revision)
	}
	before := len(h.github.received())
	h.verifyPass()
	if requests := h.github.received()[before:]; len(requests) != 0 {
		t.Fatalf("publish timeout left an answered request that sent GitHub requests: %+v", requests)
	}
	if !slices.Equal(refused, []uint64{request.Revision, request.Revision}) {
		t.Fatalf("deletion attempts were for revisions %v, want two attempts on revision %d", refused, request.Revision)
	}
}

func TestSettlementAckTimeoutRetriesWithTheSameJetStreamMessageID(t *testing.T) {
	t.Parallel()
	h, request, first, attempts := newSettlementAckTimeoutHarness(t, true)
	h.awaitSettlementRetry(request)
	h.waitForState("the retried publication to be confirmed", func(st cirecord.State) bool { return st.SettledEmitted })
	retry := testwait.Receive(t, "the retried send to JetStream", attempts)
	if got, want := envoybustest.StoredMsgID(retry), envoybustest.StoredMsgID(first); want == "" || got != want {
		t.Fatalf("retry sent JetStream message ID %q, want the first send's ID %q (first dedupe key %q, retry dedupe key %q)",
			got, want, first.DedupeKey, retry.DedupeKey)
	}
}

func TestChangedCheckRunAfterSettlementAckTimeoutRereadsGitHub(t *testing.T) {
	t.Parallel()
	h, request, _, _ := newSettlementAckTimeoutHarness(t, false)
	settlements := h.subscribe()
	before := len(h.github.received())
	run := checkRun(2, "ci-ok", "completed", "failure", otherApp, "2026-11-22T00:06:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d2")
	reasked := drivenUntil(h, "the changed run to request a verification or settle", func() (bool, bool) {
		for _, pending := range h.requests() {
			if pending.Head.SHA == headSHA && pending.Revision > request.Revision {
				return true, true
			}
		}
		state, _, ok := h.record()
		return false, ok && state.SettledEmitted && state.Checks["ci-ok"].CheckRunID == 2
	})
	h.verifyPass()
	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("changed check run made %d check-run and %d check-suite GETs, want one of each (new request: %t)", runs, suites, reasked)
	}
	if !reasked {
		t.Fatal("the changed check settled without a newer verification request")
	}
	if settled := h.settlement(settlements, "after verifying the changed check run"); settled.Failed.Count != 1 {
		t.Fatalf("settlement for the changed check run = %+v, want ci-ok failed", settled)
	}
}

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

const verifyGaveUp = "ci verify gave up an episode: no later read of the head mends its failure"

const verifyHeld = "ci verify held its answer: GitHub still runs a check suite of the head"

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
	js, err := h.bus.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(cievidence.BucketName)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	requestKey := "verify." + cirecord.Key(request.Head.Owner, request.Head.Repo, request.Head.Number, request.Head.SHA)
	asked, err := kv.Get(requestKey)
	if err != nil {
		t.Fatalf("read the request: %v", err)
	}
	h.github.answerStatus(checkRunsPath, http.StatusNotFound)

	h.verifyPass()
	lines := h.lines(verifyGaveUp)
	if len(lines) != 1 {
		t.Fatalf("a read GitHub answered 404 logged %d give-ups, want 1:\n%s", len(lines), h.logs.String())
	}
	if want, gaveUp := request.Head, lines[0]; gaveUp["level"] != "ERROR" || gaveUp["repository"] != want.Owner+"/"+want.Repo || gaveUp["pr"] != want.Number || gaveUp["sha"] != want.SHA ||
		gaveUp["reason"] != "GitHub's answer for the head was not read whole" {
		t.Fatalf("the give-up of the episode logged %v; want an ERROR naming %s/%s#%s at %s and the reason its read failed", gaveUp, want.Owner, want.Repo, want.Number, want.SHA)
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

const readGaveUp = "ci verify gave up a read request: no later read of the head mends its failure"

func TestAGivenUpReadRequestLogsItsGiveUp(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	pull := head(231)
	h.askRead(pull)
	h.github.answerStatus(runsOf(pull), http.StatusNotFound)

	h.verifyPass()
	advance(verifyRetry)
	h.verifyPass()
	lines := h.lines(readGaveUp)
	if len(lines) != 1 {
		t.Fatalf("a read request whose head's check runs GitHub answered 404 logged %d give-ups over two listings, want 1:\n%s", len(lines), h.logs.String())
	}
	want, gaveUp := ciHeadOf(pull), lines[0]
	if gaveUp["level"] != "ERROR" || gaveUp["repository"] != want.Owner+"/"+want.Repo || gaveUp["pr"] != want.Number || gaveUp["sha"] != want.SHA ||
		gaveUp["reason"] != "GitHub's answer for the head was not read whole" {
		t.Fatalf("the give-up of the read request of #%d logged %v; want an ERROR naming %s/%s#%s at %s and the reason its read failed", pull.number, gaveUp, want.Owner, want.Repo, want.Number, want.SHA)
	}
	if held := h.readRequests(); len(held) != 0 {
		t.Fatalf("after its give-up the bucket still holds the read request: %+v", held)
	}
}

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
		{"the answer's own write past the record's bound", fmt.Errorf("mark verified: %w", envoybustest.ErrTooLarge), true},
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

func TestVerifyEveryReplacesEachWaitOfTheVerifyLoop(t *testing.T) {
	t.Parallel()
	const (
		every = 17 * time.Second
		took  = 3 * time.Second
	)
	pull := head(741)
	failing := func(ask func(*harness)) func(*harness) string {
		return func(h *harness) string {
			ask(h)
			h.github.answerStatus(runsOf(pull), http.StatusBadGateway)
			return runsOf(pull)
		}
	}
	held := func(suite object, runs ...object) func(*harness) string {
		suite["latest_check_runs_count"] = 1
		return func(h *harness) string {
			h.listHead()
			run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, append(slices.Clone(runs), run)...)
			h.github.setCheckSuites(gitHubRepository, headSHA, suite)
			h.post("check_run", webhookBody("check_run", run), "d1")
			h.waitForRequest(0)
			return checkRunsPath
		}
	}
	quietSince := harnessStart.Add(30*time.Second - actionsSuiteQuiet).Format(time.RFC3339)
	quietSuite := checkSuite(902, "in_progress", "", actionsApp, quietSince)
	quietSuite["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
	quietRun := checkRun(2, "quality-report", "completed", "success", actionsApp, quietSince)
	quietRun["check_suite"] = object{"id": 902}
	reads := []struct {
		name            string
		begin           func(*harness) string
		usual, replaced []time.Duration
	}{
		{
			name:  "failed verify answers",
			begin: failing(func(h *harness) { h.askVerify(h.ciBucket(), pull) }),
			usual: []time.Duration{verifyRetry, 2 * verifyRetry}, replaced: []time.Duration{every, every},
		},
		{
			name:  "failed read answers",
			begin: failing(func(h *harness) { h.askRead(pull) }),
			usual: []time.Duration{verifyRetry, 2 * verifyRetry}, replaced: []time.Duration{every, every},
		},
		{
			name:  "answers another App's suite holds",
			begin: held(checkSuite(901, "in_progress", "", otherApp, "2026-11-22T00:05:01Z")),
			usual: []time.Duration{verifyRetry, verifyRetry}, replaced: []time.Duration{every, every},
		},
		{
			name:  "answers a quiet hold holds, read at its end where that is sooner",
			begin: held(quietSuite, quietRun),
			usual: []time.Duration{30 * time.Second}, replaced: []time.Duration{every, 30*time.Second - every},
		},
	}
	passes := []struct {
		name   string
		status int
		from   time.Duration
	}{
		{name: "the next pass from the start of one that answered its request"},
		{name: "the next pass from the end of one whose request failed", status: http.StatusBadGateway, from: took},
	}
	for _, value := range []time.Duration{0, every} {
		begin := func(t *testing.T) (*harness, *clocktest.Fake) {
			h := newVerifyHarness(t, verdictAppID)
			bound := clocktest.New(harnessStart)
			h.reconciler.passClock, h.reconciler.VerifyEvery = bound, value
			return h, bound
		}
		for _, pass := range passes {
			t.Run(fmt.Sprintf("VerifyEvery %v/%s", value, pass.name), func(t *testing.T) {
				t.Parallel()
				h, bound := begin(t)
				h.askRead(pull)
				h.github.answerStatus(runsOf(pull), pass.status)
				h.github.onRequest(runsOf(pull), func() { bound.Advance(took) })
				next := h.reconciler.Verify(h.ctx)
				if ran := bound.Now().Sub(harnessStart); ran != took {
					t.Fatalf("the pass took %v, want the %v of its one GitHub read", ran, took)
				}
				if due, want := next.Sub(harnessStart), pass.from+cmp.Or(value, VerifyInterval); due != want {
					t.Fatalf("the next pass is due %v after the start of the one before, want %v", due, want)
				}
			})
		}
		for _, row := range reads {
			t.Run(fmt.Sprintf("VerifyEvery %v/%s", value, row.name), func(t *testing.T) {
				t.Parallel()
				h, _ := begin(t)
				path := row.begin(h)
				advance := h.clockAt(harnessStart)
				waits := row.usual
				if value != 0 {
					waits = row.replaced
				}
				h.verifyPass()
				for i, wait := range waits {
					advance(wait - time.Second)
					h.verifyPass()
					if got := h.github.countPath(path); got != i+1 {
						t.Fatalf("a second before %v had passed since read %d, the head has %d reads", wait, i+1, got)
					}
					advance(time.Second)
					h.verifyPass()
					if got := h.github.countPath(path); got != i+2 {
						t.Fatalf("%v after read %d, the head has %d reads, want one more", wait, i+1, got)
					}
				}
			})
		}
	}
}

func TestTheVerifyLoopAnswersPastAGitHubActionsSuiteLeftOpenOnlyOnceItsRunsAreQuiet(t *testing.T) {
	t.Parallel()
	const (
		answeredPast = "ci verify answered past an open GitHub Actions suite whose runs all completed"
		stuck        = 129499110207
		stuckID      = "129499110207"
	)
	readAt := harnessStart
	at := func(by time.Duration) string { return readAt.Add(by).Format(time.RFC3339) }
	suite := func(id int64, status string, appID int, slug string, runs int, updatedAt string) object {
		listed := checkSuite(id, status, "", appID, updatedAt)
		listed["app"] = object{"id": appID, "slug": slug}
		listed["latest_check_runs_count"] = runs
		return listed
	}
	run := func(id int64, name, status string, appID int, suiteID int64, completedAt string) object {
		conclusion := ""
		if status == "completed" {
			conclusion = "success"
		}
		listed := checkRun(id, name, status, conclusion, appID, completedAt)
		listed["check_suite"] = object{"id": suiteID}
		return listed
	}
	begin := func(t *testing.T, posted object, runs, suites []object) (*harness, contracts.CIVerifyRequest, func(time.Duration)) {
		t.Helper()
		h := newVerifyHarness(t, verdictAppID)
		h.listHead()
		advance := h.clockAt(readAt)
		h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
		h.github.setCheckSuites(gitHubRepository, headSHA, suites...)
		h.post("check_run", webhookBody("check_run", posted), "d1")
		if posted["app"].(object)["id"] == actionsApp {
			// The listener saw the completion; Verify still sees an open suite in GitHub's listing.
			local := suite(stuck, "completed", actionsApp, "github-actions", 1, posted["completed_at"].(string))
			local["conclusion"] = "success"
			h.post("check_suite", webhookBody("check_suite", local), "suite-completed")
		}
		return h, h.waitForRequest(0), advance
	}
	verified := func(h *harness) uint64 {
		state, _, _ := h.record()
		return state.VerifiedRev
	}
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
	verifyRetired          = "ci verify retired an obsolete episode"
	verifyFoundEnded       = "ci verify found an obsolete episode already ended"
	verifyFormerEnded      = "ci verify ended the episode of a former head"
	verifyFormerFoundEnded = "ci verify found the episode of a former head already ended"
	verifyStillWaiting     = "checks verify still unanswered; the listener keeps the head's claim until Dispatch answers"
	listenerVerifyHeld     = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"
	listenerVerifyDeferred = "checks verify request deferred; Dispatch waits for a GitHub rate limit to end"
	listenerVerifyGaveUp   = "checks verify gave up; the head is not announced until Dispatch answers a later episode"
	namedPullPath          = "/repos/" + gitHubRepository + "/pulls/" + pullNumber
)

func runningSuiteHarness(t *testing.T, options ...cirecordtest.Option) (h *harness, settlements, requests *nats.Subscription) {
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
		if request.route != pullRoute {
			continue
		}
		if request.ifNoneMatch != "" {
			h.t.Errorf("a named pull read was conditional: %+v", request)
		}
		if request.url != namedPullPath {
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

func checkObsoleteRunningSuite(t *testing.T, pullState, pullSHA string) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, pullState, pullSHA)
	request := h.waitForRequest(0)
	if request.ClaimID == "" {
		t.Fatal("the real listener wrote no claim ID")
	}
	before, _, _ := h.record()
	readAt := h.ciClock.Now()
	h.verifyPass()

	stopped := h.requireProofStop(request)
	if stopped.VerifyStopped != before.Claim.Hash || stopped.VerifyStops != 1 ||
		stopped.VerifyRetryAt != 0 || stopped.Hash() != before.Hash() {
		t.Fatalf("the obsolete episode did not stop without a retry or snapshot change: before %+v, after %+v", before, stopped)
	}
	h.requireProofRequestGone(request)
	h.noSettlement(settlements, "after retiring an obsolete running-suite episode")
	lines := h.lines(verifyRetired)
	if len(lines) != 1 {
		t.Fatalf("retirements logged = %d, want one", len(lines))
	}
	line := lines[0]
	if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["pr"] != pullNumber ||
		line["sha"] != headSHA || number(t, line, "request") != int(request.Revision) ||
		number(t, line, "episode") != int(request.Episode) || number(t, line, "stop_revision") == 0 ||
		line["pull_state"] != pullState || line["pull_head_sha"] != pullSHA ||
		line["pull_read_at"] != readAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("retirement logged incomplete or wrong evidence: %v", line)
	}
	h.advanceSummaryTo(readAt.Add(31 * time.Minute))
	h.verifyPass()
	h.noSettlement(settlements, "past the old give-up point with obsolete running suites")
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("the listener wrote %d verify requests, want the retired episode alone", got)
	}
	if errors := strings.Count(h.loopLogs.String(), "ERROR"); errors != 0 {
		t.Fatalf("retired episodes logged %d listener errors:\n%s", errors, h.loopLogs.String())
	}
	if got := len(h.lines(verifyRetired)); got != 1 {
		t.Fatalf("retirements logged = %d, want one", got)
	}
	h.assertRunningSuiteReads(1, 1)
}

func TestAVerifyRequestOfAFormerHeadEndsItsEpisodeWithNoGiveUp(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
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
	h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
	h.verifyPass()
	h.noSettlement(settlements, "past the maximum backoff after the former head's episode ended")
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("the listener wrote %d requests for the former head; want the retired episode alone", got)
	}
	if strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) || strings.Contains(h.loopLogs.String(), "ERROR") {
		t.Fatalf("the listener gave the former head's episode up with an ERROR:\n%s", h.loopLogs.String())
	}
}

// Two Dispatch processes handle one verify request of a former head, as a pass that answers a
// request another process's pass has just answered does (INFRA-7964). Only the handling whose stop
// commits logs the retirement; the other finds the episode ended, writes no stop, and says so on
// a line of its own.
func TestASecondHandlingOfAFormerHeadsRequestLogsNoSecondRetirement(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	other := h.replica()
	other.Logger = h.reconciler.Logger
	writer, err := other.Open()
	if err != nil {
		t.Fatalf("bind the other process's writer: %v", err)
	}

	h.verifyPass()
	h.requireProofStop(request)
	h.requireProofRequestGone(request)
	other.verify(h.ctx, writer, request)

	if ended := h.lines(verifyFormerEnded); len(ended) != 1 || number(t, ended[0], "stop_revision") == 0 {
		t.Fatalf("two handlings of one request logged the retirement %v, want once, naming its stop's revision", ended)
	}
	found := h.lines(verifyFormerFoundEnded)
	if len(found) != 1 || found[0]["level"] != "INFO" || number(t, found[0], "request") != int(request.Revision) {
		t.Fatalf("the second handling logged %v, want one INFO naming the request it found ended", found)
	}
	if _, ok := found[0]["stop_revision"]; ok {
		t.Fatalf("the handling that wrote no stop named a stop revision: %v", found[0])
	}
}

type listingsWriter struct {
	Writer
	listings  [][]contracts.CIVerifyRequest
	leased    []bool
	leaseHeld func() bool
	first     func()
}

func (w *listingsWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	listed, err := w.Writer.VerifyRequests(ctx)
	if err != nil {
		return listed, err
	}
	w.listings = append(w.listings, slices.Clone(listed))
	w.leased = append(w.leased, w.leaseHeld())
	if len(w.listings) == 1 && w.first != nil {
		w.first()
	}
	return listed, nil
}

func holdsRequest(listed []contracts.CIVerifyRequest, request contracts.CIVerifyRequest) bool {
	return slices.ContainsFunc(listed, func(listed contracts.CIVerifyRequest) bool {
		return listed.Head == request.Head && listed.Revision == request.Revision
	})
}

// Two Dispatch processes run the verify loop under the ci-verify lease. The other process lists a
// former head's request before it takes the lease, and this process's pass ends the episode and
// deletes the request in between. Once the other process holds the lease it must not handle the
// request again: Dispatch pods did, and logged one request's retirement twice, 0.03 to 1.1 seconds
// apart (INFRA-7964).
func TestAVerifyPassAnswersOnlyTheRequestsItListsUnderTheLease(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.issueInRepository(gitHubRepository, 7)
	request := h.waitForRequest(0)
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
	other := h.replica()
	other.Logger = h.reconciler.Logger
	other.VerifyLeases = storetest.Leases(t, h.pool)
	bound, err := other.Open()
	if err != nil {
		t.Fatalf("bind the other process's writer: %v", err)
	}
	writer := &listingsWriter{Writer: bound, leaseHeld: func() bool {
		held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease)
		if err != nil {
			t.Errorf("read whether the ci-verify lease is held: %v", err)
		}
		return held
	}}
	other.Open = func() (Writer, error) { return writer, nil }
	var mark int64
	writer.first = func() {
		h.verifyPass()
		h.requireProofStop(request)
		h.requireProofRequestGone(request)
		mark = h.lastMark()
		testwait.Until(t, "the other process's watch without the request this pass deleted", func() ([]contracts.CIVerifyRequest, bool) {
			listed, err := bound.VerifyRequests(h.ctx)
			return listed, err == nil && !holdsRequest(listed, request)
		})
	}

	other.Verify(h.ctx)

	if len(writer.listings) == 0 || !holdsRequest(writer.listings[0], request) {
		t.Fatalf("the other process's first listing was %v, want it to hold request %d", writer.listings, request.Revision)
	}
	if ended := h.lines(verifyFormerEnded); len(ended) != 1 {
		t.Fatalf("the two passes logged the retirement %v, want once", ended)
	}
	if found := h.lines(verifyFormerFoundEnded); len(found) != 0 {
		t.Fatalf("the other process handled the request this pass had deleted before its lease: %v", found)
	}
	h.requireMarks(mark, map[string]int{}, "the other process's pass, after this pass ended the episode")
	if len(writer.listings) != 2 || holdsRequest(writer.listings[1], request) {
		t.Fatalf("the other process listed %v, want a second listing without request %d", writer.listings, request.Revision)
	}
	if len(writer.leased) != 2 || writer.leased[0] || !writer.leased[1] {
		t.Fatalf("the ci-verify lease was held at the other process's listings %v, want [false true]: free at the first, held by that pass at the second", writer.leased)
	}
}

func TestAFormerHeadThatReturnedBeforeRetirementKeepsItsClaim(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	standing, err := h.reconciler.openHead(h.ctx, h.pool, request.Head, time.Time{})
	if err != nil || !standing.former {
		t.Fatalf("observe A as a former head: %+v, %v", standing, err)
	}
	h.push(gitHubRepository, 7, head(8).sha, headSHA)
	h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version,
		ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
	if row := h.ciRow(gitHubRepository, 7); row.read != headSHA {
		t.Fatalf("the returned head was not stamped: %+v", row)
	}
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatal(err)
	}
	h.reconciler.verifyFormer(h.ctx, writer, request, retirementFields(request))
	state, _, _ := h.record()
	if state.Claim == nil || state.Claim.ID != request.ClaimID || state.VerifyStopped != "" ||
		!h.listing().holds(request.Head, request.Revision) {
		t.Fatalf("the stale former-head read stranded the current, stamped head: record %+v", state)
	}
}

func TestAHeadThatReturnedAfterRetirementIsUnreadAgain(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version,
		ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	h.verifyPass()
	h.requireProofStop(request)
	h.requireProofRequestGone(request)
	h.push(gitHubRepository, 7, head(8).sha, headSHA)
	if row := h.ciRow(gitHubRepository, 7); row.read != "" {
		t.Fatalf("A returned without a new check or a read of B, but its old read stamp survived: %+v", row)
	}
	h.exec(`update pull_request_heads set event_at = now() - interval '1 hour',
		ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.pass()
	if len(h.lines(verifyReactivated)) != 1 {
		t.Fatal("the ordinary pass did not reactivate the returned head")
	}
	if next := h.waitForRequest(request.Revision); next.Head != request.Head || next.ClaimID == request.ClaimID {
		t.Fatalf("the returned head did not start a new episode: retired %+v, next %+v", request, next)
	}
}

func TestANamedPullReadCannotRetireAHeadRestoredDuringTheRead(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.github.setPull(gitHubRepository, 7, "open", head(8).sha)
	h.duringProofRead(namedPullPath, h.verifyPass, func() {
		h.writeHeadAtSameSecond(headSHA, head(8).sha, false)
		h.requireFormerHead(gitHubRepository, 7, headSHA)
		h.writeHeadAtSameSecond("", headSHA, false)
		h.requireHeadAtSameSecond(headSHA)
	})
	state, _, _ := h.record()
	if state.Claim == nil || state.Claim.ID != request.ClaimID || state.VerifyStopped != "" ||
		!h.listing().holds(request.Head, request.Revision) {
		t.Fatalf("the stale named-pull answer retired a head restored during the read: record %+v", state)
	}
}

func TestAStaleCarriageCannotStampARestoredRetiredHead(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.reconciler.startRead = true
	writer := h.interposeProofWriter()
	interleaved := false
	writer.afterCarries = func(carriage cirecord.Carriage) {
		if !carriage.Carried || carriage.Stopped {
			t.Fatalf("the old take-up did not see the current, carried head: %+v", carriage)
		}
		interleaved = true
		writer.afterCarries = nil
		h.writeHeadAtSameSecond(headSHA, head(8).sha, false)
		h.requireFormerHead(gitHubRepository, 7, headSHA)
		h.verifyPass()
		h.requireProofStop(request)
		h.writeHeadAtSameSecond(head(8).sha, head(9).sha, false)
		h.requireHeadAtSameSecond(head(9).sha)
		h.writeHeadAtSameSecond(head(9).sha, headSHA, false)
		h.requireHeadAtSameSecond(headSHA)
	}
	h.pass()
	if !interleaved {
		t.Fatal("the ordinary pass never read the live carriage before the pushes")
	}
	if row := h.ciRow(gitHubRepository, 7); row.read != "" {
		t.Fatalf("the ordinary pass used pre-retirement carriage to stamp the returned head: %+v", row)
	}
}

func TestAnEqualSecondSynchronizeDoesNotAcceptTheImmediatelyReplacedHead(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.writeHeadAtSameSecond(headSHA, head(8).sha, false)
	h.requireHeadAtSameSecond(head(8).sha)
	h.writeHeadAtSameSecond(head(8).sha, headSHA, false)
	h.requireHeadAtSameSecond(head(8).sha)
}

func TestAnExplicitReopenClearsTheCIStampEvenIfTheCloseWasMissed(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version,
		ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	h.verifyPass()
	h.requireProofStop(request)
	h.requireProofRequestGone(request)
	h.writeHeadAtSameSecond("", headSHA, true)
	h.requireHeadAtSameSecond(headSHA)
	if row := h.ciRow(gitHubRepository, 7); row.read != "" {
		t.Fatalf("an explicit reopen after a GitHub-only retirement kept its CI read stamp: %+v", row)
	}
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.pass()
	if len(h.lines(verifyReactivated)) != 1 {
		t.Fatal("the ordinary pass did not reactivate the reopened head")
	}
	h.waitForRequest(request.Revision)
}

func TestASynchronizeClearsTheStampWhenThePushAwayWasMissed(t *testing.T) {
	t.Parallel()
	for _, repeated := range []bool{false, true} {
		name := "first observed return"
		if repeated {
			name = "same before SHA as the previous return"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			request := h.waitForRequest(0)
			if repeated {
				h.writeHeadAtSameSecond(head(8).sha, headSHA, false)
			}
			h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version,
				ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
			var versionBefore int64
			if err := h.pool.QueryRow(h.ctx, `select ci_head_version from pull_request_heads
				where repo = $1 and number = 7`, gitHubRepository).Scan(&versionBefore); err != nil {
				t.Fatalf("read the stamped head's version: %v", err)
			}
			h.github.setPull(gitHubRepository, 7, "open", head(8).sha)
			h.verifyPass()
			h.requireProofStop(request)
			h.requireProofRequestGone(request)
			h.requireHeadAtSameSecond(headSHA)
			h.writeHeadAtSameSecond(head(8).sha, headSHA, false)
			h.requireHeadAtSameSecond(headSHA)
			if row := h.ciRow(gitHubRepository, 7); row.read != "" {
				t.Fatalf("an applied push back after a missed push away kept the retired head stamped: %+v", row)
			}
			var versionAfter int64
			var readVersion *int64
			if err := h.pool.QueryRow(h.ctx, `select ci_head_version, ci_read_version from pull_request_heads
				where repo = $1 and number = 7`, gitHubRepository).Scan(&versionAfter, &readVersion); err != nil ||
				versionAfter != versionBefore+1 || readVersion != nil {
				t.Fatalf("the return push changed head version %d to %d, stamp version %v, error %v; want one bump and no stamp",
					versionBefore, versionAfter, readVersion, err)
			}
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			h.pass()
			if len(h.lines(verifyReactivated)) != 1 {
				t.Fatal("the ordinary pass did not reactivate the head after the return push")
			}
			if next := h.waitForRequest(request.Revision); next.Head != request.Head || next.ClaimID == request.ClaimID {
				t.Fatalf("the return push did not start a new episode: retired %+v, next %+v", request, next)
			}
		})
	}
}

func TestARefusedSynchronizePreservesTheHeadVersionAndStamp(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.seedHead(gitHubRepository, 7, headSHA, "open", longAgo.Add(time.Second))
	h.exec(`update pull_request_heads set ci_read_sha = head_sha,
		ci_head_version = 7, ci_read_version = 7 where repo = $1 and number = 7`, gitHubRepository)
	h.writeHeadAtSameSecond(head(8).sha, headSHA, false)
	var sha, read string
	var headVersion, readVersion int64
	err := h.pool.QueryRow(h.ctx, `select head_sha, coalesce(ci_read_sha, ''), ci_head_version, coalesce(ci_read_version, 0)
		from pull_request_heads where repo = $1 and number = 7`, gitHubRepository).Scan(&sha, &read, &headVersion, &readVersion)
	if err != nil || sha != headSHA || read != headSHA || headVersion != 7 || readVersion != 7 {
		t.Fatalf("a refused push changed the head or stamp: head %s version %d, stamp %s version %d, %v",
			sha, headVersion, read, readVersion, err)
	}
}

func TestAnUnversionedCIStampDoesNotHideTheHeadFromThePass(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.waitForRequest(0)
	h.reconciler.startRead = true
	for _, version := range []any{nil, int64(7)} {
		h.exec(`update pull_request_heads set ci_head_version = $2, ci_read_sha = null
			where repo = $1 and number = 7`, gitHubRepository, version)
		h.exec(`update pull_request_heads set ci_read_sha = head_sha,
			ci_record_expires_at = now() + interval '1 hour' where repo = $1 and number = 7`, gitHubRepository)
		h.pass()
		if line := h.passLine(); line["listener_marks"] != true || number(t, line, "heads_unread") != 1 {
			t.Fatalf("the pass trusted a stamp from the previous build: %v", line)
		}
		var headVersion, readVersion int64
		if err := h.pool.QueryRow(h.ctx, `select ci_head_version, ci_read_version from pull_request_heads
			where repo = $1 and number = 7`, gitHubRepository).Scan(&headVersion, &readVersion); err != nil ||
			headVersion <= 0 || headVersion != readVersion {
			t.Fatalf("the fresh stamp did not record the head version: head %d, read %d, %v", headVersion, readVersion, err)
		}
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

const verifyHoldUnwritten = "ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request"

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

	goesOn := h.reconciler.verify(h.ctx, writer, request)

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
	listed := h.readRequests()
	if len(listed) != 1 {
		t.Fatalf("the bucket lists %d read requests after the held reads, want the one written", len(listed))
	}
	if failed, held := h.reconciler.heldReadFailure(listed[0]); !held || failed.failures != 0 || !failed.retryAt.After(h.reconciler.clock()) {
		t.Fatalf("the read request held by Y is remembered as %+v (%t), want no failure and a read again once the hold ends", failed, held)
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
			var failed verifyFailure
			var held bool
			if row.read {
				listed := h.readRequests()
				if len(listed) != 1 {
					t.Fatalf("the bucket lists %d read requests after the held reads, want the one written", len(listed))
				}
				failed, held = h.reconciler.heldReadFailure(listed[0])
			} else {
				failed, held = h.reconciler.heldFailure(&h.reconciler.verifyFailed, verifyHeadKey(contracts.CIHead{
					Owner: gitHubOwner, Repo: gitHubName, Number: "7", SHA: headSHA,
				}))
			}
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

type countingLeases struct {
	mu      sync.Mutex
	asked   int
	granted duty.Leases
}

func (l *countingLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	l.mu.Lock()
	l.asked++
	granted := l.granted
	l.mu.Unlock()
	if granted == nil {
		return nil, errors.New("this test grants no lease")
	}
	return granted.Acquire(ctx)
}

func (l *countingLeases) grant(leases duty.Leases) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.granted = leases
}

func (l *countingLeases) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

func TestTheVerifyLoopTakesItsLeaseAtEveryPassToListTheReadRequests(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	leases := &countingLeases{}
	h.reconciler.VerifyLeases = leases
	listings := h.countReadListings()
	granted := storetest.Leases(t, h.pool)
	pass := func() (asked int, listed int64, sent int) {
		askedBefore, listedBefore, sentBefore := leases.count(), listings.Load(), h.github.count()
		h.verifyPass()
		return leases.count() - askedBefore, listings.Load() - listedBefore, h.github.count() - sentBefore
	}

	if asked, listed, _ := pass(); asked != 1 || listed != 0 {
		t.Fatalf("a verify pass with no request, the lease refused to it, asked for the lease %d times and listed the read requests %d times; want the lease asked for once and no listing", asked, listed)
	}
	leases.grant(granted)
	if asked, listed, _ := pass(); asked != 1 || listed != 1 {
		t.Fatalf("a verify pass with no request, granted the lease, asked for it %d times and listed the read requests %d times; want once each", asked, listed)
	}

	leases.grant(nil)
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	if asked, listed, sent := pass(); asked != 1 || listed != 0 || sent != 0 {
		t.Fatalf("a verify pass with a request, the lease refused to it, asked for the lease %d times, listed the read requests %d times and sent GitHub %d requests; want the lease asked for once, no listing and no request to GitHub", asked, listed, sent)
	}
	if state, _, _ := h.record(); state.VerifiedRev != 0 {
		t.Fatalf("a verify pass that held no lease answered: VerifiedRev %d", state.VerifiedRev)
	}

	leases.grant(granted)
	if asked, listed, _ := pass(); asked != 1 || listed != 1 {
		t.Fatalf("a verify pass with a request, granted the lease, asked for it %d times and listed the read requests %d times; want once each", asked, listed)
	}
	if state, _, _ := h.record(); state.VerifiedRev < request.Revision {
		t.Fatalf("a verify pass that held the lease left the request at revision %d unanswered: VerifiedRev %d", request.Revision, state.VerifiedRev)
	}
}

func TestAVerifyPassLetsItsLeaseGoWhenADeleteIsNotAnsweredWithinRecordWait(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	h := newVerifyHarnessOn(t, verdictAppID, hold.URL(), envoybustest.WithRequestWait(time.Hour))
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
	requests := cirecord.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() { requests.End(h.natsGiveUp) })
	h.reconciler.Open = func() (Writer, error) {
		return cirecord.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests, cirecord.WithWriterClock(writerClock))
	}
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	h.waitForRequest(0)
	held := hold.Hold("$KV." + cievidence.BucketName + ".verify." + cirecord.Key(gitHubOwner, gitHubName, "7", headSHA))
	t.Cleanup(hold.Restore)
	bound := writerClock.Now().Add(cirecord.RecordWait)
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

func (h *harness) writeReadRequest(pull fakePull) {
	h.t.Helper()
	h.writeReadRequestOf(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: fmt.Sprint(pull.number), SHA: pull.sha})
}

func (h *harness) writeReadRequestOf(head contracts.CIHead) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(cievidence.BucketName)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	value := fmt.Sprintf(`{"kind":"read","owner":%q,"repo":%q,"number":%q,"sha":%q}`, head.Owner, head.Repo, head.Number, head.SHA)
	if _, err := kv.Create(readRequestKey(head), []byte(value)); err != nil {
		h.t.Fatalf("write the read request of %s/%s#%s: %v", head.Owner, head.Repo, head.Number, err)
	}
}

func readRequestKey(head contracts.CIHead) string {
	return "read." + cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA)
}

func (h *harness) askRead(pulls ...fakePull) {
	h.t.Helper()
	for _, pull := range pulls {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-12-01T00:05:00Z"))
		h.writeReadRequest(pull)
	}
}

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

func (h *harness) settleThroughVerify(settlements *nats.Subscription) cirecord.Summary {
	h.t.Helper()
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
	return cirecord.Summary{}
}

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

func TestTheVerifyLoopListsTheReadRequestsAtEveryPass(t *testing.T) {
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
	advance(VerifyInterval)
	h.verifyPass()
	if asked := h.github.sincePath(0, runsOf(second)); len(asked) != 1 {
		t.Fatalf("the verify pass %v after the listing that found only the first request read the second request's head %d times, want once", VerifyInterval, len(asked))
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("read requests are left after the next pass: %+v", listed)
	}
}

func (h *harness) storeRow(repository string, number int64, sha string, eventAt time.Time, issue string) {
	h.t.Helper()
	h.exec(`
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, issue_key)
		values ($1, $2, $3, 'topic', 'main', 'open', $4, now(), nullif($5, ''))
	`, repository, number, sha, eventAt, issue)
}

func (h *harness) storeFormer(repository string, number int64, sha string) {
	h.t.Helper()
	h.exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`, repository, number, sha)
}

func (h *harness) requestVerify(head contracts.CIHead) contracts.CIVerifyRequest {
	h.t.Helper()
	return h.waitListed(head, h.mustPutVerifyRequest(h.ciBucket(), head, 1))
}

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

func (h *harness) requireNoVerifyRequest(head contracts.CIHead, why string) {
	h.t.Helper()
	if got := h.listing(); got.Err != nil || got.holdsHead(head) {
		h.t.Fatalf("%s: the verify requests listed are %+v (error %v), want none of %+v", why, got.Requests, got.Err, head)
	}
}

func TestVerifySkipsFormerHeadReadAndMarksHoldingIssues(t *testing.T) {
	t.Parallel()
	pull, pushed := head(51), head(5151)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "51", SHA: pull.sha}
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

var formerRequestNames = []string{"acme/tools", "Acme/Tools"}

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
