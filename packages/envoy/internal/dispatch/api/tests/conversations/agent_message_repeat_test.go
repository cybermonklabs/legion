//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const agentMessagePattern = "/api/v1/agents/{session_id}/messages"

func commitKeyedMessage(t *testing.T, database *store.Store, key, body, delivery string, leasedAgo time.Duration, status *int) string {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	author, err := json.Marshal(alice)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, moved) values ('s1', $1, $2, true)
		returning id::text
	`, author, body).Scan(&id); err != nil {
		t.Fatalf("commit the message: %v", err)
	}
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: key, Pattern: agentMessagePattern,
		Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": body, "delivery": delivery}, map[string]string{"session_id": "s1"}),
		LeasedAgo: leasedAgo, Status: status,
		Recovery: core.MessageRecoveryForTest{MessageID: id, Delivery: delivery},
	})
	return id
}

func strandAttempt(t *testing.T, database *store.Store, messageID, delivery, sessionID string, claimedAgo time.Duration) {
	t.Helper()
	apitest.SeedExec(t, database, "the mention of the session by "+messageID, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', $2, 's1')
	`, messageID, delivery)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by, queues_unknown_session)
		values ($1, 'session:s1', 1, $2, nullif($3, ''), 'pending', now() - make_interval(secs => $4),
		        now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second', '{"kind":"user","id":"alice"}', true)
	`, messageID, delivery, sessionID, claimedAgo.Seconds()); err != nil {
		t.Fatalf("strand the attempt of %s: %v", messageID, err)
	}
}

// INFRA-258. A single-session send without an Idempotency-Key is sent, as any write without one
// is: it is only not replayed.
func TestASingleSessionSendWithoutAKeyIsSent(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	keyless := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/s1/messages", map[string]any{
		"body": "Status?", "delivery": "btw",
	}, "alice")
	if keyless.Code != http.StatusCreated || apitest.Replayed(keyless) {
		t.Fatalf("a keyless send: status=%d body=%s, want 201", keyless.Code, keyless.Body.String())
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want the keyless send's one", got)
	}
}

func holdFirstAgentDelivery(t *testing.T) (*httptest.Server, *apitest.BroadcastListener, <-chan struct{}, func()) {
	t.Helper()
	sending := make(chan struct{})
	release, releaseSend := apitest.HeldUntilReleased(t)
	var held atomic.Bool
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && held.CompareAndSwap(false, true) {
			close(sending)
			<-release
		}
		return false
	})
	return listener, sends, sending, releaseSend
}

func TestAgentConversationExposesSendCorrelationOnlyToItsAuthorBeforePostReturns(t *testing.T) {
	t.Parallel()
	listener, _, sending, releaseSend := holdFirstAgentDelivery(t)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	const v1Path = "/api/v1/agents/s1/messages"
	const v2Path = "/api/v2/agents/s1/messages"
	input := map[string]any{"body": "Same words", "delivery": "aside"}
	posted := make(chan *httptest.ResponseRecorder, 1)
	go func() { posted <- apitest.PostAgentMessageKeyed(t, handler, "s1", input, "ALiCe", "press-1") }()
	testwait.Receive(t, "the first delivery to reach the listener", sending)

	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		select c.id::text from comments c join comment_send_request_keys k on k.comment_id = c.id
		where c.direct_session_id = 's1' and k.send_request_key = 'press-1'
	`).Scan(&id); err != nil {
		t.Fatalf("read the committed send: %v", err)
	}
	facts.ExecItems(t, database.Pool, `update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, id)

	read := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		res := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if res.Code != http.StatusOK {
			t.Fatalf("%s's conversation at %s: status=%d body=%s", login, path, res.Code, res.Body.String())
		}
		return res
	}
	alice := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, read(v1Path, "alice"))
	if len(alice) != 1 || alice[0].Message.ID != id ||
		alice[0].Message.SendRequestKey == nil || *alice[0].Message.SendRequestKey != "press-1" {
		t.Fatalf("the author's v1 read before POST answers: %#v, want one correlated message", alice)
	}
	bob := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, read(v1Path, "bob"))
	if len(bob) != 1 || bob[0].Message.ID != id || bob[0].Message.SendRequestKey != nil {
		t.Fatalf("another person's v1 read: %#v, want message %s without a key", bob, id)
	}
	aliceV2 := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, read(v2Path, "alice"))
	if len(aliceV2.Items) != 1 || aliceV2.Items[0].ID != id ||
		aliceV2.Items[0].SendRequestKey == nil || *aliceV2.Items[0].SendRequestKey != "press-1" {
		t.Fatalf("the author's v2 read before POST answers: %#v, want one correlated message", aliceV2)
	}
	bobV2 := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, read(v2Path, "bob"))
	if len(bobV2.Items) != 1 || bobV2.Items[0].ID != id || bobV2.Items[0].SendRequestKey != nil {
		t.Fatalf("another person's v2 read: %#v, want message %s without a key", bobV2, id)
	}

	releaseSend()
	first := testwait.Receive(t, "the first send's answer", posted)
	if first.Code != http.StatusCreated || strings.Contains(first.Body.String(), "send_request_key") ||
		apitest.DecodeBody[model.Message](t, first).ID != id {
		t.Fatalf("first send: status=%d body=%s, want message %s without a key", first.Code, first.Body.String(), id)
	}
	second := apitest.PostAgentMessageKeyed(t, handler, "s1", input, "alice", "press-2")
	if second.Code != http.StatusCreated {
		t.Fatalf("second send: status=%d body=%s", second.Code, second.Body.String())
	}
	id2 := apitest.DecodeBody[model.Message](t, second).ID
	if id2 == id {
		t.Fatalf("the second send reused the first message's id %s", id)
	}
	want := map[string]string{id: "press-1", id2: "press-2"}
	alice = apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, read(v1Path, "alice"))
	if len(alice) != len(want) {
		t.Fatalf("the author's read after both sends: %#v, want two messages", alice)
	}
	for _, row := range alice {
		if key := row.Message.SendRequestKey; key == nil || *key != want[row.Message.ID] {
			t.Fatalf("message %s has correlation %v, want %q", row.Message.ID, key, want[row.Message.ID])
		}
	}
}

// A repeat of one send - a double press, a retry after a 5xx or a timeout - is answered the
// message the first request made, with its deliveries, and the session is handed it once.
func TestARepeatedKeyAnswersTheMessageItMadeAndDeliversOnce(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{
			"body": "Where is the dashboard?", "delivery": "aside",
		}, "alice", "press-1")
	}

	first := send()
	if first.Code != http.StatusCreated {
		t.Fatalf("first send: status=%d body=%s", first.Code, first.Body.String())
	}
	original := apitest.DecodeBody[model.Message](t, first)
	if len(original.Deliveries) != 1 || original.Deliveries[0].State != "sent" {
		t.Fatalf("first send's deliveries = %#v, want one sent attempt", original.Deliveries)
	}

	repeat := send()
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("repeat: status=%d replayed=%v body=%s, want the original message replayed", repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
	}
	again := apitest.DecodeBody[model.Message](t, repeat)
	if again.ID != original.ID || again.Body != original.Body {
		t.Fatalf("the repeat answered %#v, want the original %s", again, original.ID)
	}
	if len(again.Deliveries) != 1 || again.Deliveries[0].Attempt != 1 || again.Deliveries[0].State != "sent" {
		t.Fatalf("the repeat's deliveries = %#v, want the original's one sent attempt", again.Deliveries)
	}
	if messages := apitest.CountMessages(t, database); messages != 1 {
		t.Fatalf("the database holds %d messages, want the one send", messages)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}
}

// A deploy's signal cancels Dispatch's Lifetime before http.Server.Shutdown drains the requests in
// flight, and Shutdown waits for each of them. A send the listener is still answering at that
// signal therefore finishes inside the drain: its attempt settles sent, and the page's retry under
// its key is answered with that message and hands the session nothing more.
func TestASendInFlightAtShutdownStillSettles(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	release := make(chan struct{})
	cut := make(chan struct{})
	beside, besideCut := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/beside" {
			close(beside)
			<-r.Context().Done()
			close(besideCut)
			return true
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" || !holding.CompareAndSwap(false, true) {
			return false
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the held send: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		close(held)
		select {
		case <-release:
			return false
		case <-r.Context().Done():
			close(cut)
			return true
		}
	})
	lifetime, shutDown := context.WithCancel(t.Context())
	defer shutDown()
	var handler http.Handler
	var database *store.Store
	pprof.Do(t.Context(), pprof.Labels("dispatch_test_listener", listener.URL), func(context.Context) {
		handler, database, _ = testserver.NewTestServer(t, testserver.TestServerOptions{
			EnvoyURL: listener.URL, Lifetime: lifetime, Clock: clocktest.Held(), Relay: true,
		})
	})
	const body = "Ship it once the checks are green."
	send := func() *httptest.ResponseRecorder {
		return apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": body, "delivery": "steer"}, "alice", "press-1")
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send() }()
	testwait.Receive(t, "the send to reach the listener", held)
	cutWithTheLifetime, err := http.NewRequestWithContext(lifetime, http.MethodGet, listener.URL+"/beside", nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		response, err := listener.Client().Do(cutWithTheLifetime)
		if err == nil {
			err = response.Body.Close()
		}
		ended <- err
	}()
	testwait.Receive(t, "the request beside the send to reach the listener", beside)
	shutDown()
	if err := testwait.Receive(t, "the request beside the send to end with the lifetime", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the request beside the send ended with %v, want it cut by the signal", err)
	}
	testwait.Receive(t, "the listener's report that the signal cut the request beside the send", besideCut)
	testwait.Until(t, "the server's relay to wait for the listener's answer of the send in flight at shutdown", func() (string, bool) {
		select {
		case <-cut:
			t.Fatal("the signal cut the send that the listener still held")
		case early := <-answered:
			t.Fatalf("the send answered %d %s at the signal, while the listener still held it", early.Code, early.Body)
		default:
		}
		sending := strings.Join(goroutinetest.Labelled("dispatch_test_listener", listener.URL, "envoy.(*Client).Send("), "\n\n")
		return sending, strings.Contains(sending, " [select") && strings.Contains(sending, "(*persistConn).roundTrip(")
	})
	close(release)
	created := testwait.Receive(t, "the answer of the send in flight at shutdown", answered)

	var messageID string
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text from comments where body = $1`, body,
	).Scan(&messageID); err != nil {
		t.Fatalf("read the send's message: %v", err)
	}
	if attempts := testserver.MessageAttempts(t, database, messageID); len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("the message's attempts = %#v, want its one attempt settled sent inside the drain", attempts)
	}
	if created.Code != http.StatusCreated {
		t.Fatalf("the send in flight at shutdown: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	if message := apitest.DecodeBody[model.Message](t, created); len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("the send's deliveries = %#v, want its one sent attempt", message.Deliveries)
	}

	retry := send()
	if retry.Code != http.StatusCreated || !apitest.Replayed(retry) {
		t.Fatalf("the retry under the key: status=%d body=%s, want the message replayed", retry.Code, retry.Body.String())
	}
	again := apitest.DecodeBody[model.Message](t, retry)
	if again.ID != messageID || len(again.Deliveries) != 1 || again.Deliveries[0].Attempt != 1 ||
		again.Deliveries[0].State != "sent" {
		t.Fatalf("the retry answered %#v, want message %s with its one sent attempt", again, messageID)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want the one send and no second", got)
	}
	if attempts := testserver.MessageAttempts(t, database, messageID); len(attempts) != 1 {
		t.Fatalf("the message's attempts = %#v, want the one", attempts)
	}
}

// A retry racing its original, sixteen times over, all held at the key's insert until the last of
// them has arrived there: one makes the message and every other is told the first is in flight or,
// once it has answered, given its answer. The session is handed the message once.
//
// The server holds a key's lease past the run (requestKeyLease = pastTheRun), so the first
// request's lease is still live when every other request reads the key however long the machine
// takes between the two, and only the key's own state decides each answer: under the minute
// production leases a key for (contracts.IdempotencyLease), a loaded machine could let it lapse and
// a second request take the key over and make a second message. The lease's renewal
// (RenewRequestKeyLease) ticks on the server's clock, which is held here, so it never runs. The
// held clock also keeps the listener client's window on the one send open however late the
// stand-in's answer is read: the stand-in answers every call at once and nothing in the send tries
// again, so no step of the run waits on a timer of the server's.
func TestConcurrentSendsUnderOneKeyMakeOneMessage(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(), Relay: true})
	(*api.ServerRequestKeyLeaseForTest(served)) = apitest.PastTheRun
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table request_keys in share mode`); err != nil {
		t.Fatalf("lock the key table: %v", err)
	}

	const senders = 16
	responses := make(chan *httptest.ResponseRecorder, senders)
	for range senders {
		go func() {
			responses <- apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Status?", "delivery": "btw"}, "alice", "race")
		}()
	}
	apitest.WaitForDatabaseLocks(t, holder, senders-1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the key table: %v", err)
	}

	fresh := 0
	ids := map[string]struct{}{}
	for range senders {
		response := testwait.Receive(t, "a concurrent send's answer", responses)
		switch {
		case response.Code == http.StatusCreated:
			if !apitest.Replayed(response) {
				fresh++
			}
			ids[apitest.DecodeBody[model.Message](t, response).ID] = struct{}{}
		case response.Code == http.StatusConflict:
			if code, _ := testserver.RefusalOf(t, response); code != contracts.IdempotencyKeyInFlight {
				t.Errorf("409 %s, want %s", code, contracts.IdempotencyKeyInFlight)
			}
		default:
			t.Errorf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if fresh != 1 || len(ids) != 1 {
		t.Fatalf("%d fresh answers naming %d messages, want one of each", fresh, len(ids))
	}
	if messages := apitest.CountMessages(t, database); messages != 1 {
		t.Fatalf("the database holds %d messages, want one", messages)
	}
	for id := range ids {
		if attempts := testserver.MessageAttempts(t, database, id); len(attempts) != 1 || attempts[0].State != "sent" {
			t.Fatalf("the message's attempts = %#v, want one sent attempt", attempts)
		}
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}
}

// The page gives up on a send - a closed tab, its own deadline - after the message committed,
// while the listener still holds the frame. The delivery runs on past the request, the key keeps
// its answer, and the page's retry under the key is answered the message, sending nothing again.
func TestAClientAbortMidSendStillDeliversOnce(t *testing.T) {
	t.Parallel()
	listener, sends, sending, releaseSend := holdFirstAgentDelivery(t)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())

	input := map[string]any{"body": "Deploy now.", "delivery": "steer"}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v2/agents/s1/messages", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "abort-1")
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}()
	testwait.Receive(t, "the send to reach the listener", sending)
	cancel()
	releaseSend()
	testwait.Receive(t, "the end of the cut-off send", answered)

	var id string
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text from comments where body = 'Deploy now.'`).Scan(&id); err != nil {
		t.Fatalf("find the message: %v", err)
	}
	if attempts := testserver.MessageAttempts(t, database, id); len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("the cut-off send's attempts = %#v, want one attempt settled sent", attempts)
	}

	retry := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/agents/s1/messages", input, "alice", "abort-1")
	if retry.Code != http.StatusCreated || !apitest.Replayed(retry) {
		t.Fatalf("the page's retry: status=%d body=%s, want the message replayed", retry.Code, retry.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, retry); got.ID != id || len(got.Deliveries) != 1 || got.Deliveries[0].State != "sent" {
		t.Fatalf("the retry answered %#v, want message %s with its one sent attempt", got, id)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}
}

// A process that died between a send's commit and its answer leaves the message, the attempt and
// the delivery intent its one transaction committed, and its key in flight holding the message as
// its recovery point. A retry inside the lease is told the first is in flight and sends nothing;
// the first past it answers the message with the attempt the write committed, rather than making
// the message again, and a later repeat answers the same one. The relay is what sends it, here
// driven by the test (relaySeededIntents) on a server with no relay of its own, so that no send
// of its own crosses the retries this row counts (dispatch://INFRA-7343).
//
// The server leases a key for what is left of the run (requestKeyLease = runLeft), so the key,
// leased at the database's now(), is inside its lease when the first retry reads it however late
// in the run that comes, and the lease is over once the test back-dates it by more than that.
func TestARetryOfAMessageCommittedWithoutAnAnswerDeliversIt(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	lease := apitest.RunLeft(t)
	(*api.ServerRequestKeyLeaseForTest(served)) = lease
	id := commitKeyedMessage(t, database, "undelivered", "Still there?", "aside", 0, nil)
	apitest.CommitKeyedDelivery(t, database, id, "aside")
	retry := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Still there?", "delivery": "aside"}, "alice", "undelivered")
	}

	if inFlight := retry(); inFlight.Code != http.StatusConflict {
		t.Fatalf("a retry inside the lease: status=%d body=%s, want 409 %s", inFlight.Code, inFlight.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	if got := sends.Targets(); len(got) != 0 {
		t.Fatalf("a retry inside the lease sent %v, want nothing", got)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - make_interval(secs => $1)`, (lease + time.Second).Seconds()); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	resumed := retry()
	if resumed.Code != http.StatusCreated || !apitest.Replayed(resumed) {
		t.Fatalf("a retry past the lease: status=%d body=%s, want the message replayed", resumed.Code, resumed.Body.String())
	}
	got := apitest.DecodeBody[model.Message](t, resumed)
	if got.ID != id || len(got.Deliveries) != 1 || got.Deliveries[0].Attempt != 1 ||
		got.Deliveries[0].Delivery != "aside" {
		t.Fatalf("the retry answered %#v, want message %s with its attempt 1 as an aside", got, id)
	}
	testserver.RelaySeededIntents(t, served, database, id)
	if settled := testserver.SettledMessageDelivery(t, database, id, 1); settled.State != "sent" || settled.SessionID != "s1" {
		t.Fatalf("the retry's attempt settled %#v, want it sent to s1", settled)
	}
	if keys := apitest.KeysOf(sends); !apitest.EqualStrings(keys, []string{id + ":aside"}) {
		t.Fatalf("listener sends = %v, want the message once, in its own mode", keys)
	}
	if again := apitest.DecodeBody[model.Message](t, retry()); len(again.Deliveries) != 1 {
		t.Fatalf("a second retry's deliveries = %#v, want the one attempt", again.Deliveries)
	}
	if messages := apitest.CountMessages(t, database); messages != 1 {
		t.Fatalf("the database holds %d messages, want the one", messages)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}
}

// A sender that claimed a send's attempt and never came back leaves it pending, though the send
// itself was answered. While its claim is live it may still be sending, and a retry under the key
// leaves it to that sender; once the claim has lapsed the retry resumes the attempt under its own
// number, and so its own delivery key - an attempt stranded before anything was resolved included,
// which takes the message's session.
//
// The database judges a claim on a lease of the row's own that outlasts the row (lapsedStore), so
// the claim, written at the database's now(), is live whenever the first retry reads it however
// late in the run that comes, and it has lapsed once the test back-dates it by more than that
// lease.
func TestARetryOfAStrandedSendResumesItsAttempt(t *testing.T) {
	t.Parallel()
	created := http.StatusCreated
	for name, pinned := range map[string]string{
		"an attempt naming its session":        "s1",
		"an attempt stranded before resolving": "",
	} {
		t.Run(name, func(t *testing.T) {
			listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
			lapsed, lapse := lapsedStore(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: lapsed, EnvoyURL: listener.URL})
			id := commitKeyedMessage(t, database, "stranded", "Status?", "steer", 0, &created)
			strandAttempt(t, database, id, "steer", pinned, 0)
			retry := func() model.Message {
				t.Helper()
				response := apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Status?", "delivery": "steer"}, "alice", "stranded")
				if response.Code != http.StatusCreated || !apitest.Replayed(response) {
					t.Fatalf("retry: status=%d body=%s, want the message replayed", response.Code, response.Body.String())
				}
				return apitest.DecodeBody[model.Message](t, response)
			}

			inFlight := retry()
			if len(inFlight.Deliveries) != 1 || inFlight.Deliveries[0].State != "pending" {
				t.Fatalf("a retry beside a live claim answered %#v, want the one pending attempt", inFlight.Deliveries)
			}
			if got := sends.Targets(); len(got) != 0 {
				t.Fatalf("a retry beside a live claim sent %v, want nothing: its sender may still be sending", got)
			}

			if _, err := database.Pool.Exec(context.Background(),
				`update comment_deliveries set claimed_at = now() - make_interval(secs => $2) where comment_id = $1`,
				id, (lapse + time.Second).Seconds(),
			); err != nil {
				t.Fatalf("lapse the claim: %v", err)
			}
			apitest.WakeTheRelay(t, database)
			resumed := retry()
			if len(resumed.Deliveries) != 1 || resumed.Deliveries[0].Attempt != 1 {
				t.Fatalf("a retry beside a lapsed claim answered %#v, want attempt 1 resumed", resumed.Deliveries)
			}
			if settled := testserver.SettledMessageDelivery(t, database, id, 1); settled.State != "sent" || settled.SessionID != "s1" {
				t.Fatalf("the resumed attempt settled %#v, want it sent to s1", settled)
			}
			if keys := apitest.KeysOf(sends); !apitest.EqualStrings(keys, []string{id + ":steer"}) {
				t.Fatalf("listener sends = %v, want attempt 1 once, under its own key", keys)
			}
		})
	}
}

// A retry of a send that landed is answered from the database before the listener is read, so it
// is answered while the listener is down rather than failed as unreachable. A held send whose
// delivery never started is started even then, and the listener's outage is recorded on its
// attempt, never answered as a server error the page would retry.
func TestARetryIsAnsweredWhileTheListenerIsDown(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	var asked atomic.Int32
	clock := clocktest.New(time.Now())
	calls := &apitest.ListenerCalls{}
	calls.On(clock)
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(w http.ResponseWriter, _ *http.Request) bool {
		if !down.Load() {
			return false
		}
		defer calls.Took()()
		asked.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	input := map[string]any{"body": "Status?", "delivery": "btw"}
	created := apitest.PostAgentMessageKeyed(t, handler, "s1", input, "alice", "before-the-outage")
	if created.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", created.Code, created.Body.String())
	}
	original := apitest.DecodeBody[model.Message](t, created)

	down.Store(true)
	repeat := apitest.PostAgentMessageKeyed(t, handler, "s1", input, "alice", "before-the-outage")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("a repeat while the listener is down: status=%d body=%s, want the message replayed", repeat.Code, repeat.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, repeat); got.ID != original.ID || len(got.Deliveries) != 1 || got.Deliveries[0].State != "sent" {
		t.Fatalf("the repeat answered %#v, want message %s with its one sent attempt", got, original.ID)
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the repeat asked the listener %d times, want none", n)
	}

	id := commitKeyedMessage(t, database, "undelivered", "Still there?", "aside", 2*time.Minute, nil)
	apitest.CommitKeyedDelivery(t, database, id, "aside")
	retry := answerWhileHeld(t, clock, calls, func() *httptest.ResponseRecorder {
		return apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Still there?", "delivery": "aside"}, "alice", "undelivered")
	})
	if retry.Code != http.StatusCreated || !apitest.Replayed(retry) {
		t.Fatalf("a retry of an undelivered send while the listener is down: status=%d body=%s, want the message replayed", retry.Code, retry.Body.String())
	}
	got := apitest.DecodeBody[model.Message](t, retry)
	if got.ID != id || len(got.Deliveries) != 1 {
		t.Fatalf("the retry answered %#v, want message %s with its one attempt", got, id)
	}
	relayOutOfItsRetriesOn(t, database, clock, calls, id)
	if settled := testserver.SettledMessageDeliveryOn(t, database, id, 1, clock, calls); settled.State != "failed" ||
		settled.Error == nil || !strings.HasPrefix(*settled.Error, "envoy listener: ") {
		t.Fatalf("the retry's attempt settled %#v, want it failed on the listener", settled)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want the original's one", got)
	}
}

// A send whose key a repeat took over while it was slow commits nothing: its post and its
// recovery point roll back together, and the repeat that holds the key makes the send instead.
func TestASendThatLostItsKeyCommitsNothing(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: "slow", Pattern: agentMessagePattern,
		Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": "Status?", "delivery": "btw"}, map[string]string{"session_id": "s1"}),
	})
	if _, err := database.Pool.Exec(context.Background(), `update request_keys set attempt = 2`); err != nil {
		t.Fatalf("take the key over: %v", err)
	}
	alice := model.BrowserActor("alice")
	slow := context.WithValue(core.WithRequestViewerForTest(poolguard.WithTransactionTracking(context.Background()), alice), core.RequestKeyClaimKeyForTest{},
		testserver.ReadSeededRequestKeyClaim(t, database, "alice", "slow", 1))
	request := httptest.NewRequestWithContext(slow, http.MethodPost, "/api/v1/agents/s1/messages", nil)
	request.SetPathValue("session_id", "s1")
	response := httptest.NewRecorder()
	api.ServerSendAgentMessageForTest(testserver.DirectServer(deps), response, request, alice,
		conversations.CreateAgentMessageInputForTest{Body: "Status?", Delivery: "btw"})
	if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != apicode.KeyInFlight.V1Name() {
		t.Fatalf("the slow holder's write: status=%d body=%s, want 409 %s", response.Code, response.Body.String(), apicode.KeyInFlight.V1Name())
	}
	if posts := apitest.CountMessages(t, database); posts != 0 {
		t.Fatalf("the database holds %d posts, want none", posts)
	}
	if got := sends.Targets(); len(got) != 0 {
		t.Fatalf("listener sends = %v, want none", got)
	}
	var recovery *string
	if err := database.Pool.QueryRow(context.Background(), `select recovery::text from request_keys`).Scan(&recovery); err != nil || recovery != nil {
		t.Fatalf("the key's recovery point = %v (%v), want none", recovery, err)
	}
}

// A send that committed its message and then failed - a 5xx, a panic - releases its key with its
// recovery point kept, so the next attempt is answered from the message at once, not refused as in
// flight and never made twice. A request that committed nothing has its key deleted instead.
func TestAFailureAfterTheSendCommittedIsAnsweredFromItsMessage(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	id := commitKeyedMessage(t, database, "failed-after-commit", "Status?", "btw", 0, nil)
	apitest.CommitKeyedDelivery(t, database, id, "btw")
	api.ServerReleaseRequestKeyForTest(testserver.DirectServer(deps), context.Background(), testserver.ReadSeededRequestKeyClaim(t, database, "alice", "failed-after-commit", 1))
	if rows := apitest.CountRequestKeys(t, database); rows != 1 {
		t.Fatalf("the release left %d key rows, want the one keeping its recovery point", rows)
	}
	retry := apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Status?", "delivery": "btw"}, "alice", "failed-after-commit")
	if retry.Code != http.StatusCreated || !apitest.Replayed(retry) {
		t.Fatalf("the next attempt: status=%d body=%s, want the message replayed", retry.Code, retry.Body.String())
	}
	if got := apitest.DecodeBody[model.Message](t, retry); got.ID != id || len(got.Deliveries) != 1 {
		t.Fatalf("the next attempt answered %#v, want message %s with its one attempt", got, id)
	}
	if settled := testserver.SettledMessageDelivery(t, database, id, 1); settled.State != "sent" {
		t.Fatalf("the next attempt settled %#v, want message %s sent once", settled, id)
	}
	if messages := apitest.CountMessages(t, database); messages != 1 {
		t.Fatalf("the database holds %d messages, want the one", messages)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}

	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: "failed-before-commit", Pattern: agentMessagePattern,
		Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": "Status?", "delivery": "btw"}, map[string]string{"session_id": "s1"}),
	})
	api.ServerReleaseRequestKeyForTest(testserver.DirectServer(deps), context.Background(), testserver.ReadSeededRequestKeyClaim(t, database, "alice", "failed-before-commit", 1))
	if rows := apitest.CountRequestKeys(t, database); rows != 1 {
		t.Fatalf("after releasing a key that committed nothing there are %d key rows, want only the first", rows)
	}
}
