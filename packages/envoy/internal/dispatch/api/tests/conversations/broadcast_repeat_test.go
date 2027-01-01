//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func broadcastCount(t *testing.T, handler http.Handler) int {
	t.Helper()
	return len(apitest.DecodeBody[[]json.RawMessage](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/broadcasts", nil, "alice")))
}

// LEGION-446, INFRA-258. A repeat of one send under its Idempotency-Key - a double press, a
// proxy's retry or the Sends strip's Retry - is answered the broadcast the first request made,
// with the first answer's exclusions, so every recipient is handed the message once rather than
// twice.
func TestBroadcastRepeatWithItsKeyAnswersTheOriginalAndDeliversOnce(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PostBroadcastKeyed(t, handler, map[string]any{
			"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester", "reviewer"},
		}, "alice", "press-1")
	}

	first := send()
	if first.Code != http.StatusCreated {
		t.Fatalf("first send: status=%d body=%s", first.Code, first.Body.String())
	}
	original := apitest.DecodeBody[apitest.BroadcastResponse](t, first)
	if got := sendTargets(original); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("first send's recipients = %v", got)
	}
	if len(original.Excluded) != 1 || original.Excluded[0].SessionID != "reviewer" ||
		original.Excluded[0].Reason != "does not advertise steer" {
		t.Fatalf("first send's exclusions = %#v", original.Excluded)
	}

	repeat := send()
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("repeat: status=%d body=%s, want the original broadcast replayed", repeat.Code, repeat.Body.String())
	}
	again := apitest.DecodeBody[apitest.BroadcastResponse](t, repeat)
	if again.ID != original.ID {
		t.Fatalf("the repeat answered broadcast %s, want the original %s", again.ID, original.ID)
	}
	if got := sendTargets(again); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("the repeat's recipients = %v", got)
	}
	if len(again.Excluded) != 1 || again.Excluded[0] != original.Excluded[0] {
		t.Fatalf("the repeat's exclusions = %#v, want the original's %#v", again.Excluded, original.Excluded)
	}

	if listed := broadcastCount(t, handler); listed != 1 {
		t.Fatalf("the broadcast list holds %d broadcasts, want the one send", listed)
	}
	testserver.AwaitBroadcastDeliveries(t, handler, original.ID)
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("listener sends = %v, want one frame per recipient", got)
	}
	if messages := apitest.CountMessages(t, database); messages != 2 {
		t.Fatalf("the database holds %d messages, want one per recipient", messages)
	}
}

// A retry of a send that landed is answered from the database before the registry is read, so
// it is answered even while the listener is down, rather than refused as unreachable.
func TestBroadcastRepeatIsAnsweredWhileTheListenerIsDown(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(w http.ResponseWriter, _ *http.Request) bool {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return down.Load()
	})
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	send := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PostBroadcastKeyed(t, handler, map[string]any{
			"body": "Status?", "delivery": "btw", "session_ids": []string{"planner"},
		}, "alice", key)
	}

	created := send("before-the-outage")
	if created.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", created.Code, created.Body.String())
	}
	original := apitest.DecodeBody[apitest.BroadcastResponse](t, created)
	testserver.AwaitBroadcastDeliveries(t, handler, original.ID)

	down.Store(true)
	if fresh := send("during-the-outage"); fresh.Code != http.StatusServiceUnavailable ||
		!strings.Contains(fresh.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a new send while the listener is down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE",
			fresh.Code, fresh.Body.String())
	}
	repeat := send("before-the-outage")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("a repeat while the listener is down: status=%d body=%s, want the broadcast replayed", repeat.Code, repeat.Body.String())
	}
	if got := apitest.DecodeBody[apitest.BroadcastResponse](t, repeat).ID; got != original.ID {
		t.Fatalf("the repeat answered broadcast %s, want the original %s", got, original.ID)
	}
}

// A retry racing its original: the first holds the key while it reads the registry, so the
// retry is told it is in flight and writes nothing; once the first has answered, a retry is its
// answer. One broadcast is written and each recipient is handed one frame.
func TestConcurrentBroadcastsWithOneKeyMakeOneBroadcast(t *testing.T) {
	t.Parallel()
	reading := make(chan struct{})
	release, releaseReads := apitest.HeldUntilReleased(t)
	var reads atomic.Int32
	listener, sends := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			switch reads.Add(1) {
			case 1:
				<-release
			case 2:
				close(reading)
				<-release
			}
		}
		return false
	})
	clock := clocktest.Held()
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	send := func() *httptest.ResponseRecorder {
		return apitest.PostBroadcastKeyed(t, handler, map[string]any{
			"body": "Status?", "delivery": "btw", "session_ids": []string{"planner", "tester"},
		}, "alice", "race")
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send() }()
	testwait.Receive(t, "the first send's reads of the registry", reading)
	clock.AwaitArmed(t, "the first send's resolution budget and the windows of its two held reads", 3)
	retry := send()
	if code, _ := testserver.RefusalOf(t, retry); retry.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a retry while the first runs: status=%d body=%s, want 409 %s", retry.Code, retry.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	releaseReads()
	first := apitest.AwaitResponse(t, answered)
	if first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("the first send: status=%d body=%s", first.Code, first.Body.String())
	}
	id := apitest.DecodeBody[apitest.BroadcastResponse](t, first).ID
	if later := send(); !apitest.Replayed(later) || apitest.DecodeBody[apitest.BroadcastResponse](t, later).ID != id {
		t.Fatalf("a retry once answered: status=%d body=%s, want broadcast %s replayed", later.Code, later.Body.String(), id)
	}
	if listed := broadcastCount(t, handler); listed != 1 {
		t.Fatalf("the broadcast list holds %d broadcasts, want one", listed)
	}
	if messages := apitest.CountMessages(t, database); messages != 2 {
		t.Fatalf("the database holds %d messages, want one per recipient", messages)
	}
	testserver.AwaitBroadcastDeliveries(t, handler, id)
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("listener sends = %v, want one frame per recipient", got)
	}
}

// A deploy, or a crash, can stop the process that answered a send while recipients of it are
// still being delivered: their attempts stay pending under a claim nobody holds. The outbox's
// relay sends each copy's intent, and the broadcast's page repeats the send, so the repeat puts
// every recipient the broadcast still owes on its way before it answers, as a repeat of a
// single-session send does. It hands no recipient a second frame: not the one already
// delivered, and not the one a live sender is delivering right now.
//
// The database judges a claim on a lease of the row's own that outlasts the row (lapsedStore), so
// a claim written at the database's now() is live whenever the repeat reads it, however late in
// the run that comes, and one written more than that lease before it has lapsed.
func TestBroadcastRepeatResumesEveryOwedRecipientAndDeliversEachOnce(t *testing.T) {
	t.Parallel()
	const body = "Status before the deploy?"
	requested := []string{"planner", "tester", "reviewer", "archivist"}
	listener, sends := apitest.NewBroadcastListener(t, broadcastSessionsJSON(t, requested))
	lapsed, lapse := lapsedStore(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: lapsed, EnvoyURL: listener.URL,
	})
	direct := testserver.DirectServer(deps)
	actor := model.Actor{Kind: "user", ID: "alice"}
	ctx := poolguard.WithTransactionTracking(context.Background())

	targets := make([]conversations.BroadcastTargetForTest, 0, len(requested))
	for _, sessionID := range requested {
		targets = append(targets, *conversations.NewBroadcastTargetForTest(conversations.BroadcastTargetFieldsForTest{SessionID: sessionID, Title: sessionID}))
	}
	written, _, _, err := api.ServerWriteBroadcastForTest(direct, ctx, actor, body, "btw", targets, []core.BroadcastExclusionForTest{}, core.RecoveryHandle[core.BroadcastRecoveryForTest]{})
	if err != nil {
		t.Fatalf("write the broadcast whose process stopped mid-delivery: %v", err)
	}
	input := map[string]any{"body": body, "delivery": "btw", "session_ids": requested}
	created := http.StatusCreated
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: "press-1", Pattern: "/api/v1/broadcasts",
		Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/broadcasts", input, nil),
		Status:  &created, Recovery: core.BroadcastRecoveryForTest{BroadcastID: written.ID, Excluded: []core.BroadcastExclusionForTest{}},
	})
	recipient := func(sessionID string) model.Message {
		t.Helper()
		for _, sent := range written.Recipients {
			if sent.SessionID == sessionID {
				return sent.Message.Message
			}
		}
		t.Fatalf("the broadcast has no recipient %q", sessionID)
		return model.Message{}
	}
	claimed := func(sessionID string, ago time.Duration) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(),
			`update message_deliveries set claimed_at = now() - make_interval(secs => $2) where message_id = $1`,
			recipient(sessionID).ID, ago.Seconds()); err != nil {
			t.Fatalf("claim %s's attempt %s ago: %v", sessionID, ago, err)
		}
	}
	testserver.RelaySeededIntents(t, served, database, recipient("planner").ID)
	claimed("tester", lapse+time.Second)
	claimed("archivist", 0)

	repeat := apitest.PostBroadcastKeyed(t, handler, input, "alice", "press-1")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("the repeat: status=%d body=%s, want the broadcast replayed", repeat.Code, repeat.Body.String())
	}
	again := apitest.DecodeBody[apitest.BroadcastResponse](t, repeat)
	if again.ID != written.ID {
		t.Fatalf("the repeat answered broadcast %s, want the original %s", again.ID, written.ID)
	}

	answeredAs := map[string]string{}
	for _, sent := range again.Recipients {
		for _, attempt := range sent.Message.Deliveries {
			answeredAs[sent.SessionID] = fmt.Sprintf("%d %s", attempt.Attempt, attempt.State)
		}
	}
	if answeredAs["planner"] != "1 sent" || answeredAs["archivist"] != "1 pending" {
		t.Fatalf("the repeat answered %v, want the planner's attempt sent and the archivist's pending", answeredAs)
	}
	testserver.RelaySeededIntents(t, served, database, recipient("tester").ID, recipient("reviewer").ID)
	settledStates := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), `
			select m.target, d.attempt, d.state from message_deliveries d join messages m on m.id = d.message_id
		`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var states []string
		for rows.Next() {
			var target, state string
			var attempt int
			if err := rows.Scan(&target, &attempt, &state); err != nil {
				t.Fatal(err)
			}
			states = append(states, fmt.Sprintf("%s %d %s", strings.TrimPrefix(target, "session:"), attempt, state))
		}
		sort.Strings(states)
		return states
	}
	want := []string{"archivist 1 pending", "planner 1 sent", "reviewer 1 sent", "tester 1 sent"}
	testwait.Until(t, fmt.Sprintf("the recipients to settle as %v (their states)", want), func() ([]string, bool) {
		settled := settledStates()
		return settled, apitest.EqualStrings(settled, want)
	})
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"planner", "reviewer", "tester"}) {
		t.Fatalf("listener sends = %v, want the planner's first frame and one each for the two owed", got)
	}
	if messages := apitest.CountMessages(t, database); messages != len(requested) {
		t.Fatalf("the database holds %d messages, want one per recipient", messages)
	}
	var attempts int
	if err := database.Pool.QueryRow(ctx, `select count(*) from message_deliveries`).Scan(&attempts); err != nil {
		t.Fatalf("count the attempts: %v", err)
	}
	if attempts != len(requested) {
		t.Fatalf("the database holds %d attempts, want the one the write opened per recipient", attempts)
	}
}
