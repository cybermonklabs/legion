//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// reviewedByS1 is an Envoy on which s1 holds the role reviewer.
func reviewedByS1(t *testing.T, calls *apitest.ListenerCalls) *envoytest.Envoy {
	t.Helper()
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"), envoytest.Live("s2", "reviewer", "steer"))
	listener.Hold("reviewer", "s1")
	listener.Around(calls.Took)
	return listener
}

// roleMentionSeen is how often the role's holder was asked for, how often s1 was looked up, and what was sent.
type roleMentionSeen struct {
	lookups, sessionReads int
	sent                  []envoytest.Send
}

// roleMentionSince is what listener has seen since before, whose zero value is its start.
func roleMentionSince(listener *envoytest.Envoy, before roleMentionSeen) roleMentionSeen {
	return roleMentionSeen{
		lookups:      listener.Calls(envoytest.AskRole, "") - before.lookups,
		sessionReads: listener.Calls(envoytest.AskPresent, "s1") + listener.Calls(envoytest.AskRead, "s1") - before.sessionReads,
		sent:         listener.Sends()[len(before.sent):],
	}
}

// TestInitialCommentDeliveryRechecksCapabilityAgainstCurrentRegistration proves the send of a
// fresh comment mention -- not just a later retry -- refuses when the target has lost the
// requested mode by the time it is sent. The write asks Envoy nothing and commits the
// mention's delivery intent, and the relay reads the registration when
// it sends, so what decides the send is the registration standing then, never one read inside
// the transaction that committed the attempt.
func TestInitialCommentDeliveryRechecksCapabilityAgainstCurrentRegistration(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(),
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Initial capability race", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Created while steer was advertised.",
		"mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "steer",
	}))
	listener.Set(envoytest.Live("s1", "planner"))
	testserver.RelaySeededIntents(t, served, database, comment.ID)
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("deliveries = %#v, want one", settled)
	}
	attempt := settled[0]
	if attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "session s1 (planner) does not advertise steer" || len(listener.Sends()) != 0 {
		t.Fatalf("the send reused a stale capability: sends=%#v attempt=%#v", listener.Sends(), attempt)
	}
}

// An Envoy that cannot answer whether a session lives is not an Envoy saying that session
// ended. The session's lookup fails here, as it does while the message bus is silent, and
// what the attempt records must be the failure's own reason: "no live session " is the prefix a
// mention's session pin is kept or dropped by (resolveMentionTarget in mention_target.go) and
// the text the dashboard prints, so wording an unanswered read that way would un-name a
// recipient that never went anywhere and tell a person to stop waiting on it.
//
// The relay tries such a failure again for a day before it records the attempt failed, so the test
// runs those retries out and reads the settled attempt: the server is on a fake clock that each
// wait moves through the window of every call the stand-in holds (relayOutOfItsRetriesOn,
// settledCommentDeliveriesOn), and the stand-in counts every call it serves, so no move cuts one
// short.
func TestMentionDuringAnUnanswerableRegistryReadIsNotRecordedAsNoLiveSession(t *testing.T) {
	t.Parallel()
	const busSilent = "envoy: the message bus did not answer: no responders available for request"
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	listener.Around(calls.Took)
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		if call.LooksUp("s1") {
			return envoytest.Unavailable(busSilent)
		}
		return nil
	})
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention while the bus is silent", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Does this reach you?", "mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "steer",
	}))
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(settled) != 1 || settled[0].Error == nil {
		t.Fatalf("deliveries = %#v, want one failed delivery", settled)
	}
	delivery := settled[0]
	if delivery.State != "failed" || len(listener.Sends()) != 0 {
		t.Fatalf("delivery during a silent bus = %#v sends=%#v, want a failure and no send", delivery, listener.Sends())
	}
	if failure := *delivery.Error; strings.HasPrefix(failure, contracts.NoLiveSession+" ") {
		t.Fatalf("delivery error = %q, want the failure's own reason, not an ended session", failure)
	} else if !strings.Contains(failure, busSilent) {
		t.Fatalf("delivery error = %q, want it to carry the reason %q", failure, busSilent)
	}
}

// A role whose holder missed its heartbeats still has that holder: the
// listener keeps the claim and answers the lookup with holder_state unresponsive, so the
// delivery resolves to that session and its frame is stored for it until it answers again.
// Asked without the selector, the same listener answers 404 holder_lapsed - the answer that
// used to drop the message - so this also pins the selector every lookup must send.
//
// A session that Envoy itself calls gone is the other half: an answer about it is not a live
// session, and its state says which.
func TestDeliveryResolvesAnUnresponsiveHolderAndRefusesAGoneOne(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t, envoytest.Session{
		ID: "s2", Title: "retired", Capabilities: []string{"steer"}, Unrecorded: true, LastSeen: 1600000000000, Probe: listenerwire.ResolvedGone,
	})
	listener.AnswerRole("reviewer", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include") != "unresponsive" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"role reviewer holder s1 lapsed","reason":"holder_lapsed","holder":"s1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"reviewer","holder_state":"unresponsive",` +
			`"last_seen":1700000000000,"capabilities":["steer"]}`))
	})
	held := clocktest.Held()
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct(envoy.WithClock(held)), Clock: held}, Lifetime: context.Background()})

	resolved := api.ServerResolveDeliveryTargetForTest(served,
		context.Background(), model.Route{Kind: "role", ID: "reviewer"}, "steer",
	)
	if conversations.DeliveryTargetResolveErrorForTest(&resolved) != "" {
		t.Fatalf("a role whose holder is unresponsive: refused %q, want it delivered and stored for that holder", conversations.DeliveryTargetResolveErrorForTest(&resolved))
	}
	if conversations.DeliveryTargetSessionIDForTest(&resolved) != "s1" || conversations.DeliveryTargetTitleForTest(&resolved) != "reviewer" {
		t.Fatalf("resolved %q (%q), want the unresponsive holder s1", conversations.DeliveryTargetSessionIDForTest(&resolved), conversations.DeliveryTargetTitleForTest(&resolved))
	}

	gone := api.ServerResolveDeliveryTargetForTest(served,
		context.Background(), model.Route{Kind: "session", ID: "s2"}, "steer",
	)
	if conversations.DeliveryTargetSessionIDForTest(&gone) != "s2" || conversations.DeliveryTargetResolveErrorForTest(&gone) != contracts.NoLiveSession+" s2" {
		t.Fatalf("a session that Envoy calls gone resolved %q with %q, want it refused as no live session", conversations.DeliveryTargetSessionIDForTest(&gone), conversations.DeliveryTargetResolveErrorForTest(&gone))
	}
}

// strandUntried leaves the intents of comment as a relay does that stopped after it had read the target and
// before it marked its try.
func strandUntried(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update delivery_intents set first_tried_at = null where post_id = $1`, comment); err != nil {
		t.Fatalf("take the mark of the try back: %v", err)
	}
	apitest.StrandIntentsOf(t, database, comment)
}

// A resend of a pending role mention's attempt keeps the holder its create-time resolution pinned:
// the relay rechecks that pinned session alone when it sends (mentionResolutionFor) - never the role
// again, so a holder that changed meanwhile is not sent that attempt.
func TestAResentRoleMentionKeepsTheCreateTimeHolder(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(fake)
	listener := reviewedByS1(t, &calls)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, fake)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pending role mention", "before")
	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set reviewer route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep this holder.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveriesOn(t, database, comment.ID, fake, &calls)
	resend := func() {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
			where comment_id = $1 and target = 'role:reviewer' and attempt = 1
		`, comment.ID); err != nil {
			t.Fatalf("restore the pending role delivery: %v", err)
		}
		strandUntried(t, database, comment.ID)
	}

	listener.Hold("reviewer", "s2")
	before := roleMentionSince(listener, roleMentionSeen{})
	resend()
	settled := settledCommentDeliveriesOn(t, database, comment.ID, fake, &calls)
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID == nil || *attempt.SessionID != "s1" ||
		attempt.State != "sent" {
		t.Fatalf("resent role attempt = %#v, want original-holder attempt 1", attempt)
	}
	if seen := roleMentionSince(listener, before); before.lookups != 1 || seen.lookups != 0 || seen.sessionReads != 1 || len(seen.sent) != 1 ||
		seen.sent[0].Session != "s1" {
		t.Fatalf("resent role attempt = lookups:%d session reads:%d sends:%#v, want the pin rechecked once, no role re-resolution and no s2 delivery",
			before.lookups+seen.lookups, seen.sessionReads, seen.sent)
	}

	listener.Forget("s1")
	before = roleMentionSince(listener, roleMentionSeen{})
	resend()
	settled = settledCommentDeliveriesOn(t, database, comment.ID, fake, &calls)
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID == nil || *attempt.SessionID != "s1" ||
		attempt.State != "failed" || attempt.Error == nil || *attempt.Error != contracts.NoLiveSession+" s1" {
		t.Fatalf("resend to an absent original holder = %#v, want the pin kept on a failed no-live-session attempt", attempt)
	}
	if seen := roleMentionSince(listener, before); seen.lookups != 0 || seen.sessionReads < 1 || len(seen.sent) != 0 {
		t.Fatalf("resend to an absent original holder = lookups:%d session reads:%d sends:%#v, want the pin rechecked on each try, no role re-resolution and no send attempt",
			seen.lookups, seen.sessionReads, seen.sent)
	}
}

// TestStrandedAttemptResentDuringAListenerOutageKeepsThePinAndAcceptsTheReply: a stranded
// attempt already pinned to its recipient is sent again while Envoy cannot answer whether
// that recipient still lives, so the recheck behind the resend fails.
// recordCommentIntentResolution must not un-name the session holding the frame just because
// the recheck came back empty - that recheck can only report the same session or nothing, and
// an Envoy that is away says nothing of the session. Overwriting the
// row's session_id unconditionally with the recheck's result would lock the recipient out of the
// reply for the life of the comment: this attempt settles "failed" right here.
//
// The recheck gets no answer, which the relay tries again through the
// take-over window before it settles: the server runs on a fake clock the test moves through each
// backoff of that window, and the stand-in counts every call it serves, so no move cuts one short.
// Every other request is answered at once, with the fake standing still.
func TestStrandedAttemptResentDuringAListenerOutageKeepsThePinAndAcceptsTheReply(t *testing.T) {
	t.Parallel()
	var registryUnavailable atomic.Bool
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	listener.Around(calls.Took)
	listener.Before(func(context.Context, envoytest.Call) error {
		if registryUnavailable.Load() {
			return envoytest.Unavailable("no Envoy answers")
		}
		return nil
	})
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stranded retry during a listener outage", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Attempt 1 goes out fine.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.SettledCommentDeliveries(t, database, comment.ID)

	if _, err := database.Pool.Exec(context.Background(), `
		with stranded as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
			values ($1, 'session:s1', 2, 'steer', 's1', 'pending', null)
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id)
		select post_kind, post_id, target, 2, event_id, event_owner, event_seq, addressee, reason, delivery, $2
		from delivery_intents where post_kind = 'comment' and post_id = $1 and attempt = 1
	`, comment.ID, model.CommentMentionIdempotencyKey(comment.ID, "session:s1", "steer", 2)); err != nil {
		t.Fatalf("strand attempt 2 pinned to s1: %v", err)
	}

	registryUnavailable.Store(true)
	apitest.StrandIntentsOf(t, database, comment.ID)
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(settled) != 2 || settled[1].Attempt != 2 || settled[1].State != "failed" ||
		settled[1].SessionID == nil || *settled[1].SessionID != "s1" {
		t.Fatalf("attempt settled during the outage = %#v, want the pin kept on a failed attempt", settled)
	}

	if receipts, row := apitest.CommentDeliveryReceipts(t, database, comment.ID, "session:s1", 2),
		apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2); receipts != row {
		t.Fatalf("attempt 2 receipts = %q, want the one receipt %q its row owes", receipts, row)
	}

	registryUnavailable.Store(false)
	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2,
		"target": "session:s1", "body": "It reached me before the outage.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the recipient's reply after an outage-failed recheck: status=%d body=%s", reply.Code, reply.Body.String())
	}
}

// TestStrandedRoleAttemptResentDuringAnOutageKeepsThePinAndTheFirstReply: a
// role mention's attempt is already pinned to the session that held the role when it was
// resolved, and it is sent again after the role has since moved to a different holder while that
// pinned session is briefly unreachable, so the resend's recheck of the pin fails without ever
// consulting the role. recordCommentIntentResolution must keep the original recipient - the same
// rule the message path already gets from recordPendingMessageDelivery's coalesce
// (commentRelay.prepare and messageRelay.prepare: a resumed attempt keeps
// its recipient, and only whether that recipient can still receive the mode is re-derived) -
// rather than treat a failed recheck as grounds to re-resolve the role and hand the attempt to
// whoever holds it now: the original recipient is who the listener's key names. The role's new
// holder, live, may answer an attempt sent for the role (lookUpRoleHolderReply), and since the
// original recipient answered first, its reply is the attempt's reply and the new holder's is
// answered with it.
//
// The recheck's "no live session" is a listener take-over's answer, which the relay tries again
// through the take-over window before it settles: the server runs on a fake clock the test moves
// through each backoff of that window, and the stand-in counts every call it serves, so no move
// cuts one short. Every other request is answered at once, with the fake standing still.
func TestStrandedRoleAttemptResentDuringAnOutageKeepsThePinAndTheFirstReply(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls apitest.ListenerCalls
	calls.On(clock)
	listener := reviewedByS1(t, &calls)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Role mention outlives a listener outage", "before")
	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set reviewer route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep this holder through an outage.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	testserver.SettledCommentDeliveries(t, database, comment.ID)

	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = now() - interval '5 minutes'
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 1 pinned to s1: %v", err)
	}

	listener.Hold("reviewer", "s2")
	listener.Forget("s1")
	before := roleMentionSince(listener, roleMentionSeen{})
	apitest.StrandIntentsOf(t, database, comment.ID)
	testserver.AgeAttemptPastTheRoleHolderWait(t, database, "comment_deliveries", "comment_id", comment.ID)
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(settled) != 1 || settled[0].Attempt != 1 || settled[0].State != "failed" ||
		settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("attempt settled during the outage = %#v, want the pin on s1 kept", settled)
	}
	if seen := roleMentionSince(listener, before); seen.lookups != 0 || seen.sessionReads < 1 || len(seen.sent) != 0 {
		t.Fatalf("resend during the outage = lookups:%d session reads:%d sends:%#v, want the pin rechecked directly on each try and no send attempted",
			seen.lookups, seen.sessionReads, seen.sent)
	}

	row := apitest.CommentAttemptRow(t, database, comment.ID, "role:reviewer", 1)
	if receipts := apitest.CommentDeliveryReceipts(t, database, comment.ID, "role:reviewer", 1); receipts != "sent///s1 | "+row {
		t.Fatalf("attempt 1 receipts = %q, want the creation receipt and the one %q the outage settle owes", receipts, row)
	}

	original := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1,
		"target": "role:reviewer", "body": "It reached me before the outage.",
	})
	if original.Code != http.StatusCreated {
		t.Fatalf("the original holder's reply after the outage: status=%d body=%s", original.Code, original.Body.String())
	}
	first := apitest.DecodeBody[apitest.MentionedCommentRead](t, original)
	second := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1,
		"target": "role:reviewer", "body": "I hold the role now.",
	})
	if second.Code != http.StatusOK || apitest.DecodeBody[apitest.MentionedCommentRead](t, second).ID != first.ID {
		t.Fatalf("the new holder's reply after the first: status=%d body=%s, want 200 with the first reply %s", second.Code, second.Body.String(), first.ID)
	}
}

// TestAResentMentionRechecksCapabilityAgainstCurrentRegistration proves a resend of a still-pending
// attempt refuses when the pinned session has since lost the requested delivery mode. The comment
// is created while s1 advertises steer and the attempt is left pending; before the relay sends it
// again, s1's live registration drops steer. The attempt records the refusal a fresh send would,
// not a stale "sent" from a capability check that ran before the session's registration changed.
func TestAResentMentionRechecksCapabilityAgainstCurrentRegistration(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pending mention capability drift", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Created while steer was advertised.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "steer",
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("initial delivery = %#v, want sent", settled)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore pending delivery: %v", err)
	}
	listener.Set(envoytest.Live("s1", "planner"))
	before := len(listener.Sends())
	apitest.StrandIntentsOf(t, database, comment.ID)
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the comment's attempts = %#v, want its one", settled)
	}
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "session s1 (planner) does not advertise steer" || len(listener.Sends()) != before {
		t.Fatalf("resend reused a stale capability: sends=%#v attempt=%#v", listener.Sends()[before:], attempt)
	}
}

// An attempt that already carries a resolution keeps it when the relay sends it again
// (mentionResolutionFor): the routing decision of an attempt number stays fixed, so a role that found
// a holder between the first try and this one is not resolved again under that number, and the
// attempt settles with the error its first resolution recorded.
func TestAResentUnresolvedMentionKeepsTheOriginalError(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pending unresolved mention", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep the original resolution error.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].Error == nil ||
		*settled[0].Error != "no holder for role reviewer" {
		t.Fatalf("initial unresolved delivery = %#v", settled)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore pending unresolved delivery: %v", err)
	}
	listener.Set(envoytest.Live("s2", "replacement", "steer"))
	listener.Hold("reviewer", "s2")
	strandUntried(t, database, comment.ID)
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the comment's attempts = %#v, want its one", settled)
	}
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID != nil ||
		attempt.Delivery != "steer" || attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "no holder for role reviewer" {
		t.Fatalf("resend of an unresolved attempt = %#v, want the original failed resolution", attempt)
	}
	if roleLookups := listener.Calls(envoytest.AskRole, ""); roleLookups != 1 || len(listener.Sends()) != 0 {
		t.Fatalf("resend of an unresolved attempt = lookups:%d sends:%#v, want no fresh decisions or sends", roleLookups, listener.Sends())
	}
}
