//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func searchIntakePath(issue string) string {
	return "/api/v2/issues/" + issue + "/search-intake"
}

func awaitSearchIntakeReader(t *testing.T, rig *testserver.IntentRig) {
	t.Helper()
	testwait.Until(t, "the updated reader to take the hold", func() (string, bool) {
		token, _, err := duty.HoldToken(t.Context(), rig.Database.Pool, "dispatch-outbox")
		return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
	})
}

func TestSearchIntakeDoesNotSendToASessionThatJustBecameController(t *testing.T) {
	const session = "s-intake-controller"
	const target = "session:" + session
	var controller atomic.Bool
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Title: "Intake session", Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "INTAKE", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) {
				if controller.Load() {
					return map[string]struct{}{session: {}}, nil
				}
				return nil, nil
			},
		},
	})
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read search settings: %d %s", response.Code, response.Body.String())
	}
	settings := apitest.DecodeBody[core.NewIssueSettings](t, response)
	if settings.Session != session {
		t.Fatalf("ordinary intake setting = %q, want %q", settings.Session, session)
	}
	issue := "/api/v1/issues/" + rig.Issue
	if route := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, issue, map[string]string{"route": target}, "alice"); route.Code != http.StatusOK {
		t.Fatalf("assign the intake route: %d %s", route.Code, route.Body.String())
	}
	testserver.RequireRelay(t, rig.Served)
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	send := func(body, path string, fields map[string]string, reason, state string) {
		t.Helper()
		fields["body"] = body
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, fields, "alice")
		post := rig.CreatedMessage(t, body, response)
		intents := testserver.AwaitIntentsSettled(t, rig.Database, post)
		if len(intents) != 1 || intents[0].Reason != reason || intents[0].State != state {
			t.Errorf("intent for %q = %+v, want one %s intent in state %s", body, intents, reason, state)
		}
	}
	const ordinary = "Search capture for an ordinary session"
	send(ordinary, searchIntakePath(rig.Issue), map[string]string{"session": settings.Session}, model.IntentReasonSearchIntake, model.IntentSent)
	if sends := rig.Listened.SendsOf(ordinary); len(sends) != 1 || sends[0].Session != session {
		t.Fatalf("ordinary search message reached %v, want exactly one send to %s", sends, session)
	}

	*api.ServerBeforeDeliveryCommitForTest(rig.Served) = func(context.Context, pgx.Tx, core.DeliveryWrite) error {
		controller.Store(true)
		return nil
	}
	const search = "Search capture after a role acquisition"
	send(search, searchIntakePath(rig.Issue), map[string]string{"session": settings.Session}, model.IntentReasonSearchIntake, model.IntentRefused)
	if sends := rig.Listened.SendsOf(search); len(sends) != 0 {
		t.Errorf("automatic search message reached the listener after the target became a controller: %v", sends)
	}
	const direct = "A person addressed this issue message"
	send(direct, issue+"/messages", map[string]string{"delivery": "aside", "target": target}, model.IntentReasonMention, model.IntentSent)
	if sends := rig.Listened.SendsOf(direct); len(sends) != 1 || sends[0].Session != session {
		t.Fatalf("addressed message reached %v, want exactly one send to %s", sends, session)
	}
	t.Logf("the deliberate message reached %s", session)
}

func TestSearchIntakeChecksClaimsAfterStampingItsFirstTry(t *testing.T) {
	const session = "s-intake-late-controller"
	const body = "Search capture while its recipient takes controller"
	var controller atomic.Bool
	stamp := storetest.NewStatementGate()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "LATE", listener, nil, testserver.TestServerOptions{
		Tracer: stamp,
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) {
				if controller.Load() {
					return map[string]struct{}{session: {}}, nil
				}
				return nil, nil
			},
		},
	})
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) { controller.Store(true) })
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"session": session, "body": body}, "alice")
	post := rig.CreatedMessage(t, body, response)
	intents := testserver.AwaitIntentsSettled(t, rig.Database, post)
	if !controller.Load() {
		t.Fatal("the outbox did not reach the first-try write that makes the session a controller")
	}
	if sends := rig.Listened.SendsOf(body); len(sends) != 0 || len(intents) != 1 || intents[0].State != model.IntentRefused {
		t.Fatalf("after the late claim, listener received %v and intents are %+v, want no send and one refusal", sends, intents)
	}
}

func TestSearchIntakeStaysPendingWithoutGuardedListener(t *testing.T) {
	const recipient = "ses_search_floor_pending"
	const body = "A Search offer awaiting a guarded listener"
	ctx := testwait.Context(t)
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		recipient: {Title: "Search compatibility recipient", Capabilities: []string{"aside"}},
	}, nil)
	upstream, err := url.Parse(listener.Url)
	if err != nil {
		t.Fatalf("parse the listener's address: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	var searchPosts, legacyPosts atomic.Int32
	before := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages/send/search-v1":
			searchPosts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		case "/v1/messages/send":
			legacyPosts.Add(1)
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, before.Close)
	listener.Url = before.URL
	rig := testserver.NewIntentRig(t, "FLOOR", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   recipient,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	broker := newOfflineSearchPublisher(t, rig.Database)
	deps := api.ServerDepsForTest(rig.Served)
	deps.ControllerDeliveryGate = true
	deps.AgentPublisher = broker
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)

	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"session": recipient, "body": body}, "alice")
	post := rig.CreatedMessage(t, body, response)
	testwait.Eventually(t, "the transient Search refusal to be recorded", func() bool {
		var intentState, attemptState, failure, envelope string
		var scheduled bool
		if err := rig.Database.Pool.QueryRow(ctx, `
			select i.state, d.state, coalesce(i.last_error, ''), coalesce(d.envelope_id, ''),
			       i.next_attempt_at is not null and i.attempt_count > 0
			from delivery_intents i
			join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			where i.post_kind = 'comment' and i.post_id = $1 and i.reason = $2`,
			post, model.IntentReasonSearchIntake).Scan(&intentState, &attemptState, &failure, &envelope, &scheduled); err != nil {
			t.Fatalf("read the Search intent of %s: %v", post, err)
		}
		if intentState != model.IntentPending || attemptState != model.DeliveryStatePending || envelope != "" {
			t.Fatalf("the Search intent is %s, its attempt %s with envelope %q (%s), want both pending and no envelope", intentState, attemptState, envelope, failure)
		}
		if failure == "" {
			return false
		}
		if !strings.Contains(failure, "guarded Search send") {
			t.Fatalf("the Search intent's failure is %q, want the guarded Search send named", failure)
		}
		return scheduled
	})
	if searchPosts.Load() == 0 || legacyPosts.Load() != 0 {
		t.Fatalf("Dispatch posted %d guarded Search sends and %d unguarded sends, want at least one guarded and no unguarded send", searchPosts.Load(), legacyPosts.Load())
	}
	if copies := storedOfflineSearchCopies(t, broker, recipient); len(copies) != 0 {
		t.Fatalf("Dispatch stored %+v for %s, want no copy while the listener serves no guarded Search send", copies, recipient)
	}
}

func TestSearchIntakeRetriesAfterControllerClaimReadFailure(t *testing.T) {
	t.Run("before the listener send", func(t *testing.T) { searchIntakeRetriesClaimRead(t, false) })
	t.Run("before the offline queue publish", func(t *testing.T) { searchIntakeRetriesClaimRead(t, true) })
}

func searchIntakeRetriesClaimRead(t *testing.T, offline bool) {
	t.Helper()
	const session = "s-intake-claims-retry"
	const target = "session:" + session
	const body = "Search capture during a controller claim read failure"
	lookupErr := errors.New("temporary controller claim read failure")
	var claimsUnavailable, failedRead atomic.Bool
	var guardedReads atomic.Int32
	publisher := conversations.NewAgentPublishRecorder()
	sessionEntry := apitest.ReadAsBeforeSession{Capabilities: []string{"aside"}}
	if offline {
		sessionEntry.answer = readAsBeforeNoLiveSession
	}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: sessionEntry,
	}, nil)
	options := testserver.TestServerOptions{
		TakeoverWindow: time.Nanosecond,
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) {
				if claimsUnavailable.Load() && (guardedReads.Add(1) > 1 || !offline) {
					failedRead.Store(true)
					return nil, lookupErr
				}
				return nil, nil
			},
		},
	}
	options.AgentPublisher = publisher
	rig := testserver.NewIntentRig(t, "RETRY", listener, nil, options)
	published := publisher.Published
	if offline {
		broker := newOfflineSearchPublisher(t, rig.Database)
		deps := api.ServerDepsForTest(rig.Served)
		deps.ControllerDeliveryGate = true
		deps.AgentPublisher = broker
		published = func() []contracts.Envelope { return storedOfflineSearchCopies(t, broker, session) }
	}
	settings := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")
	if settings.Code != http.StatusOK {
		t.Fatalf("read Search settings: %d %s", settings.Code, settings.Body)
	}
	if offered := apitest.DecodeBody[core.NewIssueSettings](t, settings).Session; offered != session {
		t.Fatalf("Search offered %q, want %q", offered, session)
	}
	*api.ServerBeforeDeliveryCommitForTest(rig.Served) = func(context.Context, pgx.Tx, core.DeliveryWrite) error {
		claimsUnavailable.Store(true)
		return nil
	}
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)

	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"session": session, "body": body}, "alice")
	post := rig.CreatedMessage(t, body, response)
	intent := testwait.Until(t, "the outbox to record the relay result while controller claims are unavailable", func() (model.DeliveryIntent, bool) {
		intents := testserver.IntentsOf(t, rig.Database, post)
		if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].Target != target || intents[0].EventID == nil {
			t.Fatalf("Search left %+v, want one Search intake intent for %s with an outbox event", intents, target)
		}
		intent := intents[0]
		if intent.State != model.IntentPending || intent.AttemptCount > 0 {
			return intent, true
		}
		var attempts int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select attempt_count from event_delivery where id = $1`, *intent.EventID).Scan(&attempts); err != nil {
			t.Fatalf("read event %d: %v", *intent.EventID, err)
		}
		return intent, attempts > 0
	})
	if !failedRead.Load() {
		t.Fatal("the outbox recorded a relay result without reaching the failing controller claim read")
	}
	attempts := testserver.MessageAttempts(t, rig.Database, post)
	if len(attempts) != 1 || attempts[0].Attempt != intent.Attempt {
		t.Fatalf("Search left %+v, want only the delivery attempt named by intent %s", attempts, intent.ID)
	}
	if intent.State != model.IntentPending || intent.SettledAt != nil || attempts[0].State != model.DeliveryStatePending {
		t.Fatalf("after the controller claim read failed, intent state = %q, attempt state = %q, intent settled at %v, want both pending",
			intent.State, attempts[0].State, intent.SettledAt)
	}
	wantSends, intentState, attemptState := 0, model.IntentSent, model.DeliveryStateSent
	if offline {
		wantSends, intentState, attemptState = 1, model.IntentQueued, model.DeliveryStateQueued
	}
	if sends, queued := rig.Listened.SendsOf(body), published(); len(sends) != wantSends || len(queued) != 0 {
		t.Fatalf("while claims were unavailable, listener requests = %v, queued copies = %v, want %d requests and no queued copy", sends, queued, wantSends)
	}

	claimsUnavailable.Store(false)
	settled := testserver.AwaitIntentsSettled(t, rig.Database, post)
	if len(settled) != 1 || settled[0].ID != intent.ID || settled[0].State != intentState {
		t.Fatalf("after the role read recovered, intents = %+v, want original intent %s in state %s", settled, intent.ID, intentState)
	}
	attempts = testserver.MessageAttempts(t, rig.Database, post)
	if len(attempts) != 1 || attempts[0].Attempt != intent.Attempt || attempts[0].State != attemptState || attempts[0].SessionID != session {
		t.Fatalf("after the role read recovered, attempts = %+v, want original attempt in state %s for %s", attempts, attemptState, session)
	}
	if sends := rig.Listened.SendsOf(body); len(sends) != wantSends+1 || sends[len(sends)-1].Session != session {
		t.Fatalf("after the role read recovered, listener requests = %v, want %d with the last to %s", sends, wantSends+1, session)
	}
	queued := published()
	if offline && (len(queued) != 1 || queued[0].Topic != contracts.LegacyAgentSubject(session) || core.Deref(attempts[0].EnvelopeID) != queued[0].EventID) {
		t.Fatalf("the original attempt queued %v, want the recorded envelope for %s", queued, session)
	} else if !offline && len(queued) != 0 {
		t.Fatalf("online intake also queued %v", queued)
	}
	if offline {
		var committed int
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from controller_delivery_reservations where session_id = $1 and result = $2`,
			session, envoybustest.DeliveryPermitCommitted).Scan(&committed); err != nil {
			t.Fatal(err)
		}
		if committed != 1 {
			t.Fatalf("the recovered Search delivery left %d committed reservations for %s, want one", committed, session)
		}
	}
}

func newOfflineSearchPublisher(t *testing.T, database *store.Store) *envoybustest.Client {
	t.Helper()
	_, addr := testnats.Start(t)
	client, _ := connectOfflineSearchGate(t, database, addr)
	return client
}

func connectOfflineSearchPublisher(t *testing.T, addr string) *envoybustest.Client {
	t.Helper()
	client, err := envoybustest.ConnectOwningStream([]string{addr}, envoybustest.WithReplicas(1), envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == envoybustest.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func connectOfflineSearchGate(t *testing.T, database *store.Store, addr string) (*envoybustest.Client, *store.ControllerDeliveryGate) {
	t.Helper()
	ctx := testwait.Context(t)
	client := connectOfflineSearchPublisher(t, addr)
	gate := store.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(ctx, nil); err != nil {
		t.Fatal(err)
	}
	sub, err := client.ServeControllerDelivery(t.Context(), func(ctx context.Context, operation string, body []byte) envoybustest.ControllerDeliveryAnswer {
		var value any = struct{}{}
		var err error
		switch operation {
		case envoybustest.ControllerDeliveryStateOperation:
			var request envoybustest.ControllerDeliveryStateRequest
			if err = json.Unmarshal(body, &request); err == nil {
				value, err = gate.State(ctx, request.SessionID)
			}
		case envoybustest.ControllerDeliveryReserveOperation:
			var request envoybustest.ControllerDeliveryReserveRequest
			if err = json.Unmarshal(body, &request); err == nil {
				err = gate.Reserve(ctx, request.SessionID, request.Epoch, request.Permit)
			}
		case envoybustest.ControllerDeliveryFinishOperation:
			var request envoybustest.ControllerDeliveryFinishRequest
			if err = json.Unmarshal(body, &request); err == nil {
				err = gate.FinishReservation(ctx, request.Permit, request.Result)
			}
		default:
			err = fmt.Errorf("unexpected Search delivery operation %q", operation)
		}
		if err != nil {
			answer := envoybustest.ControllerDeliveryAnswer{Error: err.Error()}
			if errors.Is(err, store.ErrControllerDeliveryMember) {
				answer.Code = "ineligible"
			}
			return answer
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return envoybustest.ControllerDeliveryAnswer{Error: err.Error()}
		}
		return envoybustest.ControllerDeliveryAnswer{Value: encoded}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return client, gate
}

func storedOfflineSearchCopies(t *testing.T, client *envoybustest.Client, recipient string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	subject := contracts.LegacyAgentSubject(recipient)
	var copies []contracts.Envelope
	for next := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read Search delivery to %s after sequence %d: %v", recipient, next, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode Search copy at sequence %d: %v", stored.Sequence, err)
		}
		header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
		if err != nil {
			t.Fatalf("decode Search copy headers at sequence %d: %v", stored.Sequence, err)
		}
		if item.Source != "dispatch" || item.DispatchDeliveryClass() != contracts.ControllerDeliverySearch || header.Get(envoybustest.ControllerDeliveryEpochHeader) == "" {
			t.Fatalf("Search delivery to %s at sequence %d has source %q, class %q and epoch %q",
				recipient, stored.Sequence, item.Source, item.DispatchDeliveryClass(), header.Get(envoybustest.ControllerDeliveryEpochHeader))
		}
		copies = append(copies, item)
		next = stored.Sequence + 1
	}
}

func TestSearchIntakeRequiresAReasonCapablePublisher(t *testing.T) {
	const session = "s-intake-reader"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Title: "Intake session", Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "READ", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	const publisher = "dispatch-outbox"
	const capable = "search-intake-v1:test/1"
	const legacy = "test/1"
	take := func(name, token string) *duty.Hold {
		t.Helper()
		hold, err := duty.TryHold(t.Context(), rig.Database.Pool, name, uuid.New(), duty.HoldOptions{
			TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second, Token: token,
		})
		if err != nil {
			t.Fatal(err)
		}
		if hold != nil {
			testcleanup.Add(t, func() { _ = hold.Release(context.Background()) })
		}
		return hold
	}
	issue := "/api/v1/issues/" + rig.Issue
	search := func(body string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
			map[string]string{"session": session, "body": body}, "alice")
	}
	old := take(publisher, legacy)
	if old == nil {
		t.Fatal("an older publisher did not take the hold before any search intents")
	}
	if !t.Run("old reader blocks the new writer", func(t *testing.T) {
		const rejected = "Automatic search while the earlier reader holds the lease"
		if response := search(rejected); response.Code != http.StatusServiceUnavailable {
			t.Fatalf("a search intent went to a legacy reader: HTTP %d %s", response.Code, response.Body.String())
		}
		var stored int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, rejected).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("blocked search left %d messages, want zero: %v", stored, err)
		}
	}) {
		return
	}
	const direct = "Addressed message while the earlier reader owns delivery"
	directResponse := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, issue+"/messages",
		map[string]string{"body": direct, "target": "session:" + session, "delivery": "aside"}, "alice")
	directID := rig.CreatedMessage(t, direct, directResponse)
	if err := old.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	startRelay := func(t *testing.T) func() {
		t.Helper()
		var stop func()
		testserver.RunRelayBesideUntil(t, rig.Served, &apitest.RecordingOutboxPublisher{}, func(f func()) { stop = sync.OnceFunc(f) })
		testcleanup.Add(t, stop)
		awaitSearchIntakeReader(t, rig)
		return stop
	}
	if !t.Run("new reader sends ordinary traffic with no tagged intents", func(t *testing.T) {
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(1397313108, 0)`); err != nil {
			t.Fatal(err)
		}
		stop := startRelay(t)
		defer stop()
		if other := take("another-duty", legacy); other == nil {
			t.Fatal("the search-intake gate blocked an unrelated lease")
		}
		const during = "A direct message written while the search-intake gate is held"
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, issue+"/messages",
			map[string]string{"body": during, "target": "session:" + session, "delivery": "aside"}, "alice")
		testserver.AwaitIntentsSettled(t, rig.Database, rig.CreatedMessage(t, during, response))
		if sends := rig.Listened.SendsOf(during); len(sends) != 1 || sends[0].Session != session {
			t.Fatalf("the ordinary message reached %v while the gate was held, want one send to %s", sends, session)
		}
		testserver.AwaitIntentsSettled(t, rig.Database, directID)
		if sends := rig.Listened.SendsOf(direct); len(sends) != 1 || sends[0].Session != session {
			t.Fatalf("the ordinary message reached %v, want one send to %s", sends, session)
		}
	}) {
		return
	}
	current := take(publisher, capable)
	if current == nil {
		t.Fatal("the reason-capable reader did not take the publisher hold")
	}
	const auto = "Automatic search while the updated reader owns delivery"
	autoID := rig.CreatedMessage(t, auto, search(auto))
	intents := testserver.IntentsOf(t, rig.Database, autoID)
	if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentPending {
		t.Fatalf("search committed %+v, want one pending search intake intent", intents)
	}
	if err := current.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !t.Run("old reader cannot take over while a tagged intent is pending", func(t *testing.T) {
		old, err := duty.TryHold(t.Context(), rig.Database.Pool, publisher, uuid.New(), duty.HoldOptions{
			TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second, Token: legacy,
		})
		if old != nil {
			_ = old.Release(t.Context())
			t.Fatal("an older publisher took the hold with a search intent pending")
		}
		var rejected *pgconn.PgError
		if !errors.As(err, &rejected) || rejected.ConstraintName != "search_intake_older_reader" {
			t.Fatalf("older reader takeover returned %v, want the search-intake fence refusal", err)
		}
	}) {
		return
	}
	if !t.Run("new reader drains the tagged intent", func(t *testing.T) {
		stop := startRelay(t)
		defer stop()
		testserver.AwaitIntentsSettled(t, rig.Database, autoID)
		if sends := rig.Listened.SendsOf(auto); len(sends) != 1 || sends[0].Session != session {
			t.Fatalf("the automatic message reached %v, want one send to %s", sends, session)
		}
	}) {
		return
	}
	t.Run("old reader can take over again after the tagged queue drains", func(t *testing.T) {
		if old := take(publisher, legacy); old == nil {
			t.Fatal("an older reader could not take the hold after the search intent settled")
		}
	})
}

func TestSearchIntakeCountsLeaseRefusalsAndReusesTheRequestKey(t *testing.T) {
	const session = "s-intake-renewal-gap"
	const body = "Search offer during an expired outbox hold"
	const key = "offer-during-outbox-renewal-gap"
	const token = "search-intake-v1:test-gap"
	registry := metrics.New()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			testserver.AnswerListRefilling(w, "7")
			return
		}
		http.NotFound(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewIntentRig(t, "GAP", &apitest.ReadAsBeforeListener{Url: listener.URL}, nil, testserver.TestServerOptions{
		Metrics:           registry,
		IssuesTestOptions: apitest.IssuesTestOptions{NewIssueSession: session},
	})
	pool := rig.Database.Pool
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
		insert into duty_holds (name, holder, token, expires_at)
		values ('dispatch-outbox', $1, $2, clock_timestamp() + interval '1 hour')`, uuid.New(), token); err != nil {
		t.Fatal(err)
	}
	setExpiry := func(seconds float64) {
		t.Helper()
		tag, err := pool.Exec(ctx, `
			update duty_holds set expires_at = clock_timestamp() + make_interval(secs => $1)
			where name = 'dispatch-outbox' and token = $2`, seconds, token)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set expiry on the same compatible hold: %v, %v", tag, err)
		}
	}
	scrape := func() string {
		out := httptest.NewRecorder()
		registry.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.SplitSeq(out.Body.String(), "\n") {
			if strings.HasPrefix(line, "envoy_dispatch_search_intake_relay_refusals_total ") {
				return line
			}
		}
		return "(metric absent)"
	}
	requireCount := func(phase, got string, count int) {
		t.Helper()
		want := fmt.Sprintf("envoy_dispatch_search_intake_relay_refusals_total %d", count)
		if got != want {
			t.Errorf("%s: scraped %s, want %s", phase, got, want)
		}
	}
	requireWrites := func(want int) {
		t.Helper()
		var messages, events, intents int
		err := pool.QueryRow(ctx, `
			select (select count(*) from comments where issue_key = $1 and body = $2),
			       (select count(*) from events e join comments c on c.id::text = e.payload->>'id'
			         where e.issue_key = $1 and e.type = 'comment.created' and c.body = $2),
			       (select count(*) from delivery_intents where reason = 'search-intake')`,
			rig.Issue, body).Scan(&messages, &events, &intents)
		if err != nil || messages != want || events != want || intents != want {
			t.Fatalf("stored %d messages, %d creation events and %d search intents, want %d each: %v",
				messages, events, intents, want, err)
		}
	}
	path := searchIntakePath(rig.Issue)
	post := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path,
			map[string]string{"session": session, "body": body}, "alice", key)
	}

	before := scrape()
	setExpiry(-1)
	refused := post()
	if refused.Code != http.StatusServiceUnavailable {
		t.Fatalf("expired compatible hold: HTTP %d %s, want 503", refused.Code, refused.Body)
	}
	requireWrites(0)
	requireCount("before the gap", before, 0)
	requireCount("after the expired hold refused the write", scrape(), 1)
	if code, message := testserver.RefusalOf(t, refused); code != "ENVOY_UNAVAILABLE" ||
		message != "the search intake relay is not ready; retry the message" {
		t.Errorf("expired compatible hold: got %s %q, want the Search intake refusal", code, message)
	}

	refilling := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	if code, _ := testserver.RefusalOf(t, refilling); refilling.Code != http.StatusServiceUnavailable ||
		code != "ENVOY_REFILLING" || refilling.Header().Get("Retry-After") != "7" {
		t.Fatalf("listener refill: HTTP %d %s, want 503 ENVOY_REFILLING with Retry-After: 7",
			refilling.Code, refilling.Body)
	}
	requireCount("after the listener's 503", scrape(), 1)

	setExpiry(3600)
	moved := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
		map[string]string{"session": "s-replaced", "body": body}, "alice")
	if moved.Code != http.StatusConflict {
		t.Fatalf("replaced destination: HTTP %d %s, want 409", moved.Code, moved.Body)
	}
	requireWrites(0)
	requireCount("after the destination refusal", scrape(), 1)

	created := post()
	id := rig.CreatedMessage(t, body, created)
	if apitest.Replayed(created) {
		t.Fatal("the first successful write was marked as a replay")
	}
	repeat := post()
	if again := rig.CreatedMessage(t, body, repeat); again != id || !apitest.Replayed(repeat) {
		t.Fatalf("repeat returned %s, replay=%t, want %s and a replay", again, apitest.Replayed(repeat), id)
	}
	requireWrites(1)
	requireCount("after success and replay", scrape(), 1)
}

func TestSearchIntakeDoesNotActOnAnOfferForAReplacedSession(t *testing.T) {
	const prior = "s-before-intake-change"
	const current = "s-after-intake-change"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		prior:   {Capabilities: []string{"aside"}},
		current: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "STALE", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   prior,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	const settings = "/api/v1/settings/new-issue"
	old := apitest.DecodeBody[core.NewIssueSettings](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, settings, nil, "alice"))
	if old.Session != prior {
		t.Fatalf("search originally offered %q, want %q", old.Session, prior)
	}
	put := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/settings/new-issue",
		map[string]string{"label": "", "session": current}, "alice")
	if put.Code != http.StatusOK {
		t.Fatalf("replace the intake setting: %d %s", put.Code, put.Body.String())
	}
	issue := "/api/v1/issues/" + rig.Issue
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	const stale = "A search offer whose recipient changed"
	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"body": stale, "session": old.Session}, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "PRECONDITION_FAILED" {
		t.Fatalf("stale search offer: got %d %s, want 409 PRECONDITION_FAILED", refused.Code, refused.Body.String())
	}
	var stored int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, stale).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stale search left %d messages, want zero: %v", stored, err)
	}
	const direct = "A person still chooses the previous recipient"
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, issue+"/messages",
		map[string]string{"body": direct, "target": "session:" + prior, "delivery": "aside"}, "alice")
	testserver.AwaitIntentsSettled(t, rig.Database, rig.CreatedMessage(t, direct, response))
	if sends := rig.Listened.SendsOf(direct); len(sends) != 1 || sends[0].Session != prior {
		t.Fatalf("real addressed message reached %v, want one send to %s", sends, prior)
	}
}

func TestSearchIntakeChecksSettingsAfterWaitingToInsert(t *testing.T) {
	const prior = "s-before-search-insert"
	const current = "s-after-search-insert"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		prior:   {Capabilities: []string{"aside"}},
		current: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "RACE", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   prior,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	const settings = "/api/v2/settings/new-issue"
	search := func(body, session string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, searchIntakePath(rig.Issue), map[string]string{"body": body, "session": session}, "alice")
	}
	const stale = "Search offer waits at the message insert"
	request := search(stale, prior)
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `lock table messages in share mode`); err != nil {
		t.Fatal(err)
	}
	var holder int
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		defer close(answered)
		w := httptest.NewRecorder()
		rig.Handler.ServeHTTP(w, request)
		answered <- w
	}()
	testwait.UntilBeforeAnswer(t, "the real message insert to wait on the share lock", "the intake response", answered, func() (error, bool) {
		var blocked bool
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select exists (
				select from pg_stat_activity
				where datname = current_database() and $1::int = any(pg_blocking_pids(pid))
				  and query like '%insert into messages%'
			)
		`, holder).Scan(&blocked)
		return err, err == nil && blocked
	})
	if put := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, settings, map[string]string{"label": "", "session": current}, "alice"); put.Code != http.StatusOK {
		t.Fatalf("replace the settings while the message insert waits: %d %s", put.Code, put.Body)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused := testwait.Receive(t, "the intake response", answered)
	const fresh = "Search offer for the newly configured destination"
	w := httptest.NewRecorder()
	rig.Handler.ServeHTTP(w, search(fresh, current))
	intents := testserver.AwaitIntentsSettled(t, rig.Database, rig.CreatedMessage(t, fresh, w))
	if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentSent {
		t.Fatalf("fresh search wrote %+v; want one sent search intake intent", intents)
	}
	if sends := rig.Listened.SendsOf(fresh); len(sends) != 1 || sends[0].Session != current {
		t.Fatalf("fresh search reached %v; want one send to %s", sends, current)
	}
	if refused.Code == http.StatusCreated {
		testserver.AwaitIntentsSettled(t, rig.Database, rig.CreatedMessage(t, stale, refused))
	}
	var stored int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, stale).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "PRECONDITION_FAILED" || stored != 0 || len(rig.Listened.SendsOf(stale)) != 0 {
		t.Fatalf("stale search: HTTP %d, stored messages = %d, listener sends = %v; want 409 PRECONDITION_FAILED, no row or send", refused.Code, stored, rig.Listened.SendsOf(stale))
	}
}

func TestSearchIntakeDowngradePreservesSettledHistory(t *testing.T) {
	const session = "s-intake-downgrade"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Capabilities: []string{"aside"}},
	}, nil)
	var controller atomic.Bool
	rig := testserver.NewIntentRig(t, "DOWN", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) {
				if controller.Load() {
					return map[string]struct{}{session: {}}, nil
				}
				return nil, nil
			},
		},
	})
	migrate := func(direction string) error {
		t.Helper()
		data, err := fs.ReadFile(store.Migrations(), "migrations/20261229081150_search_intake_delivery."+direction+".sql")
		if err != nil {
			t.Fatal(err)
		}
		return storetest.RunScript(t.Context(), rig.Database.Pool, string(data))
	}
	for _, direction := range []string{"down", "up"} {
		if err := migrate(direction); err != nil {
			t.Fatalf("%s migration on an empty history: %v", direction, err)
		}
	}
	publisher := &apitest.RecordingOutboxPublisher{}
	var stop func()
	testserver.RunRelayBesideUntil(t, rig.Served, publisher, func(f func()) { stop = sync.OnceFunc(f) })
	defer stop()
	awaitSearchIntakeReader(t, rig)
	send := func(body, state string) string {
		t.Helper()
		w := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
			map[string]string{"session": session, "body": body}, "alice")
		id := rig.CreatedMessage(t, body, w)
		intents := testserver.AwaitIntentsSettled(t, rig.Database, id)
		if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != state {
			t.Fatalf("%s wrote %+v, want one tagged intent settled %s", body, intents, state)
		}
		return id
	}
	sent := send("Ordinary search at the upgraded schema", model.IntentSent)
	controller.Store(true)
	refused := send("Controller search at the upgraded schema", model.IntentRefused)
	stop()
	history := func() string {
		t.Helper()
		var rows string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select jsonb_agg(to_jsonb(i) order by i.id)::text
			from delivery_intents i where i.post_id in ($1, $2)
		`, sent, refused).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := history()
	insert := func(reason string) error {
		_, err := rig.Database.Pool.Exec(t.Context(), `
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
			values ('message', gen_random_uuid(), 'session:ordinary', 1, 'ordinary', $1, 'aside', 'rollback-control')
		`, reason)
		return err
	}
	for _, direction := range []string{"down", "up"} {
		if err := migrate(direction); err != nil {
			t.Fatalf("%s migration after sent and refused search intents settled: %v", direction, err)
		}
		if got := history(); got != before {
			t.Fatalf("%s migration changed settled history: before %s, after %s", direction, before, got)
		}
		if direction == "down" {
			var rejected *pgconn.PgError
			if err := insert(model.IntentReasonSearchIntake); !errors.As(err, &rejected) || rejected.ConstraintName != "delivery_intents_reason_check" {
				t.Fatalf("new tagged work after rollback: %v, want the old reason check", err)
			}
			if err := insert(model.IntentReasonDirect); err != nil {
				t.Fatalf("ordinary work after rollback: %v", err)
			}
		}
	}
}

func TestSearchIntakeUsesTheVersionTwoRoute(t *testing.T) {
	const session = "s-intake-v2"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "V2IN", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	for _, tc := range []struct {
		version string
		want    int
	}{
		{"v2", http.StatusCreated},
		{"v1", http.StatusNotFound},
	} {
		input := map[string]string{"session": session, "body": "Search intake on " + tc.version}
		path := "/api/" + tc.version + "/issues/" + rig.Issue + "/search-intake"
		w := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, input, "alice")
		if w.Code != tc.want {
			t.Errorf("%s answered %d, want %d", path, w.Code, tc.want)
		}
		if w.Code == http.StatusCreated {
			post := rig.CreatedMessage(t, input["body"], w)
			intents := testserver.AwaitIntentsSettled(t, rig.Database, post)
			if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentSent {
				t.Fatalf("%s wrote %+v, want one sent search-intake intent", path, intents)
			}
			if sends := rig.Listened.SendsOf(input["body"]); len(sends) != 1 || sends[0].Session != session {
				t.Fatalf("%s sent %v, want one listener send to %s", path, sends, session)
			}
		}
	}
}

func TestSearchIntakeRecoversItsCommittedMessageUnderTheSameKey(t *testing.T) {
	const session = "s-intake-replay"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "RECV", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	path := searchIntakePath(rig.Issue)
	const body, key = "Search write whose HTTP answer was lost", "search-answer-lost"
	input := map[string]string{"session": session, "body": body}
	post := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, input, "alice", key)
	}
	id := rig.CreatedMessage(t, body, post())
	intents := testserver.AwaitIntentsSettled(t, rig.Database, id)
	if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentSent {
		t.Fatalf("initial write left %+v, want one sent search-intake intent", intents)
	}
	apitest.LoseAnswer(t, rig.Database, key)
	put := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/settings/new-issue",
		map[string]string{"label": "", "session": "s-different-after-commit"}, "alice")
	if put.Code != http.StatusOK {
		t.Fatalf("replace settings after commit: %d %s", put.Code, put.Body)
	}
	repeat := post()
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("same-key write after the response was lost: %d %s, want 201 replay", repeat.Code, repeat.Body)
	}
	message := apitest.DecodeBody[model.Message](t, repeat)
	if message.ID != id || len(message.Deliveries) != 1 || message.Deliveries[0].State != model.DeliveryStateSent {
		t.Fatalf("replay answered %+v, want message %s with one sent delivery", message, id)
	}
	var count int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, body).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if sends := rig.Listened.SendsOf(body); count != 1 || len(sends) != 1 || sends[0].Session != session {
		t.Fatalf("replay left %d messages and listener sends %v, want one message sent once to %s", count, sends, session)
	}
}
