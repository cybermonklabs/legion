//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSessionDeliveryFramesStripThreadLoginsPerRecipient(t *testing.T) {
	t.Parallel()
	const subscriber = "frame-subscriber@example.com"
	const named = "frame-named@example.com"
	const sessions = `[
		{"session_id":"s1","title":"limited","capabilities":["btw","aside","steer"],"last_seen":300},
		{"session_id":"s2","title":"full","capabilities":["btw","aside","steer"],"last_seen":200},
		{"session_id":"s3","title":"unbound","capabilities":["btw","aside","steer"],"last_seen":100}
	]`
	type deliveredFrame struct {
		Target  string `json:"target_session"`
		Payload struct {
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					ThreadLogins []string `json:"thread_logins"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	var mu sync.Mutex
	var deliveries []deliveredFrame
	listener, _ := apitest.NewBroadcastListener(t, sessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		var frame deliveredFrame
		var request struct {
			Target  string `json:"target_session"`
			Payload string `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode session delivery request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		frame.Target = request.Target
		if err := json.Unmarshal([]byte(request.Payload), &frame.Payload); err != nil {
			t.Errorf("decode the event frame: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		mu.Lock()
		deliveries = append(deliveries, frame)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"event_id":"envelope-` + frame.Target + `","recipient":"` + frame.Target + `"}`))
		return true
	})
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.RelayBesideServing(t, f.Handler)
	for _, login := range []string{subscriber, named} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	issue := f.Project(t, "FRAMES")
	for _, login := range []string{apitest.AccessRestricted, subscriber, named} {
		apitest.NamedPersonStatus(t, "list frame participant", f.Send(t, http.MethodPut,
			"/api/v2/projects/FRAMES/access/persons/"+login, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, "FRAMES")
	apitest.SeedExec(t, f.Database, "record authenticated session ties", `insert into session_owners (session_id, login) values ('s1', $1), ('s2', $2)`, apitest.AccessRestricted, apitest.AccessOwner)
	for _, kind := range []string{"comment", "message"} {
		path := "/api/v1/issues/" + issue + "/" + kind + "s"
		root := f.Send(t, http.MethodPost, path, map[string]string{
			"body": "For [@Reader](dispatch://person/" + named + ").",
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "store the readable thread with a visible name", root, http.StatusCreated)
		var id string
		if kind == "comment" {
			id = apitest.DecodeBody[model.Comment](t, root).ID
		} else {
			id = apitest.DecodeBody[model.Message](t, root).ID
		}
		apitest.SeedExec(t, f.Database, "subscribe without naming the login", `
			insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
			values ($1, $2, $3, 'FRAMES', $4, now() - interval '1 day', now(), $2)
		`, subscriber, id, kind, issue)
		for _, session := range []string{"s1", "s2", "s3"} {
			var input map[string]any
			if kind == "comment" {
				input = map[string]any{"body": "Read the notes.", "reply_to": id,
					"mentions": []map[string]string{{"target": "session:" + session, "delivery": "btw"}}}
			} else {
				input = map[string]any{"body": "Read the notes.", "in_reply_to": id, "target": "session:" + session, "delivery": "steer"}
			}
			apitest.NamedPersonStatus(t, "send the "+kind+" reply", f.Send(t, http.MethodPost, path, input, apitest.AccessOwner), http.StatusCreated)
		}
	}
	testwait.Until(t, "the six targeted session frames to arrive", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(deliveries), len(deliveries) >= 6
	})
	mu.Lock()
	defer mu.Unlock()
	for _, kind := range []string{"comment", "message"} {
		for _, session := range []string{"s1", "s2", "s3"} {
			at := slices.IndexFunc(deliveries, func(frame deliveredFrame) bool {
				return frame.Target == session && strings.HasPrefix(frame.Payload.Event.Type, kind+".")
			})
			if at < 0 {
				t.Errorf("missing %s frame for %s: %+v", kind, session, deliveries)
				continue
			}
			logins := deliveries[at].Payload.Event.Payload.ThreadLogins
			if kind == "message" {
				if len(logins) != 0 {
					t.Errorf("message frame for %s unexpectedly carries logins %q", session, logins)
				}
				continue
			}
			if slices.Contains(logins, subscriber) != (session == "s2") || slices.Contains(logins, named) != (session != "s3") || session == "s3" && len(logins) != 0 {
				t.Errorf("%s frame for %s carries %q; want known names only, full audience for s2 and none for s3", kind, session, logins)
			}
		}
	}
}

func TestTheRelayChecksItsDeadlineAfterReadingTheSessionAudience(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	listener, received := apitest.NewMentionListener(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	const subscriber = "deadline-subscriber@example.com"
	testserver.SeedMember(t, f.Database, f.Deps, subscriber, "full", "")
	issue := f.Project(t, "FRAMEBOUND")
	path := "/api/v1/issues/" + issue + "/comments"
	root := f.Send(t, http.MethodPost, path, map[string]string{
		"body": "For [@Reader](dispatch://person/" + apitest.AccessFull + ").",
	}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "store the audience-bearing thread", root, http.StatusCreated)
	rootID := apitest.DecodeBody[model.Comment](t, root).ID
	apitest.SeedExec(t, f.Database, "subscribe to the thread without naming the login", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
		values ($1, $2, 'comment', 'FRAMEBOUND', $3, now() - interval '1 day', now(), $2)
	`, subscriber, rootID, issue)
	apitest.SeedExec(t, f.Database, "record the receiving session's authenticated person", `
		insert into session_owners (session_id, login) values ('s1', $1)
	`, apitest.AccessOwner)
	reply := f.Send(t, http.MethodPost, path, map[string]any{
		"body": "Read the notes.", "reply_to": rootID,
		"mentions": []map[string]string{{"target": "session:s1", "delivery": "btw"}},
	}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "commit the mentioned reply without running the relay", reply, http.StatusCreated)
	replyID := apitest.DecodeBody[model.Comment](t, reply).ID
	logins, carried := apitest.ThreadLoginsOf(t, f.Database, "comment.created", replyID)
	if !carried || !slices.Contains(logins, subscriber) {
		t.Fatalf("the reply's event carries thread_logins %q (present %v), want the subscriber %q", logins, carried, subscriber)
	}
	var now time.Time
	if err := f.Database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database clock: %v", err)
	}
	created := now.Add(-72*time.Hour + time.Minute)
	apitest.SeedExec(t, f.Database, "date the untried attempt to one minute before its send bound", `
		update comment_deliveries set created_at = $2, claimed_at = null where comment_id = $1
	`, replyID, created)
	apitest.SeedExec(t, f.Database, "date the untried intent to the same write", `
		update delivery_intents set created_at = $2, claimed_at = null where post_id = $1
	`, replyID, created)
	intents := testserver.IntentsOf(t, f.Database, replyID)
	if len(intents) != 1 {
		t.Fatalf("the mentioned reply has %d intents, want one", len(intents))
	}
	intent := intents[0]
	if intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.FirstTriedAt != nil {
		t.Fatalf("the intent before its first relay is %+v, want pending and untried", intent)
	}
	fake := clocktest.New(now)
	callStore, pid := apitest.OneConnectionStoreOn(t, f.Database.Pool.Config())
	deps := f.Deps
	deps.Store, deps.Clock = callStore, fake
	relay := testserver.RelayOf(deps)
	holder, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the audience query's lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.session_owners in access exclusive mode`); err != nil {
		t.Fatalf("hold the actual receiving-session audience query: %v", err)
	}
	type relayResult struct {
		outcome model.IntentOutcome
		err     error
	}
	answered := make(chan relayResult, 1)
	done := make(chan struct{})
	relayCtx, cancel := context.WithCancel(ctx)
	testcleanup.Add(t, func() {
		cancel()
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the audience-held relay to stop", done)
	})
	go func() {
		defer close(done)
		outcome, err := relay(relayCtx, intent, nil, model.Fence{})
		answered <- relayResult{outcome: outcome, err: err}
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the relay answered %+v, %v before its actual audience query queued behind the lock", answer.outcome, answer.err)
	}
	var query string
	if err := holder.QueryRow(ctx, `
		select query from pg_stat_activity where datname = current_database() and pid = $1
	`, pid()).Scan(&query); err != nil {
		t.Fatalf("read the held relay's statement: %v", err)
	}
	if !strings.Contains(query, "from public.session_owners tied") {
		t.Fatalf("the relay waits in %q, want its receiving-session audience query", query)
	}
	fake.Set(created.Add(72*time.Hour + time.Second))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the audience query after the send bound: %v", err)
	}
	answer := testwait.Receive(t, "the relay to settle after its audience query crosses the send bound", answered)
	if answer.err != nil {
		t.Fatalf("relay the audience-held intent: %v", answer.err)
	}
	if sends := received.Sent(); len(sends) != 0 {
		t.Errorf("the listener received %d send request(s) after audience preparation crossed the 72-hour bound, want none: %+v", len(sends), sends)
	}
	if !answer.outcome.Settled || answer.outcome.State != model.IntentFailed || answer.outcome.Retry {
		t.Errorf("the relay answered %+v, want a settled failed intent without a retry", answer.outcome)
	}
	const pastBound = "not sent: the relay could not send it within 72 hours of its write"
	stored := testserver.IntentsOf(t, f.Database, replyID)[0]
	if stored.State != model.IntentFailed || stored.SettledAt == nil || stored.NextAttemptAt != nil ||
		stored.LastError == nil || !strings.HasPrefix(*stored.LastError, pastBound) {
		t.Errorf("the intent after the audience query is %+v, want past-bound failure with %q", stored, pastBound)
	}
	attempt, err := conversations.LoadCommentDeliveryForTest(ctx, f.Database.Pool, replyID, "session:s1", intent.Attempt)
	if err != nil {
		t.Fatalf("read the audience-held attempt: %v", err)
	}
	if attempt.State != model.DeliveryStateFailed || attempt.Error == nil || !strings.HasPrefix(*attempt.Error, pastBound) {
		t.Errorf("the attempt after the audience query is %+v, want past-bound failure with %q", attempt, pastBound)
	}
}
