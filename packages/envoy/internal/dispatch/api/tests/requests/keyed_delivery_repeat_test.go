//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An issue message aimed at a session delivers inside its request, so a process that
// died between its commit and its answer owes that delivery and must never make the message twice.
// Its key holds the message, so the repeat past the lease neither runs the write again nor answers
// KEY_COMMITTED: it sends what is owed, once, and answers the message with its deliveries.
func TestARepeatOfAnIssueMessageDeliversWhatItOwesAndWritesNothing(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := testserver.CreateTestIssue(t, handler, "KEYD", "Keyed issue messages")
	const body = "Status before the deploy?"
	input := map[string]any{"body": body, "target": "session:s1", "delivery": "steer"}

	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var messageID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, moved) values ($1, $2, $3, true)
		returning id::text
	`, issue, author, body).Scan(&messageID); err != nil {
		t.Fatalf("commit the message: %v", err)
	}
	apitest.CommitKeyedDelivery(t, database, messageID, "steer")
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: "press-1", Pattern: "/api/v1/issues/{key}/messages",
		Request: apitest.JsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", input,
			map[string]string{"key": issue}),
		LeasedAgo: 2 * time.Minute,
		Recovery:  core.MessageRecoveryForTest{MessageID: messageID, Delivery: "steer"},
	})

	repeat := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", input, "alice", "press-1")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("the repeat: status=%d body=%s, want the message replayed", repeat.Code, repeat.Body.String())
	}
	answered := apitest.DecodeBody[model.Message](t, repeat)
	if answered.ID != messageID {
		t.Fatalf("the repeat answered %#v, want message %s replayed", answered, messageID)
	}
	if settled := testserver.SettledMessageDelivery(t, database, messageID, 1); settled.State != "sent" ||
		settled.SessionID != "s1" {
		t.Fatalf("the repeat's attempt settled %#v, want it sent to s1", settled)
	}
	if keys := apitest.KeysOf(sends); !apitest.EqualStrings(keys, []string{messageID + ":steer"}) {
		t.Fatalf("listener sends = %v, want the message once, in its own mode", keys)
	}
	if messages := apitest.CountMessages(t, database); messages != 1 {
		t.Fatalf("the database holds %d messages, want the one", messages)
	}
	if again := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", input, "alice", "press-1"); again.Code != http.StatusCreated {
		t.Fatalf("a later repeat: status=%d body=%s", again.Code, again.Body.String())
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Fatalf("listener sends = %v, want one frame", got)
	}

	live := map[string]any{"body": "Sent live.", "target": "session:s1", "delivery": "btw"}
	if response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", live, "alice", "live-1"); response.Code != http.StatusCreated {
		t.Fatalf("a live keyed message: status=%d body=%s", response.Code, response.Body.String())
	}
	var recovered string
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(recovery ->> 'comment_id', '') from request_keys where idempotency_key = 'live-1'`,
	).Scan(&recovered); err != nil {
		t.Fatalf("read the live send's key: %v", err)
	}
	if recovered == "" {
		t.Fatal("the live keyed message's key holds no recovery point")
	}
}

// A comment's mentions deliver inside its request the same way. A repeat under its key sends every
// mention the comment still owes - its one attempt pending with no live claim - under that
// attempt's own number, so the listener drops a frame that did land, and answers the comment with
// its mentions and deliveries; it opens no second attempt and writes no second comment.
func TestARepeatOfACommentDeliversItsOwedMentionOnce(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := testserver.CreateTestIssue(t, handler, "KEYD", "Keyed comments")
	input := map[string]any{
		"body": "@s1 please look", "delivery": "steer",
		"mentions": []map[string]string{{"target": "session:s1"}},
	}
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", input, "alice", "mention-1")
	}
	first := post()
	if first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, first)
	testserver.SettledCommentDeliveries(t, database, comment.ID)

	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, claimed_at = now() - interval '5 minutes'
		where comment_id = $1
	`, comment.ID); err != nil {
		t.Fatalf("strand the mention's attempt: %v", err)
	}
	apitest.StrandIntentsOf(t, database, comment.ID)
	apitest.LoseAnswer(t, database, "mention-1")

	repeat := post()
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("the repeat: status=%d body=%s, want the comment replayed", repeat.Code, repeat.Body.String())
	}
	answered := apitest.DecodeBody[model.Comment](t, repeat)
	if answered.ID != comment.ID || len(answered.Mentions) != 1 || len(answered.Deliveries) != 1 ||
		answered.Deliveries[0].Attempt != 1 {
		t.Fatalf("the repeat answered %#v, want comment %s with its one mention on attempt 1", answered, comment.ID)
	}
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); !apitest.AllSent(settled) {
		t.Fatalf("the attempt after the repeat = %#v, want it sent", settled)
	}
	key := comment.ID + ":session:s1:steer"
	if keys := apitest.KeysOf(sends); !apitest.EqualStrings(keys, []string{key, key}) {
		t.Fatalf("listener sends = %v, want the one attempt's key twice", keys)
	}
	var comments, attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from comment_deliveries where comment_id = $2)
	`, issue, comment.ID).Scan(&comments, &attempts); err != nil {
		t.Fatal(err)
	}
	if comments != 1 || attempts != 1 {
		t.Fatalf("the issue holds %d comments and %d attempts, want one of each", comments, attempts)
	}
}

// TestARepeatOfOneMoreAttemptAnswersWhatBecameOfIt: one more attempt commits, and its server is cut off before it has read
// what became of it. Once its lease lapses, the repeat reads that itself and takes nothing over, so the server that comes
// back late still stores its whole answer.
func TestARepeatOfOneMoreAttemptAnswersWhatBecameOfIt(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/interests/" {
			return false
		}
		_, _ = w.Write([]byte(`[]`))
		return true
	})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := testserver.CreateTestIssue(t, handler, "KEYA", "Keyed attempts")
	type attempt struct {
		Attempt    int                    `json:"attempt"`
		State      string                 `json:"state"`
		SessionID  string                 `json:"session_id"`
		EnvelopeID *string                `json:"envelope_id"`
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	for _, post := range []struct {
		kind  string
		input map[string]any
	}{
		{"messages", map[string]any{"body": "Status?", "target": "session:s1", "delivery": "btw"}},
		{"comments", map[string]any{"body": "@s1 look", "delivery": "btw", "mentions": []map[string]string{{"target": "session:s1"}}}},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+" "+post.kind, func(t *testing.T) {
				*api.ServerAfterDeliveryCommitForTest(served) = nil
				written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/"+post.kind, post.input, "alice")
				apitest.RequireTaken(t, "the first send", written, http.StatusCreated)
				id := apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, written).ID
				await := func(attempt int) {
					t.Helper()
					if post.kind == "messages" {
						testserver.SettledMessageDelivery(t, database, id, attempt)
					} else {
						testserver.SettledCommentDeliveries(t, database, id)
					}
				}
				await(1)
				apitest.SeedExec(t, database, "let the first attempt have failed", `
					update comment_deliveries set state = 'failed', envelope_id = null, error = 'no live session' where comment_id = $1`, id)
				key := version + "-" + post.kind
				again := func() *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/"+version+"/"+post.kind+"/"+id+"/deliveries", map[string]any{"delivery": "btw"}, "alice", key)
				}
				committed, release := testserver.HoldAfterTheNextDeliveryCommit(t, served)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- again() }()
				testwait.Receive(t, "one more attempt to commit", committed)
				await(2)
				apitest.SeedExec(t, database, "the lease of the first server lapses", `
					update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = $1`, key)
				var receipt int64
				if err := database.Pool.QueryRow(t.Context(), `
					select receipt_event_id from delivery_intents where post_id = $1 and attempt = 2`, id).Scan(&receipt); err != nil {
					t.Fatalf("read the receipt that the relay stored: %v", err)
				}
				deliveries, head := len(sends.Targets()), apitest.EventHead(t, database)

				state := `update comment_deliveries set state = $2 where comment_id = $1 and attempt = 2`
				apitest.SeedExec(t, database, "a repeat reads the attempt before its receipt is stored", state, id, "pending")
				if early := apitest.DecodeBody[attempt](t, again()); early.State != "pending" || early.Recipients == nil || slices.Contains(early.Recipients.EventIDs, receipt) {
					t.Errorf("a repeat that reads the attempt as pending answers %+v, want no receipt %d", early, receipt)
				}
				apitest.SeedExec(t, database, "the attempt reads as settled", state, id, "sent")
				repeat := again()
				now := apitest.DecodeBody[attempt](t, repeat)
				if !apitest.Replayed(repeat) || repeat.Code != http.StatusCreated || now.Attempt != 2 || now.State != "sent" || now.SessionID != "s1" || now.EnvelopeID == nil ||
					now.Recipients == nil || !now.Recipients.Known || !slices.Contains(now.Recipients.EventIDs, receipt) ||
					len(now.Recipients.Items) != 1 || now.Recipients.Items[0].ID != "s1" {
					t.Fatalf("the repeat answers %d %s, want the second attempt as it stands now, sent, with its receipt %d and the session s1 that it reached",
						repeat.Code, repeat.Body.String(), receipt)
				}
				release()
				first := apitest.AwaitResponse(t, answered)
				apitest.RequireTaken(t, "the first server, back again", first, http.StatusCreated)
				if whole := apitest.DecodeBody[attempt](t, first); apitest.Replayed(first) || !reflect.DeepEqual(whole, now) {
					t.Errorf("the first server answers %s, and the repeat answered %s", first.Body.String(), repeat.Body.String())
				}
				var stored bool
				if err := database.Pool.QueryRow(t.Context(), `
					select coalesce(status = 201 and recovery is null, false) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if next := again(); !stored || !apitest.Replayed(next) || next.Code != http.StatusCreated || !reflect.DeepEqual(apitest.DecodeBody[attempt](t, next), now) {
					t.Errorf("the key holds the first server's whole answer: %t, and the next repeat answers %d %s, want %s", stored, next.Code, next.Body.String(), first.Body.String())
				}
				var attempts int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from comment_deliveries where comment_id = $1`, id).Scan(&attempts); err != nil {
					t.Fatal(err)
				}
				testserver.AwaitBackgroundWrites(t, served)
				if attempts != 2 || len(sends.Targets()) != deliveries || apitest.EventHead(t, database) != head {
					t.Errorf("the repeats leave %d attempts, %d sends and the last event %d, want 2, %d and %d",
						attempts, len(sends.Targets()), apitest.EventHead(t, database), deliveries, head)
				}
			})
		}
	}
}

// A comment whose mention was delivered owes nothing: its repeat sends nothing more and answers the
// comment as it stands. A comment that committed with no mention at all is answered the same way,
// without a listener call.
func TestARepeatOfADeliveredCommentSendsNothingMore(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := testserver.CreateTestIssue(t, handler, "KEYD", "Keyed comments")
	for name, test := range map[string]struct {
		key   string
		input map[string]any
		sends int
	}{
		"a delivered mention": {"delivered", map[string]any{
			"body": "@s1 look", "delivery": "btw", "mentions": []map[string]string{{"target": "session:s1"}},
		}, 1},
		"no mention": {"plain", map[string]any{"body": "no one in particular"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(sends.Targets())
			post := func() *httptest.ResponseRecorder {
				t.Helper()
				return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", test.input, "alice", test.key)
			}
			first := post()
			if first.Code != http.StatusCreated {
				t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, first)
			if test.sends > 0 {
				testserver.SettledCommentDeliveries(t, database, comment.ID)
			}
			again := post()
			if again.Code != http.StatusCreated || !apitest.Replayed(again) {
				t.Fatalf("the repeat: status=%d body=%s, want the comment replayed", again.Code, again.Body.String())
			}
			if apitest.DecodeBody[model.Comment](t, again).ID != comment.ID {
				t.Fatalf("the repeat answered another comment: %s", again.Body.String())
			}
			if sent := len(sends.Targets()) - before; sent != test.sends {
				t.Fatalf("%d sends, want %d: a repeat owes nothing", sent, test.sends)
			}
		})
	}
}

// A keyed write's replay answers the resource as it stands in the first answer's shape: the members
// the first answer carried that a fresh read does not - a write's advice, an ask reply's
// ask_waiting_on - are kept, and everything the fresh read holds is the fresh value.
func TestAReplayKeepsTheFirstAnswersShape(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "KEYS", "Replay shape")
	first := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The first answer's shape."}, "alice", "shape-1")
	if first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	stored := apitest.DecodeBody[map[string]json.RawMessage](t, first)
	if _, carried := stored["advice"]; !carried {
		t.Fatalf("the first answer carried no advice to keep: %s", first.Body.String())
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update comments set body = 'Edited since.' where id = $1`,
		string(apitest.DecodeBody[model.Comment](t, first).ID)); err != nil {
		t.Fatal(err)
	}
	again := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The first answer's shape."}, "alice", "shape-1")
	if again.Code != http.StatusCreated || !apitest.Replayed(again) {
		t.Fatalf("the repeat: status=%d body=%s", again.Code, again.Body.String())
	}
	replay := apitest.DecodeBody[map[string]json.RawMessage](t, again)
	if _, kept := replay["advice"]; !kept {
		t.Fatalf("the replay dropped the first answer's advice: %s", again.Body.String())
	}
	if got := apitest.DecodeBody[model.Comment](t, again).Body; got != "Edited since." {
		t.Fatalf("the replay answered %q, want the comment as it stands", got)
	}
	if code := again.Header().Get(contracts.IdempotencyKeyHeader); code != "shape-1" {
		t.Fatalf("the replay's key header = %q, want shape-1", code)
	}
}

func TestARepeatOfACommentNamesTheThreadTheFirstJoined(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "KEYJ", "Keyed thread joins")
	post := func() (id, joined string, repeated bool) {
		t.Helper()
		response := apitest.KeyedSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Which day do we cut the release?", "actor": apitest.SessionActor()}, "join-1")
		if response.Code != http.StatusCreated {
			t.Fatalf("post the comment: status=%d body=%s", response.Code, response.Body.String())
		}
		written := apitest.DecodeBody[struct {
			ID     string `json:"id"`
			Joined string `json:"joined_thread"`
		}](t, response)
		return written.ID, written.Joined, apitest.Replayed(response)
	}
	first, joined, _ := post()
	if joined != first {
		t.Fatalf("the comment names thread %q, want itself, %s", joined, first)
	}
	if id, joined, repeated := post(); !repeated || id != first || joined != first {
		t.Fatalf("the repeat: replayed=%v id=%s joined_thread=%q, want %s replayed with the thread it joined", repeated, id, joined, first)
	}
	apitest.LoseAnswer(t, database, "join-1")
	if id, joined, repeated := post(); !repeated || id != first || joined != first {
		t.Fatalf("the repeat after the lost answer: replayed=%v id=%s joined_thread=%q, want %s replayed with the thread it joined", repeated, id, joined, first)
	}
}
