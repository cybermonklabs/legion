package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeRemoval is a test's NativeRemoval: catch-up and the transfer reads as each row scripts them,
// recording every call. A nil func answers as a healthy stack does: no transfer key, no bucket, and a
// removal from one context with seq 7. A transfer read whose context has ended by the time it would
// answer answers the context's error, as a NATS read does.
type fakeRemoval struct {
	mu sync.Mutex
	// transfer answers the call-th transfer read (from 1) of sessionID.
	transfer func(sessionID string, call int) (TransferState, error)
	// bucket answers each read of the transfer bucket.
	bucket func() (time.Time, bool, error)
	// remove answers the call-th removal request (from 1) of all sessions.
	remove func(ctx context.Context, request NativeRemovalRequest, call int) (NativeRemovalResult, error)

	transfers map[string]int
	buckets   int
	requests  []NativeRemovalRequest
	waits     []time.Duration
}

func (f *fakeRemoval) TransferBucket(ctx context.Context) (time.Time, bool, error) {
	f.mu.Lock()
	f.buckets++
	answer := f.bucket
	f.mu.Unlock()
	var (
		created time.Time
		present bool
		err     error
	)
	if answer != nil {
		created, present, err = answer()
	}
	if ctx.Err() != nil {
		return time.Time{}, false, ctx.Err()
	}
	return created, present, err
}

func (f *fakeRemoval) Transfer(ctx context.Context, sessionID string) (TransferState, error) {
	f.mu.Lock()
	if f.transfers == nil {
		f.transfers = map[string]int{}
	}
	f.transfers[sessionID]++
	call, answer := f.transfers[sessionID], f.transfer
	f.mu.Unlock()
	state, err := TransferAbsent, error(nil)
	if answer != nil {
		state, err = answer(sessionID, call)
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return state, err
}

func (f *fakeRemoval) Remove(ctx context.Context, request NativeRemovalRequest, wait time.Duration) (NativeRemovalResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.waits = append(f.waits, wait)
	call, answer := len(f.requests), f.remove
	f.mu.Unlock()
	if answer == nil {
		seq := uint64(7)
		return NativeRemovalResult{Contexts: 1, Seq: &seq}, nil
	}
	return answer(ctx, request, call)
}

// answering sets every later removal request's answer to answer.
func (f *fakeRemoval) answering(answer func(ctx context.Context, request NativeRemovalRequest, call int) (NativeRemovalResult, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remove = answer
}

// answeringErr sets every later removal request's answer to err.
func (f *fakeRemoval) answeringErr(err error) {
	f.answering(func(context.Context, NativeRemovalRequest, int) (NativeRemovalResult, error) {
		return NativeRemovalResult{}, err
	})
}

// sent is every removal request catch-up was sent, in order.
func (f *fakeRemoval) sent() []NativeRemovalRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// transferReads is how many transfer reads of sessionID were made.
func (f *fakeRemoval) transferReads(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.transfers[sessionID]
}

// removalFrame is a follow removal's server: an issue, a fake listener, a fake NativeRemoval, the
// server's counters and its lines.
type removalFrame struct {
	database *store.Store
	served   *server
	handler  http.Handler
	key      string
	listener *fakeListener
	removal  *fakeRemoval
	registry *metrics.Registry
	logs     *logtest.Buffer
}

// removalFrameOptions say how a frame's server runs: on database (nil: a database of its own), with
// the native removal step on (a turn-on record written before the server starts), with no
// NativeRemoval, on clock, and with hooks. key is the issue of a second server on database, which
// creates none.
type removalFrameOptions struct {
	database  *store.Store
	stepOn    bool
	noRemover bool
	clock     clock.Clock
	hooks     removalHooks
	key       string
}

// newRemovalFrame starts a frame's server and creates its issue.
func newRemovalFrame(t *testing.T, options removalFrameOptions) removalFrame {
	t.Helper()
	database := options.database
	if database == nil {
		database = storetest.Open(t)
	}
	if options.stepOn {
		writeTurnOnRecord(t, database)
	}
	envoyURL, listener := newFakeListener(t, nil, nil)
	frame := removalFrame{database: database, listener: listener, removal: &fakeRemoval{}, registry: metrics.New(), logs: &logtest.Buffer{}}
	serverOptions := testServerOptions{
		store: database, envoyURL: envoyURL, metrics: frame.registry, clock: options.clock,
		logger: slog.New(slog.NewTextHandler(frame.logs, nil)), removalHooks: options.hooks,
	}
	if !options.noRemover {
		serverOptions.nativeRemoval = frame.removal
	}
	frame.handler, _, _, frame.served = newRegisteredTestServer(t, serverOptions)
	frame.key = options.key
	if frame.key == "" {
		frame.key = createTestIssue(t, frame.handler, "TEST", "Removal")
	}
	return frame
}

// follow gives session a legacy follow of the frame's issue at the listener, in both forms of the
// issue's topic, in order.
func (f removalFrame) follow(session string) {
	f.listener.mu.Lock()
	defer f.listener.mu.Unlock()
	f.listener.interests[session] = f.topics()
}

// topics are the two forms of the frame's issue's topic a legacy follow holds.
func (f removalFrame) topics() []string {
	var topics []string
	for _, base := range issueSubscriberBases("TEST", f.key) {
		topics = append(topics, base+".>")
	}
	return topics
}

// follows reports whether session's legacy follow still holds the issue's topics.
func (f removalFrame) follows(session string) bool {
	f.listener.mu.Lock()
	defer f.listener.mu.Unlock()
	return len(f.listener.interests[session]) > 0
}

// failingListener makes the listener's unsubscribe fail, or answer again.
func (f removalFrame) failingListener(fail bool) {
	f.listener.mu.Lock()
	defer f.listener.mu.Unlock()
	f.listener.failUnsubscribe = fail
}

// remove is a person's subscriber DELETE of session's follow of the issue on version.
func (f removalFrame) remove(t *testing.T, version, session string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, f.handler, http.MethodDelete, "/api/"+version+"/issues/"+f.key+"/subscribers/"+session, nil, "alice")
}

// sweep runs one maintenance pass with the pending-removal step, and answers whether the delivery
// step ran before it.
func (f removalFrame) sweep(t *testing.T) bool {
	t.Helper()
	delivered := false
	maintenancePass(context.Background(), f.database.Pool, func(context.Context) error { delivered = true; return nil },
		f.served.resumePendingRemovals)
	return delivered
}

// count is how many events of type typ the frame's issue holds.
func (f removalFrame) count(t *testing.T, typ string) int {
	t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(context.Background(),
		`select count(*) from events where issue_key = $1 and type = $2`, f.key, typ).Scan(&count); err != nil {
		t.Fatalf("count the %s events: %v", typ, err)
	}
	return count
}

// open is session's pending removal records of the issue.
func (f removalFrame) open(t *testing.T, session string) []pendingRemoval {
	t.Helper()
	records, err := f.served.pendingSubscriptionRemovals(context.Background(), f.database.Pool, issueOwner(f.key), session, nil)
	if err != nil {
		t.Fatalf("read the pending removals of %s: %v", session, err)
	}
	return records
}

// removed is the payload of the issue's subscription.removed events of session, oldest first.
func (f removalFrame) removed(t *testing.T, session string) []subscriptionRemovedPayload {
	t.Helper()
	rows, err := f.database.Pool.Query(context.Background(), `
		select payload from events where issue_key = $1 and type = 'subscription.removed' and payload ->> 'session_id' = $2 order by id`,
		f.key, session)
	if err != nil {
		t.Fatalf("read the removals: %v", err)
	}
	defer rows.Close()
	var payloads []subscriptionRemovedPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("read a removal: %v", err)
		}
		var payload subscriptionRemovedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode a removal %s: %v", raw, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

// counter reads one series of the frame's counters, 0 where it is declared and has not risen, and
// -1 where the registry holds no such series.
func (f removalFrame) counter(name, labels string) int64 {
	for line := range strings.SplitSeq(string(f.registry.Text(name)), "\n") {
		if value, found := strings.CutPrefix(line, name+labels+" "); found {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return -1
			}
			return n
		}
	}
	return -1
}

// logged is how many of the frame's lines hold message.
func (f removalFrame) logged(message string) int {
	return strings.Count(f.logs.String(), message)
}

// requireAnswer fails unless response is status with code (no code for a 204).
func requireAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || (code != "" && responseCode(t, response) != code) {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

// ageAttempts dates every attempt row's first answer one sweep interval and a second back.
func (f removalFrame) ageAttempts(t *testing.T) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		update subscription_removal_attempts set first_answered_at = now() - make_interval(secs => $1)`,
		(MaintenanceSweepInterval + time.Second).Seconds()); err != nil {
		t.Fatalf("age the attempts: %v", err)
	}
}

// seedRequest commits a pending subscription.remove_requested of session's follow of the issue,
// written by actor as a build commits it, with no attempt row, and with subscription.remove_legacy_done
// where legacyDone says.
func (f removalFrame) seedRequest(t *testing.T, session string, actor model.Actor, legacyDone bool) pendingRemoval {
	t.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the request: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	own := issueOwner(f.key)
	request, err := f.served.appendEvent(ctx, tx, own.event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: session, By: actor, Topics: f.topics(), Pending: true}))
	if err != nil {
		t.Fatalf("append the request: %v", err)
	}
	if legacyDone {
		if _, err := f.served.appendEvent(ctx, tx, own.event("subscription.remove_legacy_done", actor,
			subscriptionRemoveLegacyDonePayload{RequestEventID: request.ID})); err != nil {
			t.Fatalf("append the legacy part's success: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the request: %v", err)
	}
	return pendingRemoval{RequestID: request.ID, CreatedAt: request.CreatedAt, Owner: own, SessionID: session, Topics: f.topics(), By: actor}
}

// alice is the person a browser's request is recorded as, and the asker it maps to.
var (
	aliceActor = model.Actor{Kind: "user", ID: "alice", Proven: true}
	aliceAsker = Asker{Kind: AskerPerson, ID: "alice"}
)

// With the native removal step off, a removal answers as main does: the legacy follow is removed at
// the listener and the record completes with subscription.removed, which carries the step's mark,
// with no transfer read and no request to catch-up; where the listener refuses the removal it
// answers main's 502 ENVOY_UNSUBSCRIBE_FAILED and the record stays pending.
func TestAFollowRemovalWhereTheStepIsOffAnswersAsMainDoes(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{})
	frame.follow("planner")
	requireAnswer(t, "the step-off DELETE", frame.remove(t, "v1", "planner"), http.StatusNoContent, "")
	if removed := frame.removed(t, "planner"); len(removed) != 1 || removed[0].NativeRemovalProtocol != 1 || removed[0].Asker != nil {
		t.Fatalf("the removal wrote %+v, want one subscription.removed with the step's mark and no asker", removed)
	}
	if sent, reads := frame.removal.sent(), frame.removal.transferReads("planner"); len(sent) != 0 || reads != 0 {
		t.Fatalf("catch-up was sent %v and %d transfer reads were made, want none of either", sent, reads)
	}

	frame.follow("watcher")
	frame.failingListener(true)
	requireAnswer(t, "the step-off DELETE the listener refuses", frame.remove(t, "v2", "watcher"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	if open := frame.open(t, "watcher"); len(open) != 1 {
		t.Fatalf("after the listener refused, %d removals of watcher are pending, want one", len(open))
	}
	if sent := frame.removal.sent(); len(sent) != 0 {
		t.Fatalf("catch-up was sent %v, want nothing", sent)
	}
}

// With the native removal step on, a removal completes only once catch-up's removal succeeded:
// success answers 204 with one subscription.removed carrying the asker, the change id and catch-up's
// seq; no responders, a timeout and catch-up's unavailable answer 503 ENVOY_UNAVAILABLE with
// Retry-After (catch-up's 2.5 s rounded up to 3) and leave the record pending, no responders
// counted and logged; catch-up's final refusal answers 502, ends the record with
// subscription.remove_refused, counted and logged; a failed legacy part answers 503 and asks catch-up
// nothing.
func TestAFollowRemovalWhereTheStepIsOnCompletesOnlyOnceCatchUpRemovesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		answer     error
		legacyFail bool
		status     int
		code       string
		retryAfter string
		pending    bool
		refused    int
	}{
		{name: "success", status: http.StatusNoContent},
		{name: "no responders", answer: ErrNoResponders, status: http.StatusServiceUnavailable, code: apicode.EnvoyUnavailable.Name(), retryAfter: "60", pending: true},
		{name: "timeout", answer: ErrNativeTimeout, status: http.StatusServiceUnavailable, code: apicode.EnvoyUnavailable.Name(), retryAfter: "60", pending: true},
		{name: "unavailable", answer: &NativeUnavailableError{RetryAfter: 2500 * time.Millisecond}, status: http.StatusServiceUnavailable,
			code: apicode.EnvoyUnavailable.Name(), retryAfter: "3", pending: true},
		{name: "refused", answer: &NativeRefusedError{Code: "bad_request", Reason: "topic too long"}, status: http.StatusBadGateway,
			code: apicode.EnvoyUnsubscribeFailed.Name(), refused: 1},
		{name: "legacy failure", legacyFail: true, status: http.StatusServiceUnavailable, code: apicode.EnvoyUnavailable.Name(), retryAfter: "60", pending: true},
	} {
		t.Run(strings.ReplaceAll(row.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
			frame.follow("planner")
			if row.answer != nil {
				frame.removal.answeringErr(row.answer)
			}
			frame.failingListener(row.legacyFail)
			response := frame.remove(t, "v1", "planner")
			requireAnswer(t, row.name, response, row.status, row.code)
			if got := response.Header().Get("Retry-After"); got != row.retryAfter {
				t.Fatalf("%s: Retry-After %q, want %q", row.name, got, row.retryAfter)
			}
			if open := frame.open(t, "planner"); (len(open) == 1) != row.pending {
				t.Fatalf("%s: %d removals pending, want pending %t", row.name, len(open), row.pending)
			}
			if got := frame.count(t, "subscription.remove_refused"); got != row.refused {
				t.Fatalf("%s: %d subscription.remove_refused, want %d", row.name, got, row.refused)
			}
			if got := frame.counter(removalsRefusedMetric, `{code="bad_request"}`); got != int64(row.refused) {
				t.Fatalf("%s: the refused counter reads %d, want %d", row.name, got, row.refused)
			}
			if got := frame.logged(followRemovalRefusedLine); got != row.refused {
				t.Fatalf("%s: %d refused lines, want %d", row.name, got, row.refused)
			}
			noResponders := 0
			if row.answer == ErrNoResponders {
				noResponders = 1
			}
			if got := frame.counter(removalUnavailableMetric, `{cause="no_responders"}`); got != int64(noResponders) {
				t.Fatalf("%s: the no-responders counter reads %d, want %d", row.name, got, noResponders)
			}
			if got := frame.logged(followRemovalNoRespondersLine); got != noResponders {
				t.Fatalf("%s: %d no-responders lines, want %d", row.name, got, noResponders)
			}
			sent := frame.removal.sent()
			if row.legacyFail {
				if len(sent) != 0 || frame.count(t, "subscription.remove_legacy_done") != 0 {
					t.Fatalf("%s: catch-up was sent %v after a failed legacy part, want nothing and no legacy mark", row.name, sent)
				}
				return
			}
			if len(sent) != 1 || sent[0].Asker != aliceAsker || len(sent[0].Topics) != 2 || frame.count(t, "subscription.remove_legacy_done") != 1 {
				t.Fatalf("%s: catch-up was sent %+v, want one request from alice for the two topics after the legacy part's mark", row.name, sent)
			}
			if row.status != http.StatusNoContent {
				return
			}
			removed := frame.removed(t, "planner")
			if len(removed) != 1 || removed[0].Asker == nil || *removed[0].Asker != (removalAsker{Kind: "person", ID: "alice"}) ||
				removed[0].Change != sent[0].Change || removed[0].Seq == nil || *removed[0].Seq != 7 || removed[0].NativeRemovalProtocol != 1 {
				t.Fatalf("%s: the removal wrote %+v, want one subscription.removed with alice as asker, change %s, seq 7 and the mark",
					row.name, removed, sent[0].Change)
			}
		})
	}
}

// Catch-up's final refusal ends the record, so the sweep never retries it, and a new request for the
// same follow commits a new record under a new change id.
func TestAFinalRefusalEndsTheRemovalAndANewRequestMakesANewRecord(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(&NativeRefusedError{Code: "bad_request", Reason: "refused"})
	requireAnswer(t, "the refused removal", frame.remove(t, "v1", "planner"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	frame.sweep(t)
	if sent := frame.removal.sent(); len(sent) != 1 {
		t.Fatalf("after a sweep catch-up was sent %d requests, want the refused one alone", len(sent))
	}
	frame.removal.answering(nil)
	frame.follow("planner")
	requireAnswer(t, "the new request", frame.remove(t, "v1", "planner"), http.StatusNoContent, "")
	sent := frame.removal.sent()
	if frame.count(t, "subscription.remove_requested") != 2 || len(sent) != 2 || sent[0].Change == sent[1].Change {
		t.Fatalf("the new request committed %d records and sent %+v, want a second record under a change id of its own",
			frame.count(t, "subscription.remove_requested"), sent)
	}
}

// A session with no legacy follow and no pending record still has catch-up asked where the step is
// on: a record with every form of the issue's topic, its legacy part marked done at once. A context
// removed answers 204; none, or not_native, completes the record and answers 404
// SUBSCRIBER_NOT_FOUND; no responders leaves it pending, and the next sweep completes it. With the
// step off the same DELETE answers main's 404, asks nobody and commits nothing.
func TestARemovalWithNoLegacyFollowAsksCatchUpWhereTheStepIsOn(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	answers := map[string]func() (NativeRemovalResult, error){
		"one":     func() (NativeRemovalResult, error) { return NativeRemovalResult{Contexts: 1}, nil },
		"none":    func() (NativeRemovalResult, error) { return NativeRemovalResult{}, nil },
		"native":  func() (NativeRemovalResult, error) { return NativeRemovalResult{}, ErrNotNative },
		"pending": func() (NativeRemovalResult, error) { return NativeRemovalResult{}, ErrNoResponders },
	}
	frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
		return answers[request.SessionID]()
	})
	for _, row := range []struct {
		session string
		status  int
		code    string
		removed int
	}{
		{"one", http.StatusNoContent, "", 1},
		{"none", http.StatusNotFound, apicode.SubscriberNotFound.Name(), 1},
		{"native", http.StatusNotFound, apicode.SubscriberNotFound.Name(), 1},
		{"pending", http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name(), 0},
	} {
		requireAnswer(t, "no legacy follow, "+row.session, frame.remove(t, "v2", row.session), row.status, row.code)
		if got := len(frame.removed(t, row.session)); got != row.removed {
			t.Fatalf("%s: %d subscription.removed, want %d", row.session, got, row.removed)
		}
	}
	for _, request := range frame.removal.sent() {
		if len(request.Topics) != 4 {
			t.Fatalf("catch-up was asked to remove %v, want every form of the issue's topic", request.Topics)
		}
	}
	if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("the listener was asked %v, want nothing of a session with no legacy follow", calls)
	}
	if got := frame.count(t, "subscription.remove_legacy_done"); got != 4 {
		t.Fatalf("%d legacy marks, want one for each record", got)
	}
	answers["pending"] = answers["none"]
	frame.sweep(t)
	if open, removed := frame.open(t, "pending"), frame.removed(t, "pending"); len(open) != 0 || len(removed) != 1 {
		t.Fatalf("after a sweep %d records pending and %d removals, want the pending one completed", len(open), len(removed))
	}

	off := newRemovalFrame(t, removalFrameOptions{})
	requireAnswer(t, "step off, no legacy follow", off.remove(t, "v1", "planner"), http.StatusNotFound, apicode.SubscriberNotFound.Name())
	if got, sent := off.count(t, "subscription.remove_requested"), off.removal.sent(); got != 0 || len(sent) != 0 {
		t.Fatalf("step off: %d records and %v sent to catch-up, want neither", got, sent)
	}
}

// A repeated /api/v1 DELETE after a completed removal commits a new record under a fresh change id:
// with no context left it answers 404 with subscription.removed, and once a follow was made between
// two DELETEs catch-up removes it and the route answers 204.
func TestARepeatedV1RemovalAsksUnderAFreshChangeId(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	contexts := []uint64{1, 0, 1}
	frame.removal.answering(func(_ context.Context, _ NativeRemovalRequest, call int) (NativeRemovalResult, error) {
		return NativeRemovalResult{Contexts: contexts[call-1]}, nil
	})
	frame.follow("planner")
	requireAnswer(t, "the first DELETE", frame.remove(t, "v1", "planner"), http.StatusNoContent, "")
	requireAnswer(t, "the repeat with no context left", frame.remove(t, "v1", "planner"), http.StatusNotFound, apicode.SubscriberNotFound.Name())
	requireAnswer(t, "the repeat after a native follow", frame.remove(t, "v1", "planner"), http.StatusNoContent, "")
	sent := frame.removal.sent()
	if len(sent) != 3 || sent[0].Change == sent[1].Change || sent[1].Change == sent[2].Change || sent[0].Change == sent[2].Change {
		t.Fatalf("catch-up was sent %+v, want three requests, each under a change id of its own", sent)
	}
	if got := len(frame.removed(t, "planner")); got != 3 {
		t.Fatalf("%d subscription.removed, want one for each DELETE", got)
	}
}

// Each transfer state routes a removal: no key, aborted, a missing bucket before any sighting and a
// session id the transfer codec forms no key for go on; a transfer in progress, a read that fails
// (a refused read of either call among them), and a bucket that is gone or made again after the
// sighting, at either read, answer 503 with no legacy write where the first read stops it; activated
// asks catch-up alone, with no listener call; a state that changes between the two reads answers 503
// and keeps the legacy part's mark; not_native completes the record on its legacy part. A stored actor
// that maps to no asker ends the record with subscription.remove_refused before any read or call.
func TestEachTransferStateRoutesARemoval(t *testing.T) {
	t.Parallel()
	sighted := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		sighting bool
		reads    []TransferState
		readErr  int // the transfer read (from 1) that fails, 0 for none
		bucket   func() (time.Time, bool, error)
		remove   error
		status   int
		legacy   bool // the legacy part ran
		asked    bool // catch-up was asked
	}{
		{name: "absent", reads: []TransferState{TransferAbsent}, status: http.StatusNoContent, legacy: true, asked: true},
		{name: "aborted", reads: []TransferState{TransferAborted}, status: http.StatusNoContent, legacy: true, asked: true},
		{name: "prepared", reads: []TransferState{TransferPrepared}, status: http.StatusServiceUnavailable},
		{name: "committed", reads: []TransferState{TransferCommitted}, status: http.StatusServiceUnavailable},
		{name: "open", reads: []TransferState{TransferOpen}, status: http.StatusServiceUnavailable},
		{name: "activated", reads: []TransferState{TransferActivated}, status: http.StatusNoContent, asked: true},
		{name: "changed between the reads", reads: []TransferState{TransferAbsent, TransferPrepared}, status: http.StatusServiceUnavailable, legacy: true},
		{name: "unreadable", readErr: 1, status: http.StatusServiceUnavailable},
		{name: "unreadable at the second read", readErr: 2, status: http.StatusServiceUnavailable, legacy: true},
		{name: "a refused bucket read", sighting: true, bucket: func() (time.Time, bool, error) {
			return time.Time{}, false, ErrTransferUnreadable
		}, status: http.StatusServiceUnavailable},
		{name: "no bucket before a sighting", reads: []TransferState{TransferNoBucket}, status: http.StatusNoContent, legacy: true, asked: true},
		{name: "no bucket after a sighting", sighting: true, reads: []TransferState{TransferNoBucket}, status: http.StatusServiceUnavailable},
		{name: "no bucket after a sighting at the second read", sighting: true, reads: []TransferState{TransferAbsent, TransferNoBucket},
			bucket: func() (time.Time, bool, error) { return sighted, true, nil }, status: http.StatusServiceUnavailable, legacy: true},
		{name: "a bucket made again", sighting: true, reads: []TransferState{TransferAbsent},
			bucket: func() (time.Time, bool, error) { return sighted.Add(time.Hour), true, nil }, status: http.StatusServiceUnavailable},
		{name: "the sighted bucket", sighting: true, reads: []TransferState{TransferAbsent},
			bucket: func() (time.Time, bool, error) { return sighted, true, nil }, status: http.StatusNoContent, legacy: true, asked: true},
		{name: "no key subject for the id", reads: []TransferState{TransferAbsent}, status: http.StatusNoContent, legacy: true, asked: true},
		{name: "not native", reads: []TransferState{TransferAbsent}, remove: ErrNotNative, status: http.StatusNoContent, legacy: true, asked: true},
	} {
		t.Run(strings.ReplaceAll(row.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
			if row.sighting {
				if _, err := frame.database.Pool.Exec(context.Background(), `insert into envoy_transfers_sighting (created_at) values ($1)`, sighted); err != nil {
					t.Fatalf("record the sighting: %v", err)
				}
			}
			frame.removal.transfer = func(_ string, call int) (TransferState, error) {
				if call == row.readErr {
					return 0, ErrTransferUnreadable
				}
				if len(row.reads) == 0 {
					return TransferAbsent, nil
				}
				return row.reads[min(call, len(row.reads))-1], nil
			}
			frame.removal.bucket = row.bucket
			if row.remove != nil {
				frame.removal.answeringErr(row.remove)
			}
			session := "planner"
			if row.name == "no key subject for the id" {
				session = strings.Repeat("s", 1906)
			}
			frame.follow(session)
			code := ""
			if row.status == http.StatusServiceUnavailable {
				code = apicode.EnvoyUnavailable.Name()
			}
			requireAnswer(t, row.name, frame.remove(t, "v1", session), row.status, code)
			if ran := len(frame.listener.unsubscribeCalls()) == 1; ran != row.legacy {
				t.Fatalf("%s: legacy part ran %t, want %t", row.name, ran, row.legacy)
			}
			if marked := frame.count(t, "subscription.remove_legacy_done") == 1; marked != row.legacy {
				t.Fatalf("%s: legacy part marked %t, want %t", row.name, marked, row.legacy)
			}
			if asked := len(frame.removal.sent()) == 1; asked != row.asked {
				t.Fatalf("%s: catch-up asked %t, want %t", row.name, asked, row.asked)
			}
			removed := frame.removed(t, session)
			if (len(removed) == 1) != (row.status == http.StatusNoContent) {
				t.Fatalf("%s: %d subscription.removed after a %d", row.name, len(removed), row.status)
			}
			if row.remove == ErrNotNative && removed[0].Seq != nil {
				t.Fatalf("%s: the removal carries seq %d, want none after not_native", row.name, *removed[0].Seq)
			}
		})
	}

	t.Run("an_actor_that_proves_no_asker", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.follow("planner")
		frame.seedRequest(t, "planner", model.Actor{Kind: "session", ID: "planner"}, false)
		frame.sweep(t)
		if refused := frame.count(t, "subscription.remove_refused"); refused != 1 || len(frame.open(t, "planner")) != 0 {
			t.Fatalf("%d subscription.remove_refused, want the record ended", refused)
		}
		if reads, sent, calls := frame.removal.transferReads("planner"), frame.removal.sent(), frame.listener.unsubscribeCalls(); reads != 0 || len(sent) != 0 || len(calls) != 0 {
			t.Fatalf("%d transfer reads, %v sent to catch-up and %v listener calls, want none", reads, sent, calls)
		}
	})
}

// Each pass of the pending-removal step records the transfer bucket's sighting at first sight, with
// no removal pending, and no later pass moves it.
func TestTheSweepRecordsTheTransfersSightingOnAPassWithNoRemoval(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{})
	created := time.Date(2026, time.December, 1, 9, 30, 0, 0, time.UTC)
	frame.removal.bucket = func() (time.Time, bool, error) { return created, true, nil }
	frame.sweep(t)
	frame.removal.bucket = func() (time.Time, bool, error) { return created.Add(time.Hour), true, nil }
	frame.sweep(t)
	var sighting time.Time
	if err := frame.database.Pool.QueryRow(context.Background(), `select created_at from envoy_transfers_sighting`).Scan(&sighting); err != nil {
		t.Fatalf("read the sighting: %v", err)
	}
	if !sighting.Equal(created) {
		t.Fatalf("the sighting holds %s, want the first pass's %s", sighting, created)
	}
}

// Every attempt of one removal sends catch-up the record's own change id: the request's, a client's
// retry and the sweep's.
func TestTheRemovalSendsTheSameChangeIdOnEveryAttempt(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the first DELETE", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	requireAnswer(t, "the retry", frame.remove(t, "v2", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	frame.sweep(t)
	open := frame.open(t, "planner")
	sent := frame.removal.sent()
	if len(open) != 1 || len(sent) != 3 {
		t.Fatalf("%d records and %d requests, want one record asked three times", len(open), len(sent))
	}
	want := removalChangeID(open[0].RequestID, open[0].CreatedAt)
	for _, request := range sent {
		if request.Change != want {
			t.Fatalf("catch-up was sent %+v, want change %s on every attempt", sent, want)
		}
	}
}

// A client's retry of a pending removal whose legacy follow is gone takes that record and answers
// 503 while catch-up is down: it never completes the removal from the follow's absence alone.
func TestAClientRetryOfAPendingRemovalWhoseLegacyFollowIsGoneAnswers503AndStaysPending(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the first DELETE", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	if frame.follows("planner") {
		t.Fatal("the legacy part left the follow")
	}
	requireAnswer(t, "the retry", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	if records, open := frame.count(t, "subscription.remove_requested"), frame.open(t, "planner"); records != 1 || len(open) != 1 {
		t.Fatalf("%d records, %d pending, want the one record pending", records, len(open))
	}
}

// The sweep reruns only catch-up's part once the legacy part succeeded, so a follow the session's
// heartbeat made again after it stays.
func TestTheSweepDoesNotDeleteAFollowMadeAfterTheLegacyPartSucceeded(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the DELETE", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	frame.follow("planner")
	frame.removal.answering(nil)
	frame.sweep(t)
	if open := frame.open(t, "planner"); len(open) != 0 {
		t.Fatalf("%d removals still pending after the sweep, want none", len(open))
	}
	if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 || !frame.follows("planner") {
		t.Fatalf("the listener was asked %v and the later follow kept %t, want one call and the follow kept", calls, frame.follows("planner"))
	}
}

// A request and the sweep never run the legacy part of one record at once: while a request's
// listener call holds the record's lock, a sweep pass skips the record and a second request waits,
// then answers 204 once the first is done, and the listener sees one legacy call. With every slot of
// the legacy locks taken, a DELETE answers 503 at once and a sweep pass skips the record, each with
// no listener call.
func TestARequestAndTheSweepNeverRunTheLegacyPartOfOneRecordTogether(t *testing.T) {
	t.Parallel()
	t.Run("the_lock", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.follow("planner")
		entered, release := make(chan struct{}, 1), make(chan struct{})
		// A test that fails while the first request's listener call is held releases it first, so
		// the listener's close does not wait on that call for ever.
		releaseOnce := sync.OnceFunc(func() { close(release) })
		testcleanup.Add(t, releaseOnce)
		frame.listener.mu.Lock()
		frame.listener.holdUnsubscribe = func() {
			entered <- struct{}{}
			<-release
		}
		frame.listener.mu.Unlock()
		first := make(chan *httptest.ResponseRecorder, 1)
		go func() { first <- frame.remove(t, "v1", "planner") }()
		testwait.Receive(t, "the first request's listener call", entered)
		frame.listener.mu.Lock()
		frame.listener.holdUnsubscribe = nil
		frame.listener.mu.Unlock()

		frame.sweep(t)
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
			t.Fatalf("the sweep made listener calls %v while the request held the record", calls)
		}
		var tried time.Time
		readTried := func() time.Time {
			var at time.Time
			if err := frame.database.Pool.QueryRow(context.Background(), `select last_tried_at from subscription_removal_attempts`).Scan(&at); err != nil {
				t.Fatalf("read the attempt: %v", err)
			}
			return at
		}
		tried = readTried()
		second := make(chan *httptest.ResponseRecorder, 1)
		go func() { second <- frame.remove(t, "v1", "planner") }()
		testwait.Until(t, "the second request's attempt", func() (time.Time, bool) {
			at := readTried()
			return at, at.After(tried)
		})
		releaseOnce()
		requireAnswer(t, "the first request", testwait.Receive(t, "the first request's answer", first), http.StatusNoContent, "")
		requireAnswer(t, "the second request", testwait.Receive(t, "the second request's answer", second), http.StatusNoContent, "")
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 {
			t.Fatalf("the listener saw %d legacy calls, want one", len(calls))
		}
		if removed := frame.removed(t, "planner"); len(removed) != 1 {
			t.Fatalf("%d subscription.removed, want one", len(removed))
		}
	})
	t.Run("the_slots", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.served.removalLocks = semaphore.NewWeighted(1)
		if !frame.served.removalLocks.TryAcquire(1) {
			t.Fatal("take the one slot")
		}
		frame.follow("planner")
		requireAnswer(t, "the DELETE with every slot taken", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
		frame.sweep(t)
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
			t.Fatalf("listener calls %v with every slot taken, want none", calls)
		}
		frame.served.removalLocks.Release(1)
		frame.sweep(t)
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 1 || len(frame.open(t, "planner")) != 0 {
			t.Fatalf("once a slot is free the sweep made %v, want the removal done", calls)
		}
	})
}

// A retry whose interest lists the record's topics in another order takes the pending record rather
// than committing a second one.
func TestARetryWhoseTopicsComeInAnotherOrderTakesThePendingRecord(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{})
	frame.follow("planner")
	frame.failingListener(true)
	requireAnswer(t, "the refused DELETE", frame.remove(t, "v1", "planner"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	frame.failingListener(false)
	frame.listener.mu.Lock()
	slices.Reverse(frame.listener.interests["planner"])
	frame.listener.mu.Unlock()
	requireAnswer(t, "the retry", frame.remove(t, "v1", "planner"), http.StatusNoContent, "")
	if records := frame.count(t, "subscription.remove_requested"); records != 1 {
		t.Fatalf("%d records, want the retry to take the pending one", records)
	}
}

// The sweep completes a pending removal with no call of the client once catch-up answers, and leaves
// pending one catch-up answers unavailable and one whose legacy part fails.
func TestThePendingRemovalSweepCompletesARemovalWithNoClientCallOnceCatchUpAnswers(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.removal.answeringErr(ErrNoResponders)
	for _, session := range []string{"done", "down"} {
		frame.follow(session)
		requireAnswer(t, session, frame.remove(t, "v1", session), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	}
	frame.seedRequest(t, "legacy", aliceActor, false)
	frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
		if request.SessionID == "down" {
			return NativeRemovalResult{}, &NativeUnavailableError{}
		}
		return NativeRemovalResult{Contexts: 1}, nil
	})
	frame.failingListener(true)
	frame.sweep(t)
	for session, pending := range map[string]bool{"done": false, "down": true, "legacy": true} {
		if open := frame.open(t, session); (len(open) == 1) != pending {
			t.Fatalf("%s: %d pending after the sweep, want pending %t", session, len(open), pending)
		}
	}
}

// A removal stays pending while no sweep runs, and the next pass finishes it.
func TestAStoppedSweepLeavesARemovalPending(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(ErrNativeTimeout)
	requireAnswer(t, "the DELETE", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	frame.removal.answering(nil)
	if open := frame.open(t, "planner"); len(open) != 1 || len(frame.removed(t, "planner")) != 0 {
		t.Fatalf("with no sweep %d pending, want the removal pending", len(open))
	}
	frame.sweep(t)
	if open := frame.open(t, "planner"); len(open) != 0 {
		t.Fatalf("after a pass %d pending, want none", len(open))
	}
}

// A pending removal outlives its process: a second process on the same database sweeps it under the
// record's own change id.
func TestAPendingRemovalSurvivesARestartAndTheNextProcessSweepsIt(t *testing.T) {
	t.Parallel()
	first := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	first.follow("planner")
	first.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the DELETE", first.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	next := newRemovalFrame(t, removalFrameOptions{database: first.database, key: first.key})
	next.sweep(t)
	if open := next.open(t, "planner"); len(open) != 0 {
		t.Fatalf("the next process left %d pending, want the removal swept", len(open))
	}
	if a, b := first.removal.sent(), next.removal.sent(); len(a) != 1 || len(b) != 1 || a[0].Change != b[0].Change {
		t.Fatalf("change ids %+v then %+v, want one change id across the restart", a, b)
	}
}

// The pending-removal step drives the open records one at a time, oldest last attempt first, and
// stops at its first timeout: (a) of five, two answered at once and the third never, the pass
// completes two, waits 10 s on the third, starts no other, and the delivery pass of the same
// maintenancePass still ran; (d) with no responders the pass goes on through every removal; (e) two
// processes on one database count an overdue removal once, after the pass's own attempt, and never
// one that pass completes; (f) a record an older build committed, with no attempt row, comes first.
// The step also starts no removal once it has run 20 s. One transfer read is bounded at 1 s as a
// whole: a Transfer that answers just under 1 s and a bucket read after it time the read out at 1 s,
// and the step stops there. The step ends 34 s after its start, its database waits included: an
// attempt waiting on its attempt row, which the test's transaction holds, ends there, logged, and
// leaves the record pending.
func TestThePendingRemovalStepStopsAtItsFirstTimeoutAndTakesTheOldestAttemptFirst(t *testing.T) {
	t.Parallel()
	sessions := []string{"s1", "s2", "s3", "s4", "s5"}
	t.Run("a", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		for _, session := range sessions {
			frame.seedRequest(t, session, aliceActor, true)
		}
		frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
			if request.SessionID == "s3" {
				return NativeRemovalResult{}, ErrNativeTimeout
			}
			return NativeRemovalResult{Contexts: 1}, nil
		})
		if delivered := frame.sweep(t); !delivered {
			t.Fatal("the delivery pass did not run in the same maintenance pass")
		}
		sent := frame.removal.sent()
		if len(sent) != 3 || sent[2].SessionID != "s3" || frame.removal.waits[2] != 10*time.Second {
			t.Fatalf("the pass sent %+v with waits %v, want s1, s2 and s3 alone, s3 waited 10 s", sent, frame.removal.waits)
		}
		for session, pending := range map[string]bool{"s1": false, "s2": false, "s3": true, "s4": true, "s5": true} {
			if open := frame.open(t, session); (len(open) == 1) != pending {
				t.Fatalf("%s pending %t, want %t", session, len(open) == 1, pending)
			}
		}
		frame.removal.answering(nil)
		frame.sweep(t)
		if sent := frame.removal.sent()[3:]; len(sent) != 3 || sent[0].SessionID != "s4" || sent[2].SessionID != "s3" {
			t.Fatalf("the next pass sent %+v, want s4 and s5 first and the timed-out s3 last", sent)
		}
	})
	t.Run("d", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		for _, session := range sessions {
			frame.seedRequest(t, session, aliceActor, true)
		}
		frame.removal.answeringErr(ErrNoResponders)
		frame.sweep(t)
		if sent := frame.removal.sent(); len(sent) != len(sessions) {
			t.Fatalf("with no responders the pass sent %d requests, want one for each of %d removals", len(sent), len(sessions))
		}
	})
	t.Run("e", func(t *testing.T) {
		t.Parallel()
		a := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		b := newRemovalFrame(t, removalFrameOptions{database: a.database, key: a.key})
		for _, frame := range []removalFrame{a, b} {
			frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
				if request.SessionID == "s1" {
					return NativeRemovalResult{}, &NativeUnavailableError{}
				}
				return NativeRemovalResult{Contexts: 1}, nil
			})
		}
		for _, session := range []string{"s1", "s2"} {
			record := a.seedRequest(t, session, aliceActor, true)
			if err := a.served.markRemovalAttempt(context.Background(), record.RequestID); err != nil {
				t.Fatalf("record the first answer of %s: %v", session, err)
			}
		}
		a.ageAttempts(t)
		a.sweep(t)
		b.sweep(t)
		a.sweep(t)
		if got := a.counter(removalsOverdueMetric, "") + b.counter(removalsOverdueMetric, ""); got != 1 {
			t.Fatalf("the two processes counted %d overdue removals, want the unavailable one, once", got)
		}
		if got := a.logged(followRemovalOverdueLine) + b.logged(followRemovalOverdueLine); got != 1 {
			t.Fatalf("%d overdue lines, want one", got)
		}
	})
	t.Run("f", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		for _, session := range []string{"s1", "s2"} {
			record := frame.seedRequest(t, session, aliceActor, true)
			if err := frame.served.markRemovalAttempt(context.Background(), record.RequestID); err != nil {
				t.Fatalf("record an attempt of %s: %v", session, err)
			}
		}
		frame.ageAttempts(t)
		frame.seedRequest(t, "older", aliceActor, true)
		frame.sweep(t)
		if sent := frame.removal.sent(); len(sent) != 3 || sent[0].SessionID != "older" {
			t.Fatalf("the pass sent %+v, want the older build's removal first", sent)
		}
	})
	t.Run("the_start_bound", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true, clock: fake})
		for _, session := range sessions {
			frame.seedRequest(t, session, aliceActor, true)
		}
		frame.removal.answering(func(context.Context, NativeRemovalRequest, int) (NativeRemovalResult, error) {
			fake.Set(fake.Now().Add(9 * time.Second))
			return NativeRemovalResult{}, ErrNoResponders
		})
		frame.sweep(t)
		if sent := frame.removal.sent(); len(sent) != 3 {
			t.Fatalf("the pass started %d removals with each taking 9 s, want three: none starts past 20 s", len(sent))
		}
	})
	t.Run("the_transfer_read_bound", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true, clock: fake})
		sighted := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
		if _, err := frame.database.Pool.Exec(context.Background(), `insert into envoy_transfers_sighting (created_at) values ($1)`, sighted); err != nil {
			t.Fatalf("record the sighting: %v", err)
		}
		for _, session := range []string{"s1", "s2"} {
			frame.seedRequest(t, session, aliceActor, true)
		}
		frame.removal.transfer = func(string, int) (TransferState, error) {
			fake.Advance(time.Second - time.Millisecond)
			return TransferAbsent, nil
		}
		frame.removal.bucket = func() (time.Time, bool, error) {
			fake.Advance(2 * time.Millisecond)
			return sighted, true, nil
		}
		frame.sweep(t)
		if sent, later := frame.removal.sent(), frame.removal.transferReads("s2"); len(sent) != 0 || later != 0 {
			t.Fatalf("the pass sent %+v and made %d transfer reads of the next removal, want the first read timed out at 1 s and the step stopped there",
				sent, later)
		}
		for _, session := range []string{"s1", "s2"} {
			if open := frame.open(t, session); len(open) != 1 {
				t.Fatalf("%s: %d pending, want the removal pending", session, len(open))
			}
		}
	})
	t.Run("the_step_deadline", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true, clock: fake})
		record := frame.seedRequest(t, "s1", aliceActor, true)
		ctx := context.Background()
		holder, err := frame.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the attempt row's holder: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, `
			insert into subscription_removal_attempts (request_event_id, first_answered_at, last_tried_at) values ($1, now(), now())`,
			record.RequestID); err != nil {
			t.Fatalf("hold the removal's attempt row: %v", err)
		}
		deadline := fake.Now().Add(34 * time.Second)
		swept := make(chan bool, 1)
		go func() { swept <- frame.sweep(t) }()
		if state := testwait.Until(t, "the sweep's attempt to wait on the attempt row the test holds, or the sweep to return", func() (string, bool) {
			select {
			case <-swept:
				return "returned", true
			default:
			}
			waiting, err := storetest.LockWaiters(ctx, holder)
			if err != nil {
				t.Fatalf("read the waiters behind the attempt row: %v", err)
			}
			return "waiting", waiting > 0
		}); state != "waiting" {
			t.Fatal("the sweep returned before its attempt waited on the attempt row")
		}
		fake.AwaitArmedAt(t, "the step's deadline, 34 s after its start", deadline)
		fake.Set(deadline)
		testwait.Receive(t, "the sweep's return at the step's deadline", swept)
		if open, removed := frame.open(t, "s1"), frame.removed(t, "s1"); len(open) != 1 || len(removed) != 0 {
			t.Fatalf("%d pending and %d removals after the step's deadline, want the removal pending", len(open), len(removed))
		}
		if got := frame.logged("a pending removal's attempt failed"); got != 1 {
			t.Fatalf("%d lines of the failed attempt, want one; the server logged:\n%s", got, frame.logs.String())
		}
	})
}

// The first counter counts each 503 that no responders causes, and nothing else; the overdue counter
// counts each removal once, step on or off, after its own attempt in the first pass one sweep
// interval after its first answer, and never one that pass completes; the refused counter counts each
// refusal under its code. Each count writes its line.
func TestEachNoRespondersAnswerAndEachOverdueOrRefusedRemovalIsCounted(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	for name, labels := range map[string]string{
		removalUnavailableMetric: `{cause="no_responders"}`, removalsOverdueMetric: "",
		removalsRefusedMetric: `{code="bad_request"}`,
	} {
		if got := frame.counter(name, labels); got != 0 {
			t.Fatalf("%s%s reads %d at start, want 0", name, labels, got)
		}
	}
	if got := frame.counter(removalsRefusedMetric, `{code="OAUTH_SCOPE_REQUIRED"}`); got != 0 {
		t.Fatalf("the scope refusals read %d at start, want 0", got)
	}

	answers := map[string]error{
		"noresponders": ErrNoResponders, "permission": ErrNativePermission, "unavailable": &NativeUnavailableError{},
		"timeout": ErrNativeTimeout, "recovers": ErrNoResponders, "refused": &NativeRefusedError{Code: "bad_request"},
	}
	var mu sync.Mutex
	frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := answers[request.SessionID]; err != nil {
			return NativeRemovalResult{}, err
		}
		return NativeRemovalResult{Contexts: 1}, nil
	})
	frame.removal.transfer = func(sessionID string, _ int) (TransferState, error) {
		if sessionID == "held" {
			return TransferOpen, nil
		}
		return TransferAbsent, nil
	}
	for _, session := range []string{"noresponders", "permission", "unavailable", "recovers", "refused", "held", "normal", "timeout"} {
		frame.follow(session)
		frame.remove(t, "v1", session)
	}
	if got := frame.counter(removalUnavailableMetric, `{cause="no_responders"}`); got != 2 {
		t.Fatalf("the no-responders counter reads %d after two such answers, want 2", got)
	}
	if got := frame.logged(followRemovalNoRespondersLine); got != 2 {
		t.Fatalf("%d no-responders lines, want 2", got)
	}
	if got := frame.counter(removalsRefusedMetric, `{code="bad_request"}`); got != 1 || frame.logged(followRemovalRefusedLine) != 1 {
		t.Fatalf("the refused counter reads %d, want 1 with its line", got)
	}
	if open := frame.open(t, "permission"); len(open) != 1 {
		t.Fatal("a permission refusal ended the removal, want it pending")
	}

	mu.Lock()
	answers["recovers"], answers["permission"] = nil, nil
	mu.Unlock()
	frame.ageAttempts(t)
	frame.sweep(t)
	if got := frame.counter(removalsOverdueMetric, ""); got != 4 {
		t.Fatalf("the overdue counter reads %d after the first pass past an interval, want 4: no responders, unavailable, held and timeout", got)
	}
	if got := frame.logged(followRemovalOverdueLine); got != 4 {
		t.Fatalf("%d overdue lines, want 4", got)
	}
	for _, session := range []string{"recovers", "permission"} {
		if open := frame.open(t, session); len(open) != 0 {
			t.Fatalf("%s is still pending after the pass", session)
		}
	}
	frame.sweep(t)
	if got := frame.counter(removalsOverdueMetric, ""); got != 4 {
		t.Fatalf("the overdue counter reads %d after a later pass, want 4", got)
	}

	off := newRemovalFrame(t, removalFrameOptions{})
	off.follow("planner")
	off.failingListener(true)
	off.remove(t, "v1", "planner")
	off.ageAttempts(t)
	off.sweep(t)
	off.sweep(t)
	if got := off.counter(removalsOverdueMetric, ""); got != 1 {
		t.Fatalf("step off: the overdue counter reads %d for a removal whose legacy call fails, want 1", got)
	}

	bucket := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	if _, err := bucket.database.Pool.Exec(context.Background(), `insert into envoy_transfers_sighting (created_at) values (now())`); err != nil {
		t.Fatalf("record the sighting: %v", err)
	}
	bucket.removal.transfer = func(string, int) (TransferState, error) { return TransferNoBucket, nil }
	bucket.follow("planner")
	requireAnswer(t, "a gone bucket", bucket.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	bucket.ageAttempts(t)
	bucket.sweep(t)
	if got := bucket.counter(removalsOverdueMetric, ""); got != 1 || bucket.counter(removalUnavailableMetric, `{cause="no_responders"}`) != 0 {
		t.Fatalf("a gone bucket: overdue %d, want 1 and nothing more", got)
	}
}

// The open-removal read finds its records through the two indexes on events and scans no events.
func TestTheOpenRemovalReadUsesItsIndexes(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{})
	frame.seedRequest(t, "planner", aliceActor, false)
	ctx := context.Background()
	tx, err := frame.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+openRemovalRequestsRead).Scan(&raw); err != nil {
		t.Fatalf("explain the open-removal read: %v", err)
	}
	plan := explaintest.OnePlan(t, raw)
	used := map[string]bool{}
	for _, scan := range explaintest.IndexScans(t, plan) {
		used[scan.Index] = true
	}
	for _, index := range []string{"events_open_removal_requests", "events_removal_request_answers"} {
		if !used[index] {
			t.Errorf("the open-removal read does not use %s:\n%s", index, explaintest.Outline(t, plan))
		}
	}
	if explaintest.SeqScansRelation(t, plan, "events") {
		t.Errorf("the open-removal read scans events:\n%s", explaintest.Outline(t, plan))
	}
}

// keyedRemoval is a person's keyed /api/v2 subscriber DELETE of session's follow.
func (f removalFrame) keyedRemoval(t *testing.T, session, key string) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, f.handler, http.MethodDelete, "/api/v2/issues/"+f.key+"/subscribers/"+session, nil, "alice", key)
}

// A keyed /api/v2 repeat of a removal whose attempt ran with the step on resumes its record and
// answers it as it stands, with Idempotency-Replayed: 503 while catch-up has no responders, 204 once
// it removed the topics, never 409 KEY_COMMITTED; a record catch-up refused answers 502 again with no
// new record and no request to catch-up, and one the scope refusal ended 403. A repeat of a removal
// the sweep completed answers 404 where its subscription.removed carries none_removed true: a record
// with no legacy follow whose catch-up part counted no context or answered not_native. It answers 204
// where its subscription.removed carries no true none_removed: a record with no legacy follow whose
// catch-up part removed the topics from one context, and one with a legacy follow whose catch-up part
// counted none. At either value of the step a repeat after a 204 answers 204 with one
// subscription.removed. With the step off a repeat after the legacy part's 502 answers 409
// KEY_COMMITTED, as main does.
func TestAKeyedRepeatOfAPendingRemovalResumesItsRecord(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the first DELETE", frame.keyedRemoval(t, "planner", "k1"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	again := frame.keyedRemoval(t, "planner", "k1")
	requireAnswer(t, "the repeat while no responders", again, http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	if !replayed(again) || len(frame.open(t, "planner")) != 1 {
		t.Fatalf("the repeat replayed %t with %d pending, want it replayed and the record pending", replayed(again), len(frame.open(t, "planner")))
	}
	frame.removal.answering(nil)
	done := frame.keyedRemoval(t, "planner", "k1")
	requireAnswer(t, "the repeat once catch-up answers", done, http.StatusNoContent, "")
	if !replayed(done) || len(frame.removed(t, "planner")) != 1 || frame.count(t, "subscription.remove_requested") != 1 {
		t.Fatalf("the repeat replayed %t with %d removals, want it replayed and one subscription.removed", replayed(done), len(frame.removed(t, "planner")))
	}
	after := frame.keyedRemoval(t, "planner", "k1")
	requireAnswer(t, "a repeat after the 204", after, http.StatusNoContent, "")
	if !replayed(after) || len(frame.removed(t, "planner")) != 1 {
		t.Fatalf("a repeat after the 204 replayed %t with %d removals, want one", replayed(after), len(frame.removed(t, "planner")))
	}

	frame.follow("refused")
	frame.removal.answeringErr(&NativeRefusedError{Code: "bad_request", Reason: "refused"})
	requireAnswer(t, "the refused DELETE", frame.keyedRemoval(t, "refused", "k2"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	asked := len(frame.removal.sent())
	repeat := frame.keyedRemoval(t, "refused", "k2")
	requireAnswer(t, "the refused DELETE's repeat", repeat, http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	if !replayed(repeat) || len(frame.removal.sent()) != asked || frame.count(t, "subscription.remove_requested") != 2 {
		t.Fatalf("the refused repeat replayed %t, asked catch-up again %t, %d records; want it replayed, nothing asked, no new record",
			replayed(repeat), len(frame.removal.sent()) != asked, frame.count(t, "subscription.remove_requested"))
	}

	frame.follow("scope")
	frame.removal.answeringErr(ErrNoResponders)
	requireAnswer(t, "the scope row's DELETE", frame.keyedRemoval(t, "scope", "k3"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	record := frame.open(t, "scope")[0]
	if _, err := frame.served.refuseRemoval(context.Background(), record, aliceActor, apicode.OAuthScopeRequired.Name(), "the scope row"); err != nil {
		t.Fatalf("end the record with the scope refusal: %v", err)
	}
	requireAnswer(t, "the scope-refused record's repeat", frame.keyedRemoval(t, "scope", "k3"), http.StatusForbidden, apicode.OAuthScopeRequired.Name())

	parts := []struct {
		name     string
		session  string
		follows  bool
		contexts uint64
		err      error
		status   int
		code     string
		mark     string
	}{
		{"i_no_legacy_follow_no_context", "nofollow", false, 0, nil, http.StatusNotFound, apicode.SubscriberNotFound.Name(), "true"},
		{"ii_no_legacy_follow_not_native", "notnative", false, 0, ErrNotNative, http.StatusNotFound, apicode.SubscriberNotFound.Name(), "true"},
		{"iii_no_legacy_follow_one_context", "onecontext", false, 1, nil, http.StatusNoContent, "", ""},
		{"iv_legacy_follow_no_context", "counted", true, 0, nil, http.StatusNoContent, "", ""},
	}
	frame.removal.answeringErr(ErrNoResponders)
	for _, part := range parts {
		if part.follows {
			frame.follow(part.session)
		}
		requireAnswer(t, part.session+"'s first DELETE", frame.keyedRemoval(t, part.session, "k-"+part.session), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	}
	frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
		for _, part := range parts {
			if part.session == request.SessionID {
				return NativeRemovalResult{Contexts: part.contexts}, part.err
			}
		}
		return NativeRemovalResult{}, ErrNoResponders
	})
	frame.sweep(t)
	for _, part := range parts {
		t.Run(part.name, func(t *testing.T) {
			var mark *string
			if err := frame.database.Pool.QueryRow(context.Background(), `
				select payload ->> 'none_removed' from events
				where issue_key = $1 and type = 'subscription.removed' and payload ->> 'session_id' = $2`,
				frame.key, part.session).Scan(&mark); err != nil {
				t.Fatalf("read the sweep's subscription.removed: %v", err)
			}
			got := ""
			if mark != nil {
				got = *mark
			}
			if got != part.mark {
				t.Fatalf("the sweep's subscription.removed carries none_removed %q, want %q (empty: no member)", got, part.mark)
			}
			repeat := frame.keyedRemoval(t, part.session, "k-"+part.session)
			requireAnswer(t, "the repeat after the sweep's completion", repeat, part.status, part.code)
			if !replayed(repeat) {
				t.Fatal("the repeat after the sweep's completion was not replayed")
			}
		})
	}

	off := newRemovalFrame(t, removalFrameOptions{})
	off.follow("planner")
	requireAnswer(t, "step off", off.keyedRemoval(t, "planner", "k4"), http.StatusNoContent, "")
	if repeat := off.keyedRemoval(t, "planner", "k4"); repeat.Code != http.StatusNoContent || !replayed(repeat) || len(off.removed(t, "planner")) != 1 {
		t.Fatalf("step off, a repeat after the 204: status=%d replayed=%t, want 204 replayed and one removal", repeat.Code, replayed(repeat))
	}
	off.follow("refused")
	off.failingListener(true)
	requireAnswer(t, "step off, the legacy part's 502", off.keyedRemoval(t, "refused", "k5"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	requireAnswer(t, "step off, its repeat", off.keyedRemoval(t, "refused", "k5"), http.StatusConflict, contracts.IdempotencyKeyCommitted)
}

// A record committed with the step off by a credential that proves no session ends once the step is
// on, before any transfer read, legacy call or request to catch-up: the first sweep pass after the
// turn-on refuses it under OAUTH_SCOPE_REQUIRED, counted, with the legacy follow kept; a retry by the
// same credential ends it the same way before its 403, commits no new record, and the next pass
// sends nothing for it.
func TestARecordWhoseActorProvesNoSessionEndsBeforeTheTransferRead(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry_%t", retry), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			frame := newRemovalFrame(t, removalFrameOptions{database: database})
			token := personalTokenHolding(t, database)
			frame.follow("planner")
			frame.failingListener(true)
			path := "/api/v1/issues/" + frame.key + "/subscribers/planner"
			requireAnswer(t, "the step-off DELETE", agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token),
				http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
			frame.failingListener(false)
			writeTurnOnRecord(t, database)
			if retry {
				requireAnswer(t, "the retry", agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token),
					http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				if records := frame.count(t, "subscription.remove_requested"); records != 1 {
					t.Fatalf("the retry left %d records, want no new one", records)
				}
			}
			frame.sweep(t)
			if refused := frame.count(t, "subscription.remove_refused"); refused != 1 || len(frame.open(t, "planner")) != 0 {
				t.Fatalf("%d subscription.remove_refused, want the record ended once", refused)
			}
			if got := frame.counter(removalsRefusedMetric, `{code="OAUTH_SCOPE_REQUIRED"}`); got != 1 || frame.logged(followRemovalRefusedLine) != 1 {
				t.Fatalf("the scope refusals read %d, want 1 with its line", got)
			}
			if reads, sent, calls := frame.removal.transferReads("planner"), frame.removal.sent(), frame.listener.unsubscribeCalls(); reads != 0 || len(sent) != 0 || len(calls) != 0 {
				t.Fatalf("%d transfer reads, %v sent and %v listener calls, want none", reads, sent, calls)
			}
			if !frame.follows("planner") {
				t.Fatal("the legacy follow is gone, want it kept")
			}
		})
	}
}

// The sweep reads the turn-on record in each attempt's own transactions, with the setting off and no
// catch-up: with the record present a removal whose legacy part is done stays pending; with the
// record written after the attempt's first read and before its completion, the completion's read
// under the owner's lock finds it and writes no subscription.removed.
func TestTheSweepLeavesARemovalPendingWhileTheTurnOnRecordExists(t *testing.T) {
	t.Parallel()
	t.Run("record_present", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{noRemover: true})
		frame.seedRequest(t, "planner", aliceActor, true)
		writeTurnOnRecord(t, frame.database)
		frame.sweep(t)
		if open, removed := frame.open(t, "planner"), frame.removed(t, "planner"); len(open) != 1 || len(removed) != 0 {
			t.Fatalf("%d pending and %d removals, want the removal pending", len(open), len(removed))
		}
	})
	t.Run("record_written_before_the_completion", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		frame := newRemovalFrame(t, removalFrameOptions{database: database, noRemover: true, hooks: removalHooks{
			beforeCompletion: func(context.Context, pendingRemoval) { writeTurnOnRecord(t, database) },
		}})
		frame.seedRequest(t, "planner", aliceActor, true)
		frame.sweep(t)
		if open, removed := frame.open(t, "planner"), frame.removed(t, "planner"); len(open) != 1 || len(removed) != 0 {
			t.Fatalf("%d pending and %d removals, want the removal pending", len(open), len(removed))
		}
	})
}

// A pass whose read of the transfer bucket fails writes no sighting, logs the failure once, and still
// tries its removals: with the step off, a pending removal's legacy call succeeds and completes it.
func TestASweepPassWhoseBucketReadFailsStillTriesItsRemovals(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{})
	frame.follow("planner")
	frame.failingListener(true)
	frame.remove(t, "v1", "planner")
	frame.failingListener(false)
	frame.removal.bucket = func() (time.Time, bool, error) { return time.Time{}, false, ErrTransferUnreadable }
	frame.sweep(t)
	var sightings int
	if err := frame.database.Pool.QueryRow(context.Background(), `select count(*) from envoy_transfers_sighting`).Scan(&sightings); err != nil {
		t.Fatalf("count the sightings: %v", err)
	}
	if sightings != 0 || frame.logged("could not read the transfer bucket") != 1 || len(frame.open(t, "planner")) != 0 {
		t.Fatalf("%d sightings, %d failure lines and %d pending, want none, one and none", sightings,
			frame.logged("could not read the transfer bucket"), len(frame.open(t, "planner")))
	}
}

// While the turn-on record exists, a subscription.removed without the step's mark, as a build from
// before the step writes it to complete a removal, is refused at its insert with check_violation, so
// that build's removal answers an error and stays pending, and a sweep of this build then completes
// it with a marked subscription.removed. With no record the same unmarked insert is admitted and
// ends the removal.
func TestARemovedEventWithoutTheStepsMarkIsRefusedWhileTheRecordExists(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("record_%t", recorded), func(t *testing.T) {
			t.Parallel()
			frame := newRemovalFrame(t, removalFrameOptions{stepOn: recorded})
			record := frame.seedRequest(t, "planner", aliceActor, true)
			ctx := context.Background()
			tx, err := frame.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the older build's completion: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = frame.served.appendEvent(ctx, tx, record.Owner.event("subscription.removed", aliceActor, subscriptionRemovedPayload{
				SessionID: "planner", By: aliceActor, Topics: record.Topics, RequestEventID: record.RequestID,
			}))
			if !recorded {
				if err != nil {
					t.Fatalf("with no record: the unmarked subscription.removed: %v, want it admitted", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("with no record: commit the unmarked subscription.removed: %v", err)
				}
				if open := frame.open(t, "planner"); len(open) != 0 {
					t.Fatalf("with no record: %d pending, want the removal ended", len(open))
				}
				return
			}
			if !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) || !strings.Contains(err.Error(), "native_removal_latch") {
				t.Fatalf("with the record: the unmarked subscription.removed: %v, want check_violation naming the turn-on record", err)
			}
			_ = tx.Rollback(ctx)
			if open := frame.open(t, "planner"); len(open) != 1 || len(frame.removed(t, "planner")) != 0 {
				t.Fatalf("with the record: %d pending, want the removal pending and no subscription.removed", len(open))
			}
			frame.sweep(t)
			if removed := frame.removed(t, "planner"); len(removed) != 1 || removed[0].NativeRemovalProtocol != 1 {
				t.Fatalf("with the record: the sweep wrote %+v, want one marked subscription.removed", removed)
			}
		})
	}
}
