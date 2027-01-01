//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func bearerRetryDelivery(t *testing.T, handler http.Handler, messageID, delivery, session string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+messageID+"/deliveries", map[string]any{
		"delivery": delivery, "actor": map[string]any{"kind": "session", "id": session},
	})
}

// A person's direct message is taken as the session's own turn at most once, and only by the
// session its attempt went to: the accept records it on the attempt, every read of the thread
// then says so, and one message.accepted event tells the page, owned by the conversation.
func TestAcceptRecordsAPersonsFreshAttemptAsTheSessionsTurnOnce(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")

	accepted := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	attempt := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted)
	if attempt.AcceptedAs == nil || *attempt.AcceptedAs != "user_turn" || attempt.AcceptedAt == nil {
		t.Fatalf("accepted attempt = %+v, want accepted_as user_turn with accepted_at set", attempt)
	}
	if attempt.Attempt != 1 || attempt.SessionID != "s1" || attempt.State != "sent" {
		t.Fatalf("accepted attempt = %+v, want attempt 1 to s1 still sent", attempt)
	}
	if attempt.RequestedBy == nil || attempt.RequestedBy.Kind != "user" || attempt.RequestedBy.ID != "alice" {
		t.Fatalf("accepted attempt's requested_by = %+v, want alice", attempt.RequestedBy)
	}
	if attempt.Body != "Where is the dashboard?" || attempt.Delivery != "aside" {
		t.Fatalf("accepted attempt = %+v, want the stored body sent as an aside", attempt)
	}

	read := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v2/messages/"+root.ID+"?session=s1", nil)
	var thread struct {
		Deliveries []apitest.AcceptedAttempt `json:"deliveries"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &thread); err != nil || len(thread.Deliveries) != 1 {
		t.Fatalf("thread read: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := thread.Deliveries[0]; got.AcceptedAs == nil || *got.AcceptedAs != "user_turn" {
		t.Fatalf("the thread reads attempt 1 as %+v, want it accepted as the session's turn", got)
	}

	events := apitest.AcceptedEvents(t, database, root.ID)
	if len(events) != 1 {
		t.Fatalf("message.accepted events = %v, want one", events)
	}
	want := map[string]any{
		"message_id": root.ID, "attempt": float64(1), "session_id": "s1",
		"accepted_as": "user_turn", "target": "session:s1",
		"actor": map[string]any{"kind": "session", "id": "s1"},
	}
	if fmt.Sprint(events[0]) != fmt.Sprint(want) {
		t.Fatalf("message.accepted = %v, want %v", events[0], want)
	}

	again := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1")
	if again.Code != http.StatusConflict || apitest.ResponseCode(t, again) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("second accept: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	if len(apitest.AcceptedEvents(t, database, root.ID)) != 1 {
		t.Fatal("a refused accept appended a message.accepted event")
	}
}

//nolint:paralleltest // it swaps the default logger (CaptureLog, logtest.SetDefault).
func TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit(t *testing.T) {
	logged := apitest.CaptureLog(t)
	registry := metrics.New()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Metrics: registry, Relay: true})
	const body = "The private body of the test Send"
	var sum float64
	const storedAt = "2026-12-03T04:05:06.123456789Z"
	type timedAccept struct {
		name       string
		apiVersion string
		timing     map[string]any
		recorded   bool
	}
	var cases []timedAccept
	for _, apiVersion := range []string{"v1", "v2"} {
		cases = append(cases,
			timedAccept{"with timing", apiVersion, map[string]any{
				"envoy_stored_at": "2026-12-03T05:05:06.123456789+01:00", "plugin_receipt_to_accept_ms": 12.5,
			}, true},
			timedAccept{"with an invalid elapsed time", apiVersion, map[string]any{
				"envoy_stored_at": storedAt, "plugin_receipt_to_accept_ms": "not a duration",
			}, false},
			timedAccept{"with an invalid store time", apiVersion, map[string]any{
				"envoy_stored_at": map[string]any{"at": storedAt}, "plugin_receipt_to_accept_ms": 12.5,
			}, false},
			timedAccept{"with partial timing", apiVersion, map[string]any{"envoy_stored_at": storedAt}, false},
			timedAccept{"without timing", apiVersion, nil, false},
		)
	}
	for _, row := range cases {
		apiVersion := row.apiVersion
		sendPath := "/api/" + apiVersion + "/agents/s1/messages"
		response := apitest.DispatchRequest(t, handler, http.MethodPost, sendPath, map[string]any{
			"body": body, "delivery": "steer",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("the %s direct Send answered %d, want 201", apiVersion, response.Code)
		}
		root := apitest.DecodeBody[model.Message](t, response)
		if len(root.Deliveries) != 1 || root.Deliveries[0].Attempt != 1 ||
			core.DerefForTest(root.Deliveries[0].EnvelopeID) != "envelope-1" {
			t.Fatalf("the %s Send must return attempt 1 with the listener's envelope ID", apiVersion)
		}

		path := "/api/" + apiVersion + "/messages/" + root.ID + "/deliveries/1/"
		method := http.MethodPost
		state := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}
		maps.Copy(state, row.timing)
		repeatStatus := http.StatusConflict
		if apiVersion == "v2" {
			path += "state"
			method = http.MethodPut
			state["state"] = "accepted"
			repeatStatus = http.StatusOK
		} else {
			path += "accept"
		}
		before := len(apitest.AccessLines(t, logged))
		accepted := apitest.BearerRequest(t, handler, method, path, state)
		if accepted.Code != http.StatusOK {
			t.Fatalf("the %s accept %s answered %d, want 200: %s", apiVersion, row.name, accepted.Code, accepted.Body.String())
		}
		wantStoredAt, wantElapsed := "", ""
		if row.recorded {
			wantStoredAt, wantElapsed = storedAt, "12.5"
		}
		t.Logf("the %s accept %s", apiVersion, row.name)
		apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before),
			"message_id="+root.ID, "envoy_stored_at="+wantStoredAt, "plugin_receipt_to_accept_ms="+wantElapsed)
		delivery := apitest.DecodeBody[conversations.AcceptedDeliveryForTest](t, accepted)
		if delivery.AcceptedAt == nil || delivery.MessageID != root.ID || delivery.Body != body {
			t.Fatalf("the %s accept did not return the Send's id, body and acceptance time", apiVersion)
		}
		sum += delivery.AcceptedAt.Sub(delivery.CreatedAt).Seconds()
		before = len(apitest.AccessLines(t, logged))
		repeat := apitest.BearerRequest(t, handler, method, path, state)
		apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before),
			"message_id=", "envoy_stored_at=", "plugin_receipt_to_accept_ms=")
		if repeat.Code != repeatStatus {
			t.Errorf("the repeated %s accept answered %d, want %d", apiVersion, repeat.Code, repeatStatus)
		} else if apiVersion == "v2" {
			replayed := apitest.DecodeBody[conversations.AcceptedDeliveryForTest](t, repeat)
			if replayed.AcceptedAt == nil || !replayed.AcceptedAt.Equal(*delivery.AcceptedAt) ||
				replayed.MessageID != root.ID || replayed.Body != body ||
				!apitest.DecodeBody[apitest.AcceptedAttempt](t, repeat).AlreadyAccepted {
				t.Errorf("the v2 no-op must return the original accepted attempt and body, and say already_accepted")
			}
		}
	}
	samples := apitest.Scrape(t, registry)
	if !strings.Contains(samples, fmt.Sprintf("\nenvoy_dispatch_delivery_accept_seconds_count %d\n", len(cases))) ||
		!strings.Contains(samples, fmt.Sprintf("\nenvoy_dispatch_delivery_accept_seconds_sum %g\n", sum)) {
		t.Fatalf("the registry must count only fresh accept commits, using the delivery timestamps:\n%s", samples)
	}
}

func TestDirectSendTelemetryOmitsKeyedReplayIDs(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(contracts.DispatchTimingHeader, "1")
		r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchLiveViewMessageSource)
		handler.ServeHTTP(w, r)
	})
	const body = "The private body of the keyed Send"
	input := map[string]any{"body": body, "delivery": "steer"}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/agents/s1/messages"
			key := "telemetry-" + version
			first := apitest.KeyedRequest(t, web, http.MethodPost, path, input, "alice", key)
			again := apitest.KeyedRequest(t, web, http.MethodPost, path, input, "alice", key)
			if first.Code != http.StatusCreated || apitest.Replayed(first) ||
				again.Code != http.StatusCreated || !apitest.Replayed(again) {
				t.Fatalf("first=%d replayed=%t, repeat=%d replayed=%t, want 201 and 201 replayed",
					first.Code, apitest.Replayed(first), again.Code, apitest.Replayed(again))
			}
			original := apitest.DecodeBody[model.Message](t, first)
			replay := apitest.DecodeBody[model.Message](t, again)
			if original.ID == "" || replay.ID != original.ID ||
				len(original.Deliveries) != 1 || len(replay.Deliveries) != 1 ||
				core.DerefForTest(original.Deliveries[0].EnvelopeID) != "envelope-1" ||
				core.DerefForTest(replay.Deliveries[0].EnvelopeID) != "envelope-1" {
				t.Fatal("the repeat must return the original message and listener envelope")
			}
			timingID := first.Header().Get(contracts.DispatchTimingIDHeader)
			if version == "v1" {
				if timingID == "" {
					t.Error("the fresh timed v1 Send must return a request ID")
				}
			} else if timingID != "" {
				t.Error("the v2 Send must not return a browser timing ID")
			}
			if again.Header().Get(contracts.DispatchTimingIDHeader) != "" {
				t.Error("the replay must not return a browser timing ID")
			}
		})
	}
}

// A person's own retry of their direct message is still their turn when their name reaches
// Dispatch cased differently from the first send: an email names one person however it is cased,
// as model.CanonicalLogin compares it, so the accept's check that the requester is the message's author
// compares people the same way.
func TestAcceptTakesTheAuthorsOwnRetryHoweverTheirLoginIsCased(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "Alice")
	if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
		t.Fatalf("alice's retry: status=%d body=%s", retry.Code, retry.Body.String())
	}

	accepted := apitest.AcceptDelivery(t, handler, root.ID, 2, "s1")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s, want 200", accepted.Code, accepted.Body.String())
	}
	if got := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted); got.AcceptedAs == nil || *got.AcceptedAs != "user_turn" || got.Attempt != 2 {
		t.Fatalf("accepted = %#v, want attempt 2 accepted as user_turn", got)
	}
	if len(apitest.AcceptedEvents(t, database, root.ID)) != 1 {
		t.Fatalf("message.accepted events = %d, want 1", len(apitest.AcceptedEvents(t, database, root.ID)))
	}
}

// A person's Send to a session Dispatch finds not live is recorded as failed: no frame of it ever
// left. A frame forged inside the minute naming that attempt must not make it the session's turn,
// or the person, shown "Failed", may already have sent it another way (Deep's first round-2
// construction). The deployment has no publisher, so Dispatch cannot queue the message itself for
// a session the listener holds no record of (message_queue_publish.go), and the attempt fails.
func TestAcceptRefusesASendDispatchCouldNotDeliver(t *testing.T) {
	t.Parallel()
	live := false
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, NoAgentPublisher: true, Relay: true})
	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Restart the deploy.", "delivery": "steer",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "failed" || len(sent) != 0 {
		t.Fatalf("the Send to a session that is not live = %+v with %d sends, want one failed attempt and none sent", message.Deliveries, len(sent))
	}
	live = true

	refused := apitest.AcceptDelivery(t, handler, message.ID, 1, "s1")
	if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ACCEPT_FAILED" {
		t.Fatalf("accept: status=%d body=%s, want 409 ACCEPT_FAILED", refused.Code, refused.Body.String())
	}
	assertNothingAccepted(t, database, message.ID, 1, 0)
}

func assertNothingAccepted(t *testing.T, database *store.Store, messageID string, attempt, before int) {
	t.Helper()
	if got := len(apitest.AcceptedEvents(t, database, messageID)); got != before {
		t.Fatalf("a refused accept left %d message.accepted events, want %d", got, before)
	}
	var accepted int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from message_deliveries
		where message_id = $1 and attempt = $2 and (accepted_at is not null or accepted_as is not null)
	`, messageID, attempt).Scan(&accepted); err != nil {
		t.Fatalf("read the refused attempt: %v", err)
	}
	if accepted != 0 {
		t.Fatal("a refused accept recorded the attempt as accepted")
	}
}

// Only a person's direct message from the Agents page is ever taken as a session's own turn, so
// only one can be accepted as that: a message on an issue, a broadcast's copy, a reply in a
// broadcast's thread, and an attempt for a session the thread's root does not target are each
// refused, although a person asked for each within the minute and it is the latest attempt,
// never accepted. Otherwise a bearer could have the page say one of them reached the
// conversation.
func TestAcceptRefusesAMessageThatIsNotAPersonsDirectMessageToTheSession(t *testing.T) {
	t.Parallel()
	broadcastCopy := func(t *testing.T) (http.Handler, *store.Store, string) {
		t.Helper()
		listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
		handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
		created := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, handler, map[string]any{
			"body": "Status?", "delivery": "steer", "session_ids": []string{"planner"},
		}, "alice"))
		return handler, database, testserver.AwaitBroadcastDeliveries(t, handler, created.ID).Recipients[0].Message.ID
	}
	for _, test := range []struct {
		name    string
		message func(t *testing.T) (http.Handler, *store.Store, string)
		session string
	}{
		{
			name: "a message on an issue",
			message: func(t *testing.T) (http.Handler, *store.Store, string) {
				live := true
				sent := []map[string]any{}
				listener := apitest.SessionListener(t, &live, &sent)
				testcleanup.Add(t, listener.Close)
				handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Not a direct message", "before")
				return handler, database, apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
					"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
				}, "alice").ID
			},
			session: "s1",
		},
		{name: "a broadcast's copy", message: broadcastCopy, session: "planner"},
		{
			name: "a person's reply in a broadcast's thread",
			message: func(t *testing.T) (http.Handler, *store.Store, string) {
				handler, database, copyID := broadcastCopy(t)
				reply := apitest.PostAgentMessage(t, handler, "planner", map[string]any{
					"body": "And the logs?", "delivery": "steer", "in_reply_to": copyID,
				}, "alice")
				if reply.Code != http.StatusCreated {
					t.Fatalf("person's reply in the broadcast's thread: status=%d body=%s", reply.Code, reply.Body.String())
				}
				return handler, database, apitest.DecodeBody[model.Message](t, reply).ID
			},
			session: "planner",
		},
		{
			name: "an attempt for a session the thread's root does not target",
			message: func(t *testing.T) (http.Handler, *store.Store, string) {
				handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
				if _, err := database.Pool.Exec(context.Background(), `
					update message_deliveries set session_id = 's2' where message_id = $1 and attempt = 1
				`, root.ID); err != nil {
					t.Fatalf("re-point the attempt: %v", err)
				}
				return handler, database, root.ID
			},
			session: "s2",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database, messageID := test.message(t)
			if who := apitest.Requester(t, database, messageID, 1); who == nil || who.Kind != "user" {
				t.Fatalf("attempt 1 records requested_by %+v, want the person who sent it", who)
			}
			refused := apitest.AcceptDelivery(t, handler, messageID, 1, test.session)
			if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ACCEPT_NOT_DIRECT" {
				t.Fatalf("accept: status=%d body=%s, want 409 ACCEPT_NOT_DIRECT", refused.Code, refused.Body.String())
			}
			assertNothingAccepted(t, database, messageID, 1, 0)
		})
	}
}

const acceptWaitsForTheMessage = "select 1 from messages where id = $1 for no key update"

func awaitWaitingStatements(t *testing.T, database *store.Store, statement string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d sessions to wait for a lock in %q", want, statement), func() (int, bool) {
		waiting, err := storetest.CountLockWaits(context.Background(), database, statement)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= want
	})
}

// A replayed frame can reach the session twice at once; both reads pass, both accept, and only
// one may inject. The two race on the message's row lock and exactly one wins.
func TestConcurrentAcceptsOfOneAttemptLetExactlyOneWin(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from messages where id = $1 for update`, root.ID); err != nil {
		t.Fatalf("hold the message row: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- apitest.AcceptDelivery(t, handler, root.ID, 1, "s1") }()
	}
	awaitWaitingStatements(t, database, acceptWaitsForTheMessage, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the message row: %v", err)
	}
	outcomes := []string{}
	for range 2 {
		response := apitest.AwaitResponse(t, responses)
		outcomes = append(outcomes, fmt.Sprintf("%d %s", response.Code, apitest.ResponseCode(t, response)))
	}
	sort.Strings(outcomes)
	if want := []string{"200 ", "409 ACCEPT_ALREADY_ACCEPTED"}; strings.Join(outcomes, ",") != strings.Join(want, ",") {
		t.Fatalf("two concurrent accepts answered %v, want %v", outcomes, want)
	}
	if got := len(apitest.AcceptedEvents(t, database, root.ID)); got != 1 {
		t.Fatalf("message.accepted events = %d, want one", got)
	}
}

// The accept, a claim of the message's next attempt and the session's reply to the same attempt
// take the message row and the attempt row in two orders. The accept and the claim take the
// message row and then the attempt row; the reply takes the attempt row and then, through its
// insert's foreign key, the message row FOR KEY SHARE. So the accept and the claim take the message
// row FOR NO KEY UPDATE, which that key share does not wait for: whichever of the two holds the
// message row while the reply holds the attempt, all three land and none deadlocks. The outbox's
// record of a sent message waits for the attempt row too, so the test waits for each call's own
// statement and not for a number of sessions. It names the head of a long statement, since
// pg_stat_activity shows only its first 1,024 bytes.
func TestAcceptAClaimAndAReplyOfOneAttemptAllLand(t *testing.T) {
	t.Parallel()
	const replyWaitsForTheAttempt = "select message_id::text%from message_deliveries where message_id = $1 and attempt = $2 for update"
	waitsForTheAttempt := map[string]string{
		"accept": "%select session_id, delivery, state,%",
		"claim":  "%select attempt, delivery, session_id, urgency,%",
	}
	waitsForTheMessage := map[string]string{
		"accept": acceptWaitsForTheMessage,
		"claim":  "select target from messages where id = $1 for no key update",
	}
	for _, test := range []struct {
		first, second string
		want          map[string]string
	}{
		{first: "accept", second: "claim", want: map[string]string{"accept": "200 ", "claim": "201 ", "reply": "201 "}},
		{first: "claim", second: "accept", want: map[string]string{"accept": "409 ACCEPT_SUPERSEDED", "claim": "201 ", "reply": "201 "}},
	} {
		t.Run("the "+test.first+" holds the message row", func(t *testing.T) {
			handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				update message_deliveries set state = 'pending' where message_id = $1 and attempt = 1
			`, root.ID); err != nil {
				t.Fatalf("hold attempt 1 in its send: %v", err)
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := storetest.LetSitIdle(ctx, holder); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `
				select 1 from message_deliveries where message_id = $1 and attempt = 1 for update
			`, root.ID); err != nil {
				t.Fatalf("hold the attempt row: %v", err)
			}
			type outcome struct {
				call     string
				response *httptest.ResponseRecorder
			}
			outcomes := make(chan outcome, 3)
			calls := map[string]func() *httptest.ResponseRecorder{
				"reply":  func() *httptest.ResponseRecorder { return reply("On it.") },
				"accept": func() *httptest.ResponseRecorder { return apitest.AcceptDelivery(t, handler, root.ID, 1, "s1") },
				"claim":  func() *httptest.ResponseRecorder { return apitest.RetryDelivery(t, handler, root.ID, "steer", "alice") },
			}
			for _, step := range []struct{ call, waitsIn string }{
				{"reply", replyWaitsForTheAttempt},
				{test.first, waitsForTheAttempt[test.first]},
				{test.second, waitsForTheMessage[test.second]},
			} {
				go func() { outcomes <- outcome{call: step.call, response: calls[step.call]()} }()
				awaitWaitingStatements(t, database, step.waitsIn, 1)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the attempt row: %v", err)
			}
			got := map[string]string{}
			for range 3 {
				landed := testwait.Receive(t, fmt.Sprintf("the three calls to return (returned so far %v)", got), outcomes)
				got[landed.call] = fmt.Sprintf("%d %s", landed.response.Code, apitest.ResponseCode(t, landed.response))
				if landed.response.Code >= http.StatusInternalServerError {
					t.Errorf("%s: status=%d body=%s", landed.call, landed.response.Code, landed.response.Body.String())
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(test.want) {
				t.Fatalf("outcomes = %v, want %v", got, test.want)
			}
		})
	}
}

// pi-envoy acknowledges a frame before Dispatch settles the attempt, so its accept can land while
// the send that carried the frame is still out. The accept takes the pending attempt without
// touching what the settle is scoped to, so the settle still records the send and appends its
// receipt, and the accept's own event is appended for real under the conversation's owner.
func TestAcceptDuringTheSendLeavesTheSettleItsReceipt(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	accepts := []apitest.AcceptedAttempt{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode targeted send: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Attempt int `json:"attempt"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode targeted delivery frame: %v", err)
			}
			accepted := apitest.AcceptDelivery(t, handler, frame.Event.Payload.ID, frame.Delivery.Attempt, "s1")
			if accepted.Code != http.StatusOK {
				t.Errorf("accept from inside the send: status=%d body=%s", accepted.Code, accepted.Body.String())
			} else {
				accepts = append(accepts, apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted))
			}
			_, _ = w.Write([]byte(`{"event_id":"target-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var database *store.Store
	handler, database = testserver.NewTargetedMessageHandler(t, listener.URL)

	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Take this as typed.", "delivery": "steer",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if len(accepts) != 1 || accepts[0].State != "pending" {
		t.Fatalf("accepts from inside the send = %+v, want one, taken while the attempt was pending", accepts)
	}
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("the send settled its attempt as %+v, want sent", message.Deliveries)
	}
	settled := testserver.ReadMessageDelivery(t, database, message.ID, 1)
	if settled.State != "sent" || settled.EnvelopeID == nil || *settled.EnvelopeID != "target-envelope" {
		t.Fatalf("attempt 1 after the settle = %+v, want sent with the listener's envelope", settled)
	}
	var acceptedAs *string
	if err := database.Pool.QueryRow(context.Background(), `
		select accepted_as from message_deliveries where message_id = $1 and attempt = 1
	`, message.ID).Scan(&acceptedAs); err != nil {
		t.Fatalf("read attempt 1's acceptance: %v", err)
	}
	if acceptedAs == nil || *acceptedAs != "user_turn" {
		t.Fatalf("attempt 1's accepted_as after the settle = %v, want user_turn", acceptedAs)
	}
	if receipts := apitest.MessageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 1 || receipts[0] != (apitest.DeliveryReceipt{Attempt: 1, State: "sent"}) {
		t.Fatalf("message.delivery receipts = %+v, want the one the settle owes attempt 1", receipts)
	}
	if got := len(apitest.AcceptedEvents(t, database, message.ID)); got != 1 {
		t.Fatalf("message.accepted events = %d, want one", got)
	}
}

// Whether a person asked for an attempt is recorded where the attempt is opened, from the actor
// the send already carries: a direct message, a retry by a person or by a session, a person's
// reply in a direct thread or in an issue thread it inherits its delivery from, a retry in a new
// mode that supersedes a stranded attempt, and a broadcast. A resumed attempt keeps the person
// who first asked for it, whoever resumes it.
func TestEveryPathThatOpensAnAttemptRecordsWhoAskedForIt(t *testing.T) {
	t.Parallel()
	alice := &model.Actor{Kind: "user", ID: "alice"}
	bob := &model.Actor{Kind: "user", ID: "bob"}
	session := &model.Actor{Kind: "session", ID: "s2"}
	assertRequester := func(t *testing.T, database *store.Store, messageID string, attempt int, want *model.Actor) {
		t.Helper()
		got := apitest.Requester(t, database, messageID, attempt)
		if (got == nil) != (want == nil) || (got != nil && (got.Kind != want.Kind || got.ID != want.ID)) {
			t.Fatalf("attempt %d of %s records requested_by %+v, want %+v", attempt, messageID, got, want)
		}
	}

	t.Run("direct message, retries and a direct reply", func(t *testing.T) {
		handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
		assertRequester(t, database, root.ID, 1, alice)
		if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "bob"); retry.Code != http.StatusCreated {
			t.Fatalf("person's retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		assertRequester(t, database, root.ID, 2, bob)
		if retry := bearerRetryDelivery(t, handler, root.ID, "steer", "s2"); retry.Code != http.StatusCreated {
			t.Fatalf("bearer retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		assertRequester(t, database, root.ID, 3, session)
		reply := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
			"body": "And the logs?", "delivery": "aside", "in_reply_to": root.ID,
		}, "bob")
		if reply.Code != http.StatusCreated {
			t.Fatalf("person's reply in the direct thread: status=%d body=%s", reply.Code, reply.Body.String())
		}
		assertRequester(t, database, apitest.DecodeBody[model.Message](t, reply).ID, 1, bob)
	})

	t.Run("a reply that inherits its thread's delivery", func(t *testing.T) {
		live := true
		sent := []map[string]any{}
		listener := apitest.SessionListener(t, &live, &sent)
		testcleanup.Add(t, listener.Close)
		handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Inherited delivery", "before")
		question := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		}, "alice")
		reply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "And the rollback plan?", "in_reply_to": question.ID,
		}, "bob")
		if len(reply.Deliveries) != 1 {
			t.Fatalf("the inherited reply's deliveries = %+v, want one", reply.Deliveries)
		}
		assertRequester(t, database, question.ID, 1, alice)
		assertRequester(t, database, reply.ID, 1, bob)
	})

	t.Run("a new mode supersedes a stranded attempt; the same mode resumes it", func(t *testing.T) {
		handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
		strandMessageAttempt(t, database, root.ID)
		if resumed := bearerRetryDelivery(t, handler, root.ID, "aside", "s2"); resumed.Code != http.StatusCreated || apitest.DecodeBody[apitest.AcceptedAttempt](t, resumed).Attempt != 1 {
			t.Fatalf("same-mode retry of a stranded attempt: status=%d, want attempt 1 resumed", resumed.Code)
		}
		assertRequester(t, database, root.ID, 1, alice)

		strandMessageAttempt(t, database, root.ID)
		superseded := apitest.RetryDelivery(t, handler, root.ID, "steer", "bob")
		if superseded.Code != http.StatusCreated || apitest.DecodeBody[apitest.AcceptedAttempt](t, superseded).Attempt != 2 {
			t.Fatalf("mode-change retry of a stranded attempt: status=%d, want attempt 2", superseded.Code)
		}
		assertRequester(t, database, root.ID, 1, alice)
		assertRequester(t, database, root.ID, 2, bob)
	})

	t.Run("a broadcast", func(t *testing.T) {
		listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
		handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
		created := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, handler, map[string]any{
			"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}, "alice"))
		for _, recipient := range testserver.AwaitBroadcastDeliveries(t, handler, created.ID).Recipients {
			assertRequester(t, database, recipient.Message.ID, 1, alice)
		}
	})
}
