//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type takeOverTries struct {
	clock *clocktest.Fake

	mu    sync.Mutex
	taken []time.Time
	moved int
}

const takeOverTryStep = time.Millisecond

func takeOverServer(t *testing.T) (*apitest.TakeOverListener, *takeOverTries, http.Handler, *store.Store) {
	t.Helper()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	tries := &takeOverTries{clock: clock}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1" {
			tries.Took()
		}
		listener.Serve(w, r)
	}))
	testcleanup.Add(t, front.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: front.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	return listener, tries, handler, database
}

func (w *takeOverTries) Took() {
	now := w.clock.Now()
	w.mu.Lock()
	w.taken = append(w.taken, now)
	w.mu.Unlock()
	w.clock.Advance(takeOverTryStep)
}

func (w *takeOverTries) Answer(t *testing.T, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Until(t, "the comment to answer once its mention's lookups had waited the take-over out",
		func() (string, bool) {
			select {
			case response = <-answered:
				return "answered", true
			default:
			}
			var at time.Time
			armed, moved := w.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				at = now
				w.mu.Lock()
				defer w.mu.Unlock()
				taken := len(w.taken)
				if taken <= w.moved || len(armed) == 0 || armed[0].After(now.Add(apitest.TakeOverWaitBound)) {
					return time.Time{}, false
				}
				last := w.taken[taken-1]
				if slices.ContainsFunc(armed, func(deadline time.Time) bool {
					return deadline.Equal(last.Add(dispatchenvoy.CallWindow))
				}) {
					return time.Time{}, false
				}
				w.moved = taken
				return armed[0], true
			})
			w.mu.Lock()
			taken, past := len(w.taken), w.moved
			w.mu.Unlock()
			reading := fmt.Sprintf("no answer; %d lookups taken, the clock moved past %d of them; the clock at %s holds %v armed",
				taken, past, at.Format(time.RFC3339Nano), armed)
			if moved {
				reading += "; moved the clock to " + armed[0].Format(time.RFC3339Nano)
			}
			return reading, false
		})
	return response
}

// A person's comment on an issue routed to session s1 that also mentions s1 reaches s1 once:
// the mention's delivery intent is the first destination of the comment's event on s1's key, and
// the route's copy is decided behind it once the mention has settled (D4, decidePostIntentCopy
// in internal/dispatch/outbox) - skipped where the mention reached s1, and sent under the failed
// mention's own key where it did not. The listener being replaced when the comment is written -
// its registry read answered 503 once - changes nothing here: the comment's request resolves no
// mention at all, and the relay resolves it when it sends it, taking the listener take-over's
// retries there (dispatch://INFRA-7343). The server runs on a fake clock at the production
// take-over window, moved through the backoff between two of the relay's lookups and never
// through a lookup's bound (takeOverTries, settledCommentDeliveriesOn).
func TestACommentDuringAListenerTakeOverReachesTheRouteHolderOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Routed take-over", "before")
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"route": "session:s1"}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("route the issue to s1: status=%d body=%s", patched.Code, patched.Body.String())
	}

	listener.Play(apitest.TakeOverAnswer{Route: apitest.TakeOverRegistry, Answer: apitest.AnswerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)})
	created := apitest.DecodeMentionedComment(t, tries.Answer(t, apitest.PostMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body": "@s1, please look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	})))

	settled := settledCommentDeliveriesOn(t, database, created.ID, tries.clock, &listener.Calls)

	var suppressRoute bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((payload->>'suppress_route')::boolean, false)
		from events where type = 'comment.created' and payload->>'id' = $1
	`, created.ID).Scan(&suppressRoute); err != nil {
		t.Fatalf("read the comment's suppress_route: %v", err)
	}
	mentionSends := 0
	for _, send := range listener.Published() {
		if send.Target == "s1" {
			mentionSends++
		}
	}
	deliveries := apitest.EventDeliveries(t, database, "comment.created", created.ID)
	if len(deliveries) != 1 {
		t.Fatalf("comment.created events for %s = %#v, want one", created.ID, deliveries)
	}
	routeSends := 0
	for _, topic := range deliveries[0].Destinations {
		if topic == contracts.LegacyAgentSubject("s1") {
			routeSends++
		}
	}

	attempts := make([]string, 0, len(settled))
	for _, attempt := range settled {
		session := "<none>"
		if attempt.SessionID != nil {
			session = *attempt.SessionID
		}
		attempts = append(attempts, fmt.Sprintf("%s attempt %d %s to %s", attempt.Target, attempt.Attempt, attempt.State, session))
	}
	if heard := mentionSends + routeSends; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d route fan-out(s); "+
			"comment.created suppress_route=%t while the mention's delivery is [%s] - the route's copy is decided "+
			"behind the mention's intent on s1's key (D4), so it is skipped where the mention reached s1 and keyed "+
			"by the failed mention where it did not",
			heard, mentionSends, routeSends, suppressRoute, strings.Join(attempts, "; "))
	}
	if !suppressRoute {
		t.Fatalf("comment.created suppress_route=false while the mention's delivery is [%s], want true: the comment's "+
			"write did not leave the route's copy to the mention of the route's own target, so the route was decided "+
			"as if no mention named it", strings.Join(attempts, "; "))
	}
}

// Each mention of a session the listener holds no record of waits out the listener take-over
// window before it settles "no live session": the relay's first try of the mention's intent starts
// that window (intentShouldRetry, counted from the intent's first_tried_at), and its later tries
// run on inside it. The comment's create makes no lookup and answers at its commit (R1). Those
// waits must not stack per mention: a comment mentioning several ended sessions has every try its
// mentions make inside one take-over window, so the outcome of each is known well inside the
// dispatch CLI's 60 s request abort, which a client retrying on a missing outcome would otherwise
// hit. The span is the listener's own record of the tries the comment's mentions made, from the
// first registry read to the last, each read on the server's clock: a fake at the window every
// deployment runs, so neither the test's start of the request nor its wait for the answer counts.
func TestACommentMentioningSeveralEndedSessionsAnswersWithinOneTakeOverWindow(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	var mu sync.Mutex
	var reads []time.Time
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			mu.Lock()
			reads = append(reads, clock.Now())
			mu.Unlock()
			apitest.WriteSessionRecordAt(t, w, `[]`, strings.TrimPrefix(r.URL.Path, "/v1/registry/"), clock.Now())
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer listener.Close()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ended sessions", "before")

	ended := []string{"ended-1", "ended-2"}
	mentions := make([]map[string]any, 0, len(ended))
	for _, session := range ended {
		mentions = append(mentions, map[string]any{"target": "session:" + session})
	}
	responses := apitest.PostMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body": "Did either of you finish this?", "mentions": mentions,
	})
	const clientAbort = 60 * time.Second
	testwait.Until(t, "the comment's attempts committed", func() (string, bool) {
		var committed int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from comment_deliveries`).Scan(&committed); err != nil {
			t.Fatalf("count the comment's attempts: %v", err)
		}
		return fmt.Sprintf("%d attempts committed, of the %d mentions", committed, len(ended)), committed >= len(ended)
	})
	response := apitest.AnswerWhileCallsAreHeld(t, clock, &calls, responses)
	created := apitest.DecodeMentionedComment(t, response)
	if len(created.Deliveries) != len(ended) {
		t.Fatalf("deliveries = %#v, want one per mention", created.Deliveries)
	}
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" {
			t.Fatalf("delivery = %#v, want it answered pending: the mention is sent after the response", attempt)
		}
	}
	settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
	if len(settled) != len(ended) {
		t.Fatalf("settled deliveries = %#v, want one per mention", settled)
	}
	for index, attempt := range settled {
		want := contracts.NoLiveSession + " " + ended[index]
		if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != want {
			t.Fatalf("delivery = %#v, want failed with %q: the mentioned session is ended", attempt, want)
		}
	}
	mu.Lock()
	tries := slices.Clone(reads)
	mu.Unlock()
	var took time.Duration
	if len(tries) > 0 {
		took = tries[len(tries)-1].Sub(tries[0])
	}
	if took > conversations.ListenerTakeoverWindowForTest {
		t.Fatalf("the comment mentioning %d ended sessions had its mentions make their listener tries over %v, want within %v: "+
			"each mention waited out its own %v take-over window one after another, so the wait grows with every "+
			"mention and the dispatch CLI's %v abort fires after the comment committed",
			len(ended), took, conversations.ListenerTakeoverWindowForTest, conversations.ListenerTakeoverWindowForTest, clientAbort)
	}
}

func receivedDuringTakeOver(
	t *testing.T, listener *apitest.TakeOverListener, tries *takeOverTries, handler http.Handler, database *store.Store,
	issueKey, route string, input map[string]any,
) (mentionSends, fanOuts int, attempts string) {
	t.Helper()
	body := map[string]any{"body": "@s1, please look at this.", "mentions": []map[string]any{{"target": "session:s1"}}}
	for field, value := range input {
		body[field] = value
	}
	listener.Play(apitest.TakeOverAnswer{Route: apitest.TakeOverRegistry, Answer: apitest.AnswerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)})
	created := apitest.DecodeMentionedComment(t, tries.Answer(t, apitest.PostMentionedCommentInBackground(t, handler, issueKey, body)))

	settled := settledCommentDeliveriesOn(t, database, created.ID, tries.clock, &listener.Calls)

	for _, send := range listener.Published() {
		if send.Target == "s1" {
			mentionSends++
		}
	}
	deliveries := apitest.EventDeliveries(t, database, "comment.created", created.ID)
	if len(deliveries) != 1 {
		t.Fatalf("comment.created events for %s = %#v, want one", created.ID, deliveries)
	}
	for _, topic := range deliveries[0].Destinations {
		if topic == contracts.LegacyAgentSubject("s1") {
			fanOuts++
		}
	}
	described := make([]string, 0, len(settled))
	for _, attempt := range settled {
		session := "<none>"
		if attempt.SessionID != nil {
			session = *attempt.SessionID
		}
		described = append(described, fmt.Sprintf("%s attempt %d %s to %s", attempt.Target, attempt.Attempt, attempt.State, session))
	}
	attempts = strings.Join(described, "; ")
	var pinned string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((
			select mention ->> 'session_id' from jsonb_array_elements(payload -> 'mentions') as mention
			where mention ->> 'target' = 'session:s1' limit 1
		), '')
		from events where type = 'comment.created' and payload ->> 'id' = $1
	`, created.ID).Scan(&pinned); err != nil {
		t.Fatalf("read the session the comment.created event's mention of s1 names: %v", err)
	}
	if pinned != "s1" {
		t.Fatalf("the comment.created event's mention of s1 names session %q while the mention's delivery is [%s], want s1: "+
			"the comment's write did not record the session its mention's target names, so the %s "+
			"route was decided as if the mention reached nobody", pinned, attempts, route)
	}
	return mentionSends, fanOuts, attempts
}

// A person's comment on an issue that session s1 claims and that has no route reaches s1 from the
// claimant route (the outbox's addClaimantRoute) unless the comment's mention of s1 delivered
// it. The mention's delivery intent is the first destination of the comment's event on s1's key,
// and the claimant's copy is decided behind it once the mention has settled (D4), so a mention
// that only lands after the listener take-over's retries still leaves s1 one copy
// (dispatch://INFRA-7343).
func TestACommentDuringAListenerTakeOverReachesTheClaimantOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Claimed take-over", "before")
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set claimed_by = '{"kind":"session","id":"s1"}'::jsonb, claimed_at = now() where key = $1
	`, issue.Key); err != nil {
		t.Fatalf("claim the issue for s1: %v", err)
	}

	mentionSends, fanOuts, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key, "claimant", nil)
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d claimant fan-out(s) "+
			"while the mention's delivery is [%s] - the claimant's copy is decided behind the mention's intent on "+
			"s1's key (D4), so it is skipped where the mention reached s1 and keyed by the failed mention where it did not",
			heard, mentionSends, fanOuts, attempts)
	}
}

// A person's reply on an ask's thread reaches every session that follows the ask - its asker s1
// here - from the follower route (the outbox's addFollowerRoutes) unless the reply's mention
// of s1 delivered it. The reply names the ask, not a comment to reply to, so it is in a thread with
// an agent even with no route, no reply_to, no anchor and no document; the follower's copy is
// decided behind the mention's intent on s1's key, as the claimant's is above (D4).
func TestAnAskReplyDuringAListenerTakeOverReachesTheFollowerOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask thread take-over", "before")
	askResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("s1 asks: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)

	mentionSends, fanOuts, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key, "follower",
		map[string]any{"ask_id": ask.ID})
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the reply %d times, want once: %d mention steer(s) and %d follower fan-out(s) "+
			"while the mention's delivery is [%s] - the follower's copy is decided behind the mention's intent on "+
			"s1's key (D4), so it is skipped where the mention reached s1 and keyed by the failed mention where it did not",
			heard, mentionSends, fanOuts, attempts)
	}
}

// A person's comment on an issue with no route and no session claimant reaches every session the
// issue's primary document credits - s1, which wrote it, here - from the primary document route
// (the outbox's addPrimaryDocumentAuthors) unless the comment's mention of s1 delivered it. A
// comment on the issue's conversation is on no document itself, so it must resolve its mentions
// through the take-over before it commits once the issue's primary document credits a session.
func TestACommentDuringAListenerTakeOverReachesThePrimaryDocumentAuthorOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Spec author take-over", "before")
	if _, err := database.Pool.Exec(context.Background(), `
		update artifacts set created_by = '{"kind":"session","id":"s1"}'::jsonb where id = $1
	`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("credit s1 with the issue's primary document: %v", err)
	}

	mentionSends, fanOuts, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key,
		"primary document author", nil)
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d primary document "+
			"author fan-out(s) while the mention's delivery is [%s] - the mention committed unresolved and retried "+
			"through the listener take-over after commit, so the author route found no mentioned session to leave "+
			"s1's copy to", heard, mentionSends, fanOuts, attempts)
	}
}

// A listener that holds the session in its registry and answers its sends "no live session" is a
// listener being replaced mid-send (retryableDeliveryFailure), so the relay tries the intent
// again while its next try would still start inside the take-over window, counted from the
// relay's first try of it (intentShouldRetry), and settles the attempt with the last try's
// answer. Those tries are the relay's, made after the comment's 201 and paced by the intent's
// own next_attempt_at on the database's clock, not by any timer of the server's, and the outbox
// publishes the session's own copy once it is failed. The server runs the window every
// deployment runs, on a fake clock the wait for the attempt moves through the window of every
// call the stand-in holds (settledCommentDeliveriesOn).
func TestAMentionWhoseSendsTheListenerRefusesSettlesFailedAfterTheTakeOverWindow(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	var mu sync.Mutex
	var sends []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			apitest.WriteSessionRecordAt(t, w, `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`, "s1", clock.Now())
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			mu.Lock()
			sends = append(sends, request.IdempotencyKey)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refused sends", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "@s1, the listener will refuse every send of this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" {
			t.Fatalf("the comment answered %#v, want its attempt pending: the mention is sent after the response", attempt)
		}
	}
	settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
	if len(settled) != 1 || settled[0].State != "failed" ||
		settled[0].Error == nil || *settled[0].Error != contracts.NoLiveSession+" s1" {
		t.Fatalf("the refused mention settled %#v, want attempt 1 failed with the listener's own answer", settled)
	}

	mu.Lock()
	tries := slices.Clone(sends)
	mu.Unlock()
	key := created.ID + ":session:s1:steer"
	if len(tries) < 2 || slices.ContainsFunc(tries, func(k string) bool { return k != key }) {
		t.Fatalf("the listener took sends %#v, want more than one, every one under the mention's key %q: a send "+
			"the listener answers \"no live session\" is tried again inside the take-over window", tries, key)
	}
	if intents := testserver.IntentsOf(t, database, created.ID); len(intents) != 1 ||
		intents[0].State != model.IntentFailed || intents[0].AttemptCount != len(tries)-1 {
		t.Fatalf("the mention's delivery intents = %#v, want the one that settled failed after the %d tries the "+
			"listener took", intents, len(tries))
	}
}
