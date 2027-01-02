//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sessionPersonRig struct {
	rig      *testserver.BrokerTokenRig
	caller   *testserver.BrokerCaller
	token    string
	key      string
	artifact string
}

func newSessionPersonRig(t *testing.T) sessionPersonRig {
	t.Helper()
	return newSessionPersonRigOn(t, testserver.TestServerOptions{})
}

func newSessionPersonRigOn(t *testing.T, serving testserver.TestServerOptions, options ...func(*ciphertoken.Options)) sessionPersonRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, serving, options...)
	caller := testserver.NewBrokerCaller(t)
	const token = "alices-session-broker-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "OWN", "A session's person", "A spec")
	claimed := apitest.WantStatus(t, "alice's session claims "+issue.Key+" with its broker token",
		rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", token, map[string]any{})), http.StatusOK)
	if held := apitest.DecodeBody[apitest.ClaimedIssue](t, claimed).Claim; held == nil || held.Actor.ID != apitest.BrokerTestSession {
		t.Fatalf("the claim = %+v, want %s's", held, apitest.BrokerTestSession)
	}
	return sessionPersonRig{rig: rig, caller: caller, token: token, key: issue.Key, artifact: issue.PrimaryArtifactID}
}

func (p sessionPersonRig) tokens(t *testing.T, scopes []string) (bob, alice apitest.AgentTokenResponse) {
	t.Helper()
	bob = apitest.MintPersonalToken(t, p.rig.Handler, apitest.SessionPersonOther, "bobs token", scopes)
	alice = apitest.MintPersonalToken(t, p.rig.Handler, apitest.BrokerTestPerson, "alices other machine", scopes)
	return bob, alice
}

func (p sessionPersonRig) commentAs(t *testing.T, token, session string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.AgentRequest(t, p.rig.Handler, http.MethodPost, "/api/v1/issues/"+p.key+"/comments",
		map[string]any{"body": "Written as the session.", "actor": apitest.NamedSession(session)}, token)
}

func (p sessionPersonRig) proves(t *testing.T, who string, caller *testserver.BrokerCaller, token string) {
	t.Helper()
	apitest.WantStatus(t, who+"'s broker token proves the session",
		p.rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)), http.StatusOK)
}

func (p sessionPersonRig) claimHolder(t *testing.T) string {
	t.Helper()
	read := apitest.WantStatus(t, "read "+p.key,
		apitest.DispatchRequest(t, p.rig.Handler, http.MethodGet, "/api/v1/issues/"+p.key, nil, apitest.BrokerTestPerson), http.StatusOK)
	if claim := apitest.DecodeBody[apitest.ClaimedIssue](t, read).Claim; claim != nil {
		return claim.Actor.ID
	}
	return ""
}

// TestAPersonalTokenNamesOnlyASessionOfItsOwnPerson: bob's agent token, which holds no scope,
// releases a claim only as the session it names. Naming alice's session, which her broker token
// proved, it is refused, and her claim stands. alice's own token, from another of her machines,
// names the same session and is taken. A session no broker token proved is named by bob's token as
// before.
func TestAPersonalTokenNamesOnlyASessionOfItsOwnPerson(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	bob, alice := p.tokens(t, []string{})
	release := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, p.rig.Handler, http.MethodDelete, "/api/v1/issues/"+p.key+"/claim",
			map[string]any{"actor": apitest.NamedSession(apitest.BrokerTestSession)}, token)
	}

	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token releases the claim of alice's session by naming it", release(bob.Token))
	if holder := p.claimHolder(t); holder != apitest.BrokerTestSession {
		t.Fatalf("after bob's refused release the claim names %q, want %s", holder, apitest.BrokerTestSession)
	}
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token comments as alice's session", p.commentAs(t, bob.Token, apitest.BrokerTestSession))
	apitest.WantStatus(t, "bob's token comments as a session no broker token proved", p.commentAs(t, bob.Token, apitest.SessionPersonUnprovedID), http.StatusCreated)

	apitest.WantStatus(t, "alice's token comments as her own session", p.commentAs(t, alice.Token, apitest.BrokerTestSession), http.StatusCreated)
	apitest.WantStatus(t, "alice's token releases her own session's claim", release(alice.Token), http.StatusOK)
	if holder := p.claimHolder(t); holder != "" {
		t.Fatalf("after alice's release the claim names %q, want none", holder)
	}
}

// TestAPersonsTokenActsForNoSessionOfAnotherPerson: a token holding the person scope acts as its
// person, and the session it names in `?session=` or in the body's actor is the agent that acted
// for them. bob's token may not name alice's session there, on an ask's answer (`?session=`) or a
// document review (the body's actor), and alice's own token, from another of her machines, may.
// bob's token names a session no broker token proved as before.
func TestAPersonsTokenActsForNoSessionOfAnotherPerson(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.Handler
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	bob, alice := p.tokens(t, scopes)

	asked := testserver.OpenAskAs(t, handler, p.key, "session-asking", "Which option, for alice's session?")
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token answers naming alice's session in ?session=",
		apitest.AnswerAsToken(t, handler, asked, bob.Token, apitest.BrokerTestSession, map[string]any{"selected": []string{"Yes"}}))
	apitest.WantStatus(t, "alice's token answers naming her own session",
		apitest.AnswerAsToken(t, handler, asked, alice.Token, apitest.BrokerTestSession, map[string]any{"selected": []string{"Yes"}}), http.StatusOK)
	apitest.RequireActingToken(t, "alice's stored answer", apitest.StoredAskAnswer(t, p.rig.Database, asked).Act, apitest.BrokerTestSession, alice,
		model.ScopePerson, model.ScopeApprove)
	other := testserver.OpenAskAs(t, handler, p.key, "session-asking", "Which option, for a session no broker token proved?")
	apitest.WantStatus(t, "bob's token answers naming a session no broker token proved",
		apitest.AnswerAsToken(t, handler, other, bob.Token, apitest.SessionPersonUnprovedID, map[string]any{"selected": []string{"No"}}), http.StatusOK)

	reviews := "/api/v1/artifacts/" + p.artifact + "/reviews"
	review := map[string]any{"state": "approved", "actor": apitest.NamedSession(apitest.BrokerTestSession)}
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token reviews naming alice's session in the body",
		apitest.AgentRequest(t, handler, http.MethodPost, reviews, review, bob.Token))
	reviewed := apitest.WantStatus(t, "alice's token reviews naming her own session in the body",
		apitest.AgentRequest(t, handler, http.MethodPost, reviews, review, alice.Token), http.StatusCreated)
	apitest.RequireActingToken(t, "alice's review", apitest.DecodeBody[model.ArtifactReview](t, reviewed).Actor.Act, apitest.BrokerTestSession, alice,
		model.ScopePerson, model.ScopeApprove)
}

func TestAPersonsTokenWritesNoAskAsASessionOfAnotherPerson(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.Handler
	bob, alice := p.tokens(t, []string{model.ScopePerson, model.ScopeApprove})
	stored := func() string {
		t.Helper()
		var rows string
		if err := p.rig.Database.Pool.QueryRow(context.Background(), `
			select jsonb_build_object(
				'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
				'followers', (select jsonb_agg(to_jsonb(f) order by to_jsonb(f)::text) from ask_followers f))::text
		`).Scan(&rows); err != nil {
			t.Fatalf("read the stored asks: %v", err)
		}
		return rows
	}

	const ask, inV2 = "/api/v1/asks/{ask}", "/api/v2/asks/{ask}"
	for _, write := range []struct {
		what, method, path string
		body               map[string]any
		taken              int
	}{
		{"an answer", http.MethodPost, ask + "/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK},
		{"an answer in /api/v2", http.MethodPut, inV2 + "/state", map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK},
		{"a decline", http.MethodPost, ask + "/decline", map[string]any{}, http.StatusOK},
		{"a decline in /api/v2", http.MethodPut, inV2 + "/state", map[string]any{"state": "declined"}, http.StatusOK},
		{"a resolution", http.MethodPost, ask + "/resolve", map[string]any{"kind": "resolved", "reason": "Settled."}, http.StatusOK},
		{"a resolution in /api/v2", http.MethodPut, inV2 + "/state", map[string]any{"state": "resolved", "reason": "Settled."}, http.StatusOK},
		{"a reword", http.MethodPatch, ask, map[string]any{"question": "Which option now?"}, http.StatusOK},
		{"a reword in /api/v2", http.MethodPatch, inV2, map[string]any{"question": "Which option now?"}, http.StatusOK},
		{"a new ask", http.MethodPost, "/api/v1/issues/" + p.key + "/asks", map[string]any{"question": "And this?"}, http.StatusCreated},
		{"a new ask in /api/v2", http.MethodPost, "/api/v2/issues/" + p.key + "/asks", map[string]any{"question": "And this?"}, http.StatusCreated},
		{"a follow of another session", http.MethodPut, ask + "/followers/" + apitest.SessionPersonUnprovedID, map[string]any{}, http.StatusNoContent},
	} {
		t.Run(write.what, func(t *testing.T) {
			path := strings.ReplaceAll(write.path, "{ask}", testserver.OpenAskAs(t, handler, p.key, "session-asking", "Which option?"))
			write.body["actor"] = apitest.NamedSession(apitest.BrokerTestSession)
			before := stored()
			apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token, "+write.what+" naming alice's session in the body",
				apitest.AgentRequest(t, handler, write.method, path, write.body, bob.Token))
			if after := stored(); after != before {
				t.Fatalf("bob's refused %s changed the stored asks from %s to %s", write.what, before, after)
			}
			apitest.WantStatus(t, "alice's token, "+write.what+" naming her own session in the body",
				apitest.AgentRequest(t, handler, write.method, path, write.body, alice.Token), write.taken)
		})
	}
}

// TestAPersonsTokenChangesNoFollowOrSubscriptionOfAnotherPersonsSession: the follower and
// subscriber routes name the session they change in the path, and a credential holding the person
// scope may change it for a session other than its own. bob's token may not, for a session alice's
// broker token proved: a follow of an ask, in /api/v1 and /api/v2, its unfollow, a follow of a
// comment thread and a request to remove the session's subscription to an issue and to a document
// are each refused, and alice's own token, from another of her machines, is taken on each.
func TestAPersonsTokenChangesNoFollowOrSubscriptionOfAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	handler := p.rig.Handler
	bob, alice := p.tokens(t, []string{model.ScopePerson})
	asked := testserver.OpenAskAs(t, handler, p.key, "session-asking", "Follow?")
	thread := apitest.WantStatus(t, "alice's session comments", p.rig.Serve(p.caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+p.key+"/comments", p.token,
		map[string]any{"body": "A thread alice's session started."})), http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, thread).ID
	document := testserver.CreateProjectDocument(t, handler, "OWN", "Design notes", "# Design notes\n")
	listener.Mu.Lock()
	listener.Interests[apitest.BrokerTestSession] = []string{
		"notifications.dispatch.issue." + p.key + ".>",
		"notifications.dispatch.document." + document.Project + "." + document.Slug + ".>",
	}
	listener.Mu.Unlock()
	unsubscribed := func() int {
		listener.Mu.Lock()
		defer listener.Mu.Unlock()
		return len(listener.Calls)
	}

	for _, change := range []struct {
		what, method, path string
		taken              int
	}{
		{"a follow of an ask", http.MethodPut, "/api/v1/asks/" + asked + "/followers/" + apitest.BrokerTestSession, http.StatusNoContent},
		{"an unfollow of an ask", http.MethodDelete, "/api/v1/asks/" + asked + "/followers/" + apitest.BrokerTestSession, http.StatusNoContent},
		{"a follow of an ask in /api/v2", http.MethodPut, "/api/v2/asks/" + asked + "/followers/" + apitest.BrokerTestSession, http.StatusOK},
		{"an unfollow of an ask in /api/v2", http.MethodDelete, "/api/v2/asks/" + asked + "/followers/" + apitest.BrokerTestSession, http.StatusNoContent},
		{"a follow of a comment thread", http.MethodPut, "/api/v1/comments/" + comment + "/followers/" + apitest.BrokerTestSession, http.StatusNoContent},
		{"a follow of a comment thread in /api/v2", http.MethodPut, "/api/v2/comments/" + comment + "/followers/" + apitest.BrokerTestSession, http.StatusOK},
		{"a request to remove an issue subscription", http.MethodDelete, "/api/v2/issues/" + p.key + "/subscribers/" + apitest.BrokerTestSession, http.StatusAccepted},
		{"a request to remove a document subscription", http.MethodDelete, "/api/v2/artifacts/" + document.ID + "/subscribers/" + apitest.BrokerTestSession, http.StatusAccepted},
	} {
		before, calls := testserver.ReadAskFollowers(t, handler, asked), unsubscribed()
		apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token, "+change.what+" of alice's session",
			apitest.AgentRequest(t, handler, change.method, change.path, nil, bob.Token))
		if after := testserver.ReadAskFollowers(t, handler, asked); !slices.Equal(after, before) {
			t.Fatalf("bob's refused %s changed the ask's followers from %v to %v", change.what, before, after)
		}
		if after := unsubscribed(); after != calls {
			t.Fatalf("bob's refused %s asked the Envoy listener to unsubscribe %d times, want none", change.what, after-calls)
		}
		apitest.WantStatus(t, "alice's token, "+change.what+" of her own session",
			apitest.AgentRequest(t, handler, change.method, change.path, nil, alice.Token), change.taken)
	}
}

// TestAPersonalTokenListsNoUnsubscribeRequestsOfAnotherPersonsSession: the open unsubscribe
// requests of a session are read by naming the session in the path, which a personal token proves
// nothing about. bob's token is refused the list of a session alice's broker token proved, and
// alice's own token reads it.
func TestAPersonalTokenListsNoUnsubscribeRequestsOfAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	bob, alice := p.tokens(t, nil)
	path := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests"
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token, the unsubscribe requests of alice's session",
		apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, path, nil, bob.Token))
	apitest.WantStatus(t, "alice's token, the unsubscribe requests of her own session",
		apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, path, nil, alice.Token), http.StatusOK)
}

func (p sessionPersonRig) brokerSays(token string, caller *testserver.BrokerCaller, person, session string, heldByAnother bool) {
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.SessionHeldByAnother = person, session, heldByAnother
	p.rig.Broker.Says(token, answer)
}

// TestAnEarlierPersonsTokenLeavesTheSessionWithItsNewPerson: a token keeps the person that it, or
// the grant it was made from, was given, also after the broker gives its session's name to another
// person. A request with such a token leaves the session with the person who holds the name: where
// the answer Dispatch kept for it is older than the handover, where the token was made after it,
// from a grant of before, and where the session went back and forth. Alice and bob each get it with
// the first request after the broker gave them the name, also where the answer kept for her token is
// older than that.
func TestAnEarlierPersonsTokenLeavesTheSessionWithItsNewPerson(t *testing.T) {
	t.Parallel()
	started := time.Now()
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{}, func(options *ciphertoken.Options) {
		options.Now = func() time.Time { return started }
	})
	bob, alice := p.tokens(t, []string{})
	bobsCaller := testserver.NewBrokerCaller(t)
	const bobs, fromGrant = "bobs-token-after-the-handover", "alices-token-from-a-grant-of-before-it"
	brokerSays := func(alices, bobsHeldByAnother bool) {
		for _, token := range []string{p.token, fromGrant} {
			p.brokerSays(token, p.caller, apitest.BrokerTestPerson, apitest.BrokerTestSession, alices)
		}
		p.brokerSays(bobs, bobsCaller, apitest.SessionPersonOther, apitest.BrokerTestSession, bobsHeldByAnother)
	}
	isBobs := func(after string) {
		t.Helper()
		apitest.WantStatus(t, "after "+after+" bob's token names the session", p.commentAs(t, bob.Token, apitest.BrokerTestSession), http.StatusCreated)
		apitest.RequireSessionOfAnotherPersonRefused(t, "after "+after+" alice's token names the session", p.commentAs(t, alice.Token, apitest.BrokerTestSession))
	}
	isAlices := func(after string) {
		t.Helper()
		apitest.WantStatus(t, "after "+after+" alice's token names the session", p.commentAs(t, alice.Token, apitest.BrokerTestSession), http.StatusCreated)
		apitest.RequireSessionOfAnotherPersonRefused(t, "after "+after+" bob's token names the session", p.commentAs(t, bob.Token, apitest.BrokerTestSession))
	}

	p.proves(t, "alice", p.caller, p.token)
	brokerSays(true, false)
	p.proves(t, "bob", bobsCaller, bobs)
	isBobs("the handover")
	asked := p.rig.Broker.Count()
	p.proves(t, "alice", p.caller, p.token)
	isBobs("a request with alice's token of before the handover, whose kept answer is older than it")
	if asked = p.rig.Broker.Count() - asked; asked != 1 {
		t.Errorf("the broker was asked %d times about alice's earlier token, want once", asked)
	}
	p.proves(t, "alice", p.caller, fromGrant)
	isBobs("a request with alice's token from a grant of before the handover")

	brokerSays(false, true)
	p.proves(t, "alice", p.caller, fromGrant)
	isAlices("the handover back, whose kept answer is older than it")
	p.proves(t, "bob", bobsCaller, bobs)
	isAlices("a request with bob's token of before the handover back")
}

// TestATokenIsRefusedWhereTheBrokerDoesNotSayWhoHoldsItsSession: Dispatch asks the broker who holds
// a session's name before it gives the session to another person. With no answer it refuses the
// request and records nobody.
func TestATokenIsRefusedWhereTheBrokerDoesNotSayWhoHoldsItsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	bob, _ := p.tokens(t, []string{})
	bobsCaller := testserver.NewBrokerCaller(t)
	const bobs, alices = "bobs-token-of-the-session", "alices-token-of-the-session"
	const session = "a-session-that-went-to-bob"
	p.brokerSays(bobs, bobsCaller, apitest.SessionPersonOther, session, false)
	p.brokerSays(alices, p.caller, apitest.BrokerTestPerson, session, false)
	p.proves(t, "alice", p.caller, alices)
	p.proves(t, "bob", bobsCaller, bobs)
	ties := func() int64 {
		t.Helper()
		return apitest.CountRows(t, p.rig.Database, `select count(*) from session_owners where session_id = $1`, session)
	}
	before := ties()
	p.rig.Broker.Answers(alices, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
	refused := p.rig.Serve(p.caller.Presenting(t, http.MethodGet, "/api/v1/whoami", alices, nil))
	if refused.Code != http.StatusServiceUnavailable {
		t.Errorf("alice's request with no answer from the broker = %d %s, want 503", refused.Code, refused.Body)
	}
	if after := ties(); after != before {
		t.Errorf("the refused request changed the session's ties from %d to %d", before, after)
	}
	apitest.WantStatus(t, "bob's token names the session that is still his", p.commentAs(t, bob.Token, session), http.StatusCreated)
}

// TestATieAnotherProcessWroteMakesThisOneTieAgain: Dispatch runs more than one process, and each
// remembers the sessions it tied (recordSessionToken), so that a session's later requests write
// nothing. Another process ties alice's session to bob, here access.TieSession called directly,
// which announces the tie on events.SessionAccessChannel. This process then forgets what it
// remembered of that session, so alice's next proof here ties the session to her again, and her personal token
// names it. A process that kept remembering would skip that tie, and the session would stay bob's.
func TestATieAnotherProcessWroteMakesThisOneTieAgain(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{Relay: true})
	alice := apitest.MintPersonalToken(t, p.rig.Handler, apitest.BrokerTestPerson, "alices other machine", []string{})
	remembered := func() bool {
		records := &p.rig.Served.SessionRecords
		core.SessionRecordsMuForTest(records).Lock()
		defer core.SessionRecordsMuForTest(records).Unlock()
		_, held := core.SessionRecordsItemsForTest(records)[apitest.BrokerTestSession]
		return held
	}
	testwait.Eventually(t, "this process remembers the session alice's broker token proved", func() bool {
		p.proves(t, "alice", p.caller, p.token)
		return remembered()
	})

	if _, err := access.TieSession(t.Context(), p.rig.Database.Pool, apitest.BrokerTestSession, apitest.SessionPersonOther, access.ProofHeld); err != nil {
		t.Fatalf("another process ties the session to bob: %v", err)
	}
	apitest.RequireSessionOfAnotherPersonRefused(t, "alice's token names the session another process tied to bob last", p.commentAs(t, alice.Token, apitest.BrokerTestSession))
	testwait.Eventually(t, "this process forgets the session it tied, once another process announces a tie of it", func() bool {
		return !remembered()
	})
	p.proves(t, "alice", p.caller, p.token)
	apitest.WantStatus(t, "alice's token names the session her broker token proved last, here", p.commentAs(t, alice.Token, apitest.BrokerTestSession), http.StatusCreated)
}

// TestAnotherSessionsFirstUseLeavesThisOneRemembered: each first use and each new tie announces its session to every
// process. A process forgets that session alone, so the next request of a session it remembers still writes nothing.
func TestAnotherSessionsFirstUseLeavesThisOneRemembered(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{Relay: true, Tracer: trace})
	records := &p.rig.Served.SessionRecords
	remembered := func(session string) bool {
		core.SessionRecordsMuForTest(records).Lock()
		defer core.SessionRecordsMuForTest(records).Unlock()
		_, held := core.SessionRecordsItemsForTest(records)[session]
		return held
	}
	writes := func() []string {
		t.Helper()
		trace.Take()
		request := p.caller.Presenting(t, http.MethodGet, "/api/v2/me", p.token, nil)
		apitest.WantStatus(t, "alice's session reads who it is",
			p.rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))), http.StatusOK)
		var tables []string
		for _, statement := range trace.Take() {
			if into := sessionWrite.FindStringSubmatch(statement.Sql); into != nil {
				tables = append(tables, into[1])
			}
		}
		slices.Sort(tables)
		return slices.Compact(tables)
	}
	anotherProcessRecords := func(session string, ties bool) {
		t.Helper()
		core.SessionRecordsMuForTest(records).Lock()
		core.SessionRecordsRememberForTest(records, session)
		core.SessionRecordsMuForTest(records).Unlock()
		tx, err := p.rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the other process's transaction: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if _, err := store.RecordSessionUse(t.Context(), tx, store.SessionUse{Session: session, Person: apitest.SessionPersonOther}); err != nil {
			t.Fatalf("another process records the first use of %s: %v", session, err)
		}
		if ties {
			if _, err := access.TieSessionIn(t.Context(), tx, session, apitest.SessionPersonOther, access.ProofHeld); err != nil {
				t.Fatalf("another process ties %s: %v", session, err)
			}
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit what the other process wrote of %s: %v", session, err)
		}
		testwait.Eventually(t, "this process hears of "+session, func() bool { return !remembered(session) })
	}

	records.Forget()
	if got, want := writes(), []string{"agent_sessions", "session_owners"}; !slices.Equal(got, want) {
		t.Fatalf("a request of a session this process does not remember writes %q, want %q", got, want)
	}
	anotherProcessRecords("01a28a04-a90d-79d8-b84e-000000000001", true)
	writes()
	if got := writes(); got != nil {
		t.Fatalf("a request of a session this process remembers writes %q, want nothing", got)
	}
	for session, ties := range map[string]bool{"01a28a04-a90d-79d8-b84e-000000000002": false, "01a28a04-a90d-79d8-b84e-000000000003": true} {
		anotherProcessRecords(session, ties)
		if !remembered(apitest.BrokerTestSession) {
			t.Errorf("the first use of another session, tied to its person %t, made this process forget alice's session", ties)
		}
		if got := writes(); got != nil {
			t.Errorf("after the first use of another session, tied to its person %t, the next request of alice's session writes %q, want nothing", ties, got)
		}
	}

	if _, err := p.rig.Database.Pool.Exec(t.Context(), `select pg_notify($1, '')`, events.SessionAccessChannel); err != nil {
		t.Fatalf("announce as a process of the release before does: %v", err)
	}
	testwait.Eventually(t, "this process forgets every session at a message that names none", func() bool { return !remembered(apitest.BrokerTestSession) })
}

var sessionWrite = regexp.MustCompile(`insert into (?:public\.)?(agent_sessions|session_owners)\b`)

// TestATieWrittenAcrossAForgetIsNotRemembered: a proof ties its session under the person's lock and
// the session's (access.TieSession), and waits there while another writer holds either. A tie
// another process announces meanwhile makes this process forget the session (SessionRecords.Write). The waiting proof read what this process remembered before that, and its
// tie may stand behind the one the other process wrote, so this process does not remember it and
// the session's next proof ties it again. A proof that no forget crossed is remembered.
func TestATieWrittenAcrossAForgetIsNotRemembered(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	records := &p.rig.Served.SessionRecords
	remembered := func() bool {
		core.SessionRecordsMuForTest(records).Lock()
		defer core.SessionRecordsMuForTest(records).Unlock()
		_, held := core.SessionRecordsItemsForTest(records)[apitest.BrokerTestSession]
		return held
	}
	proof := ciphertoken.Caller{Session: apitest.BrokerTestSession, Person: apitest.BrokerTestPerson}
	presented := p.caller.Presenting(t, http.MethodGet, "/api/v1/whoami", p.token, nil)
	records.Forget()
	holder, err := p.rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := advisorystore.LockSessionOwners([]string{apitest.BrokerTestPerson}).Exec(t.Context(), holder); err != nil {
		t.Fatalf("hold alice's lock: %v", err)
	}
	tied := make(chan error, 1)
	go func() {
		tied <- core.ServerRecordSessionTokenForTest(p.rig.Served.Server, presented.WithContext(context.WithoutCancel(t.Context())), proof)
	}()
	testwait.Eventually(t, "the proof waits on alice's lock", func() bool {
		select {
		case err := <-tied:
			t.Fatalf("the proof answered %v before it queued behind alice's lock", err)
		default:
		}
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatalf("read whether the proof waits: %v", err)
		}
		return waiting > 0
	})
	records.Forget()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release alice's lock: %v", err)
	}
	if err := testwait.Receive(t, "the waiting proof's tie", tied); err != nil {
		t.Fatalf("the waiting proof ties the session: %v", err)
	}
	if remembered() {
		t.Fatal("this process remembers the tie a proof wrote across a forget; want the next proof to tie the session again")
	}
	if err := core.ServerRecordSessionTokenForTest(p.rig.Served.Server, presented, proof); err != nil {
		t.Fatalf("the next proof ties the session: %v", err)
	}
	if !remembered() {
		t.Fatal("this process does not remember the tie of a proof no forget crossed")
	}
}

type forgetsDuringAUse struct{ forget atomic.Pointer[func()] }

func (f *forgetsDuringAUse) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if into := sessionWrite.FindStringSubmatch(data.SQL); into != nil && into[1] == "agent_sessions" {
		if forget := f.forget.Load(); forget != nil {
			(*forget)()
		}
	}
	return ctx
}

func (f *forgetsDuringAUse) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAUseWrittenAcrossAForgetIsNotRemembered is TestATieWrittenAcrossAForgetIsNotRemembered for the record of a session's use.
func TestAUseWrittenAcrossAForgetIsNotRemembered(t *testing.T) {
	t.Parallel()
	const session = "01a28a04-a90d-79d8-b84e-000000000004"
	during := &forgetsDuringAUse{}
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{Tracer: during})
	records := &p.rig.Served.SessionRecords
	remembers := func(what string) bool {
		t.Helper()
		if err := core.ServerRecordNamedSessionForTest(p.rig.Served.Server, t.Context(), personNamingASession(), session); err != nil {
			t.Fatalf("record a use, with %s during its write: %v", what, err)
		}
		core.SessionRecordsMuForTest(records).Lock()
		defer core.SessionRecordsMuForTest(records).Unlock()
		element, held := core.SessionRecordsItemsForTest(records)[session]
		return held && element.Value.(*core.SessionRecordForTest).Use.Session == session
	}
	for what, forget := range map[string]func(){
		"a message that names it":      func() { records.ForgetNamed(events.SessionAccessName(session)) },
		"a message that names nothing": func() { records.ForgetNamed("") },
	} {
		records.Forget()
		during.forget.Store(&forget)
		if remembers(what) {
			t.Errorf("with %s during the write of a use this process remembers that use; want the next request to record it again", what)
		}
		during.forget.Store(nil)
		if !remembers("nothing") {
			t.Errorf("after %s this process does not remember the next use, which no forget crossed", what)
		}
	}
}

// TestASessionThatARequestNamesKeepsNothingElseOfItsText: a name with spaces around it is cut out of the text that was sent, and
// a name kept as it was cut keeps that whole text in memory.
func TestASessionThatARequestNamesKeepsNothingElseOfItsText(t *testing.T) {
	t.Parallel()
	const session = "01a28a04-a90d-79d8-b84e-000000000005"
	p := newSessionPersonRig(t)
	records := &p.rig.Served.SessionRecords
	sent := strings.Repeat(" ", 1<<20) + session
	if err := core.ServerRecordNamedSessionForTest(p.rig.Served.Server, t.Context(), personNamingASession(),
		apiform.NamedSession(&model.Actor{Kind: "session", ID: sent})); err != nil {
		t.Fatalf("record a use of the session that the text names: %v", err)
	}
	start := uintptr(unsafe.Pointer(unsafe.StringData(sent)))
	kept := 0
	core.SessionRecordsMuForTest(records).Lock()
	defer core.SessionRecordsMuForTest(records).Unlock()
	for name, element := range core.SessionRecordsItemsForTest(records) {
		if name != session {
			continue
		}
		for _, held := range []string{name, element.Value.(*core.SessionRecordForTest).Use.Session} {
			kept++
			if at := uintptr(unsafe.Pointer(unsafe.StringData(held))); at >= start && at < start+uintptr(len(sent)) {
				t.Errorf("the memory of sessions points into the %d-byte text that named the session, and keeps it alive", len(sent))
			}
		}
	}
	if kept != 2 {
		t.Fatalf("the memory of sessions holds %d names of the session, want its key and its use", kept)
	}
}

func personNamingASession() model.Actor {
	person := apitest.BrokerTestPerson
	return model.Actor{Kind: "user", ID: person, Owner: &person}
}

// TestATokensTieIsTheServersOwnWork: a request's token is proved before its reader is known, so a server whose store serves
// requests writes the tie as its own work.
func TestATokensTieIsTheServersOwnWork(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "alices-session-broker-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	deps := rig.Deps
	deps.Store = storetest.Request(t, rig.Database)
	proof := ciphertoken.Caller{Session: apitest.BrokerTestSession, Person: apitest.BrokerTestPerson}
	if err := core.ServerRecordSessionTokenForTest(testserver.DirectServer(deps).Server, caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil), proof); err != nil {
		t.Fatalf("tie the session on a request store: %v", err)
	}
	if ties := apitest.CountRows(t, rig.Database, `select count(*) from session_owners where session_id = $1`, apitest.BrokerTestSession); ties != 1 {
		t.Errorf("the token left %d ties of its session, want one", ties)
	}
}

func TestAForeignSessionDoesNotRevealAmbiguousDirectMessages(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	for _, id := range []string{
		"e0000002-0000-4000-8000-000000000001",
		"e0000002-0000-4000-8000-000000000002",
	} {
		apitest.SeedExec(t, p.rig.Database, "a direct message for alice's session", `
			insert into comments (id, direct_session_id, author, body)
			values ($1, $3, $2::jsonb, 'A private first line.')
		`, id, apitest.IdPrefixAuthor, apitest.BrokerTestSession)
	}
	const issueMessage = "e0000004-0000-4000-8000-000000000001"
	apitest.SeedExec(t, p.rig.Database, "an issue message", `
		insert into comments (id, issue_key, author, body, moved)
		values ($1, $2, $3::jsonb, 'A message on the issue.', true)
	`, issueMessage, p.key, apitest.IdPrefixAuthor)
	bob, alice := p.tokens(t, []string{})
	bobPerson := apitest.MintPersonalToken(t, p.rig.Handler, apitest.SessionPersonOther, "bobs person token", []string{model.ScopePerson})
	for _, posts := range []string{"/api/v1/messages/", "/api/v2/messages/", "/api/v1/comments/", "/api/v2/comments/"} {
		read := posts + "e0000002?session=" + apitest.BrokerTestSession
		own := apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, read, nil, alice.Token)
		if apitest.ResponseCode(t, own) != "ID_AMBIGUOUS" || !strings.Contains(own.Body.String(), "A private first line.") {
			t.Fatalf("alice's token should see the two candidates' first lines: status=%d body=%s", own.Code, own.Body.String())
		}
		apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token resolves a direct message prefix as alice's session",
			apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, read, nil, bob.Token))
		if wide := apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, read, nil, bobPerson.Token); apitest.ResponseCode(t, wide) != "ID_AMBIGUOUS" {
			t.Fatalf("bob's person-scope token resolves the prefix as it reads a whole id: status=%d body=%s", wide.Code, wide.Body.String())
		}
		for _, id := range []string{issueMessage, issueMessage[:8]} {
			apitest.WantStatus(t, "bob reads an issue message with an unused session parameter",
				apitest.AgentRequest(t, p.rig.Handler, http.MethodGet, posts+id+"?session="+apitest.BrokerTestSession, nil, bob.Token),
				http.StatusOK)
		}
	}
}

func TestARefusedDirectReadDoesNotStoreDisplayTrees(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	const id = "e0000003-0000-4000-8000-000000000001"
	const body = "A **private** direct message for the display tree test."
	apitest.SeedExec(t, p.rig.Database, "a direct message for alice's session", `
		insert into comments (id, direct_session_id, author, body)
		values ($1, $4, $2::jsonb, $3)
	`, id, apitest.IdPrefixAuthor, body, apitest.BrokerTestSession)
	sum := pmdoc.ServedSchema().DisplaySum(pmdoc.TextSum(body))
	checkStored := func(want bool) {
		t.Helper()
		api.ServerDetachedForTest(p.rig.Served).Wait()
		var stored bool
		err := p.rig.Database.Pool.QueryRow(t.Context(), `select exists (select 1 from text_trees where sum = $1)`, sum[:]).Scan(&stored)
		if err != nil || stored != want {
			t.Fatalf("the message's display tree is stored = %t, err %v, want %t", stored, err, want)
		}
	}
	bob, alice := p.tokens(t, []string{})
	read := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+id+"?session="+apitest.BrokerTestSession, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(texttrees.Header, "1")
		return p.rig.Serve(req)
	}
	checkStored(false)
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob reads as alice's session with display trees", read(bob.Token))
	checkStored(false)
	apitest.WantStatus(t, "alice reads as her own session with display trees", read(alice.Token), http.StatusOK)
	checkStored(true)
}

// TestATokenReadsNoDirectConversationAsAnotherPersonsSession: a credential without the person scope
// reads a direct conversation as the session it names in `session=`. bob's token may not name a
// session alice's broker token proved, in /api/v1 or /api/v2, and alice's own token may.
func TestATokenReadsNoDirectConversationAsAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.Handler
	bob, alice := p.tokens(t, []string{})
	sent := apitest.WantStatus(t, "alice sends her session a direct message", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.BrokerTestSession+"/messages",
		map[string]any{"body": "A note for alice's agent alone.", "delivery": "btw"}, apitest.BrokerTestPerson), http.StatusCreated)
	message := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	for _, version := range []string{"v1", "v2"} {
		read := "/api/" + version + "/messages/" + message + "?session=" + apitest.BrokerTestSession
		apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token reads, in "+version+", as alice's session",
			apitest.AgentRequest(t, handler, http.MethodGet, read, nil, bob.Token))
		apitest.WantStatus(t, "alice's token reads, in "+version+", as her own session",
			apitest.AgentRequest(t, handler, http.MethodGet, read, nil, alice.Token), http.StatusOK)
		for _, project := range []string{"OWN", "NOSUCH"} {
			apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token reads, in "+version+", as the daemon of "+project, apitest.AgentRequest(t, handler, http.MethodGet,
				"/api/"+version+"/messages/"+message+"?session="+core.LegionDaemonSessionPrefixForTest+project, nil, bob.Token))
		}
	}
}

// TestATokenReadsNoAnswersOfAnotherPersonsSession: a session's answers carry the direct messages
// written to it. bob's token, without the person scope, may not read the answers of a session
// alice's broker token proved, in /api/v1 (a listing or its changes after a cursor) or /api/v2;
// alice's own token, from another of her machines, reads them, and bob's token reads the answers
// of a session no broker token proved as before.
func TestATokenReadsNoAnswersOfAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.Handler
	bob, alice := p.tokens(t, []string{})
	const note = "A note for the answers of alice's agent alone."
	sent := apitest.WantStatus(t, "alice sends her session a direct message", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.BrokerTestSession+"/messages",
		map[string]any{"body": note, "delivery": "btw"}, apitest.BrokerTestPerson), http.StatusCreated)
	message := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	testserver.AwaitIntentsSettled(t, p.rig.Database, message)
	apitest.SeedExec(t, p.rig.Database, "the listener took the direct message", `update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1`, message, apitest.BrokerTestSession)
	answers := "/api/v1/agents/" + apitest.BrokerTestSession + "/answers"
	listed := apitest.WantStatus(t, "alice's token reads her own session's answers", apitest.AgentRequest(t, handler, http.MethodGet, answers, nil, alice.Token), http.StatusOK)
	if !strings.Contains(listed.Body.String(), note) {
		t.Fatalf("alice's read of her session's answers = %s, want the direct message %q", listed.Body.String(), note)
	}
	cursor := apitest.DecodeBody[struct {
		Cursor string `json:"cursor"`
	}](t, listed).Cursor
	if cursor == "" {
		t.Fatalf("alice's read of her session's answers = %s, want a cursor", listed.Body.String())
	}
	for _, read := range []string{answers, answers + "?after=" + cursor, "/api/v2/agents/" + apitest.BrokerTestSession + "/answers"} {
		apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token reads "+read, apitest.AgentRequest(t, handler, http.MethodGet, read, nil, bob.Token))
		apitest.WantStatus(t, "alice's token reads "+read, apitest.AgentRequest(t, handler, http.MethodGet, read, nil, alice.Token), http.StatusOK)
	}
	apitest.WantStatus(t, "bob's token reads the answers of a session no broker token proved",
		apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/agents/"+apitest.SessionPersonUnprovedID+"/answers", nil, bob.Token), http.StatusOK)
}

func TestEveryLegionDaemonsSessionIsRefusedAlikeToAPersonalToken(t *testing.T) {
	t.Parallel()
	envoyURL, _ := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	const reader, quiet, missing = apitest.UnlistedPerson, "QUIET", "NOSUCH"
	apitest.RequireTaken(t, "create "+quiet, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": quiet, "name": quiet}), http.StatusCreated)
	daemon := func(project string) string { return core.LegionDaemonSessionPrefixForTest + project }
	for project, person := range map[string]string{apitest.PrivateTestProject: apitest.ListedPerson, apitest.BrokerTestProject: reader} {
		proved := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project)
		proved.Person = person
		rig.Broker.Says(daemon(project), proved)
		for _, own := range []string{"/api/v1/agents/" + daemon(project) + "/answers", "/api/v2/agents/" + daemon(project) + "/unsubscribe-requests"} {
			apitest.WantStatus(t, project+"'s daemon reads "+own, rig.Send(t, daemon(project), http.MethodGet, own, nil), http.StatusOK)
		}
	}
	apitest.WantStatus(t, "the public project's daemon comments as itself", rig.Send(t, daemon(apitest.BrokerTestProject), http.MethodPost,
		"/api/v1/issues/"+rig.Public.Issue+"/comments", map[string]any{"body": "A word.", "actor": apitest.NamedSession(daemon(apitest.BrokerTestProject))}), http.StatusCreated)

	plain := apitest.MintPersonalToken(t, rig.Handler, reader, "no scope", []string{}).Token
	person := apitest.MintPersonalToken(t, rig.Handler, reader, "person", []string{model.ScopePerson, model.ScopeApprove}).Token
	asked := testserver.OpenAskAs(t, rig.Handler, rig.Public.Issue, "session-asking", "Which option?")
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, apitest.WantStatus(t, "a comment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Public.Issue+"/comments",
		map[string]any{"body": "A thread."}, reader), http.StatusCreated)).ID

	for _, door := range []struct {
		what, token, method, path string
		body                      map[string]any
		names                     bool
	}{
		{"a comment as it", plain, http.MethodPost, "/api/v1/issues/" + rig.Public.Issue + "/comments", map[string]any{"body": "A word."}, true},
		{"a claim as it", plain, http.MethodPost, "/api/v1/issues/" + rig.Public.Issue + "/claim", map[string]any{}, true},
		{"an answer with session=", person, http.MethodPost, "/api/v1/asks/" + asked + "/answer?session={session}", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, false},
		{"an answer that it acts on", person, http.MethodPost, "/api/v1/asks/" + asked + "/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, true},
		{"its follow of an ask", person, http.MethodPut, "/api/v1/asks/" + asked + "/followers/{session}", nil, false},
		{"its follow of an ask in /api/v2", person, http.MethodPut, "/api/v2/asks/" + asked + "/followers/{session}", nil, false},
		{"its follow of a comment thread", person, http.MethodPut, "/api/v2/comments/" + comment + "/followers/{session}", nil, false},
		{"its subscription to an issue", person, http.MethodDelete, "/api/v2/issues/" + rig.Public.Issue + "/subscribers/{session}", nil, false},
		{"its subscription to a document", person, http.MethodDelete, "/api/v2/artifacts/" + rig.Public.Document + "/subscribers/{session}", nil, false},
		{"its answers", plain, http.MethodGet, "/api/v1/agents/{session}/answers", nil, false},
		{"its answers in /api/v2", plain, http.MethodGet, "/api/v2/agents/{session}/answers", nil, false},
		{"its unsubscribe requests", plain, http.MethodGet, "/api/v2/agents/{session}/unsubscribe-requests", nil, false},
		{"its report of an unsubscribe request", plain, http.MethodPut, "/api/v2/agents/{session}/unsubscribe-requests/dispatch-1/report", map[string]any{}, true},
	} {
		t.Run(door.what, func(t *testing.T) {
			refusals := map[string][]string{}
			for _, project := range []string{apitest.PrivateTestProject, apitest.BrokerTestProject, quiet, missing} {
				if door.names {
					door.body["actor"] = apitest.NamedSession(daemon(project))
				}
				answer := apitest.AgentRequest(t, rig.Handler, door.method, strings.ReplaceAll(door.path, "{session}", daemon(project)), door.body, door.token)
				said := fmt.Sprintf("%d %s", answer.Code, answer.Body)
				refusals[said] = append(refusals[said], project)
				if answer.Code != http.StatusForbidden || !strings.Contains(said, "ACTOR_SESSION_MISMATCH") || strings.Contains(said, daemon(project)) {
					t.Errorf("the daemon of %s: %.300s, want a 403 ACTOR_SESSION_MISMATCH that doesn't name it", project, said)
				}
			}
			if len(refusals) != 1 {
				t.Errorf("the daemons get %d answers, want one: %v", len(refusals), refusals)
			}
		})
	}
	moving := regexp.MustCompile(`"(since|from|cursor)":"[^"]*"`)
	for _, path := range []string{"/api/v1/agents/{session}/answers", "/api/v2/agents/{session}/answers"} {
		list := func(project string) string {
			answer := apitest.WantStatus(t, "a token that holds person reads the answers of "+project+"'s daemon",
				apitest.AgentRequest(t, rig.Handler, http.MethodGet, strings.ReplaceAll(path, "{session}", daemon(project)), nil, person), http.StatusOK)
			return moving.ReplaceAllLiteralString(answer.Body.String(), "")
		}
		hidden, unknown, seen := list(apitest.PrivateTestProject), list(missing), list(apitest.BrokerTestProject)
		if hidden != unknown || !strings.Contains(hidden, `"items":[]`) {
			t.Errorf("%s with a token that holds person: a hidden daemon's answers are %s, and those of one that nobody has %s, want one empty list", path, hidden, unknown)
		}
		if hidden == seen || !strings.Contains(seen, daemon(apitest.BrokerTestProject)) {
			t.Errorf("%s with a token that holds person: the answers of a daemon whose project it sees are %s, want its own list", path, seen)
		}
	}
	const session = "another session of the reader"
	proved := apitest.LiveNamedToken(rig.Caller.Jkt)
	proved.Person, proved.Session, proved.Projects = reader, apitest.SessionPersonOtherSession, []string{apitest.BrokerTestProject}
	rig.Broker.Says(session, proved)
	for _, project := range []string{apitest.PrivateTestProject, apitest.BrokerTestProject, quiet, missing} {
		apitest.RequireSessionOfAnotherPersonRefused(t, session+" reads the answers of "+project+"'s daemon",
			rig.Send(t, session, http.MethodGet, "/api/v1/agents/"+daemon(project)+"/answers", nil))
	}
	for _, project := range []string{apitest.PrivateTestProject, apitest.BrokerTestProject, quiet, missing} {
		apitest.WantAccess(t, "the check-ins of "+project+"'s daemon, whose id is none that Envoy routes",
			apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents/"+daemon(project)+"/check-ins", nil, plain), http.StatusBadRequest, apicode.InvalidSessionID)
		apitest.WantAccess(t, "the issues whose check-in names "+project+"'s daemon, whose id is none that Envoy routes",
			apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues?check_in="+daemon(project), nil, plain), http.StatusBadRequest, apicode.InvalidInput)
	}
	apitest.WantStatus(t, "the shared token, which names no person, reads the answers of a daemon",
		apitest.SessionRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+daemon(apitest.BrokerTestProject)+"/answers", nil), http.StatusOK)
}

func TestSessionAnswersValidatesItsQueryWithoutAStore(t *testing.T) {
	t.Parallel()
	served := testserver.DirectServer(core.Deps{})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents/"+apitest.SessionPersonUnprovedID+"/answers?since=not-a-time", nil)
	request.SetPathValue("session_id", apitest.SessionPersonUnprovedID)
	request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
		Actor: model.Actor{Kind: "session", ID: apitest.SessionPersonUnprovedID, Owner: new(apitest.BrokerTestPerson), Credential: &model.Credential{}},
	})))
	response := httptest.NewRecorder()
	api.ServerListSessionAnswersForTest(served, response, request)
	if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
		t.Fatalf("the unconfigured server's query answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body)
	}
}

// TestTheEventFeedsCarryNoDirectMessageOfAnotherPersonsSession: the events of a direct conversation
// carry its words (message.created and message.answered their bodies, a reply the first line of the
// message it answers), and the event log and the events view of the live socket serve the events
// of every owner. bob's token without the person scope reads none of a conversation with a session
// alice's broker token proved, in GET /api/v1/events/log, GET /api/v2/events or /ws/live, as it may
// not read the conversation itself (TestATokenReadsNoDirectConversationAsAnotherPersonsSession),
// and neither does a broker token of bob's own session that names a project rather than holding
// the person scope. alice's own token, from another of her machines, reads them, and so does each
// credential holding the person scope, which reads every direct conversation: bob's token holding
// it, and the person-scoped broker tokens of alice's session and of bob's. The log
// keeps the message events that an earlier build wrote of the same conversation, and each reader is
// held to the same rule on them.
func TestTheEventFeedsCarryNoDirectMessageOfAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	for _, kept := range sessionPersonDirectThreads {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			testTheEventFeedsOfADirectConversation(t, kept)
		})
	}
}

func testTheEventFeedsOfADirectConversation(t *testing.T, kept sessionPersonKeptThread) {
	t.Helper()
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{Relay: true})
	bob, alice := p.tokens(t, []string{})
	bobPerson := apitest.MintPersonalToken(t, p.rig.Handler, apitest.SessionPersonOther, "bobs person token", []string{model.ScopePerson})
	p.checkEventFeeds(t, []sessionPersonFeedReader{
		{name: "bob's token", sees: false, request: personalTokenRequests(bob.Token)},
		{name: "the project broker token of bob's session", sees: false, request: p.bobsSession(t, false)},
		{name: "alice's token", sees: true, request: personalTokenRequests(alice.Token)},
		{name: "the person-scoped broker token of alice's session", sees: true, request: brokerRequests(p.caller, p.token)},
		{name: "the person-scoped broker token of bob's session", sees: true, request: p.bobsSession(t, true)},
		{name: "bob's person-scope token", sees: true, request: personalTokenRequests(bobPerson.Token)},
	}, func(t *testing.T) sessionPersonDirectThread { return kept.write(p, t) })
}

// TestABrokerTokenReadsTheDirectEventsItsOwnSessionTookPartIn: a broker-issued token is held to the
// person rule of the event log as a personal token is, but reads the events of a conversation with
// another person's session that its own session took part in. bob's session, proved by his broker
// token, took a delivery of alice's message, as a session that replaced hers would: his broker
// token then reads that message's events, and still none of her reply, which never reached his
// session. His personal token reads neither. The same holds for the message events of an earlier build
// and the delivery of a message.
func TestABrokerTokenReadsTheDirectEventsItsOwnSessionTookPartIn(t *testing.T) {
	t.Parallel()
	for _, kept := range sessionPersonDirectThreads {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			testTheDirectEventsOfASessionThatTookPart(t, kept)
		})
	}
}

func testTheDirectEventsOfASessionThatTookPart(t *testing.T, kept sessionPersonKeptThread) {
	t.Helper()
	p := newSessionPersonRigOn(t, testserver.TestServerOptions{Relay: true})
	bob, _ := p.tokens(t, []string{})
	bobsSession := sessionPersonFeedReader{name: "the project broker token of bob's session", request: p.bobsSession(t, false)}
	bobsToken := sessionPersonFeedReader{name: "bob's token", request: personalTokenRequests(bob.Token)}
	written := kept.write(p, t)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		read, events := written.readLog(t, p, bobsSession, route, 0)
		written.check(t, bobsSession.name+" on "+route+", before his session took part", false, read, events)
	}
	apitest.SeedExec(t, p.rig.Database, "bob's session took the delivery of alice's message", kept.delivery, written.message, apitest.SessionPersonOtherSession)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		read, events := written.readLog(t, p, bobsSession, route, 0)
		if !strings.Contains(read, written.note) || strings.Contains(read, written.reply) {
			t.Errorf("%s on %s carries alice's message %t and her reply %t, want the message alone: %s", bobsSession.name, route,
				strings.Contains(read, written.note), strings.Contains(read, written.reply), read)
		}
		if count := sessionPersonConversationEvents(t, events); count == 0 {
			t.Errorf("%s on %s reads no event of the conversation its session took part in: %s", bobsSession.name, route, read)
		}
		read, events = written.readLog(t, p, bobsToken, route, 0)
		written.check(t, bobsToken.name+" on "+route, false, read, events)
	}
}

func (p sessionPersonRig) bobsSession(t *testing.T, personScoped bool) func(t *testing.T, method, path string) *http.Request {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "bobs-project-session-broker-token"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{"OWN"}
	if personScoped {
		token, answer = "bobs-person-session-broker-token", apitest.PersonScopedTokenAnswer(caller.Jkt)
	}
	answer.Session, answer.Person = apitest.SessionPersonOtherSession, apitest.SessionPersonOther
	p.rig.Broker.Says(token, answer)
	p.proves(t, "bob", caller, token)
	return brokerRequests(caller, token)
}

func brokerRequests(caller *testserver.BrokerCaller, token string) func(t *testing.T, method, path string) *http.Request {
	return func(t *testing.T, method, path string) *http.Request {
		t.Helper()
		return caller.Presenting(t, method, path, token, nil)
	}
}

func (p sessionPersonRig) checkEventFeeds(t *testing.T, readers []sessionPersonFeedReader, write func(*testing.T) sessionPersonDirectThread) {
	t.Helper()
	server := httptest.NewServer(p.rig.Handler)
	testcleanup.Add(t, server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=session-person"
	sockets := make([]*testserver.SocketClient, len(readers))
	var after int64
	for i, reader := range readers {
		header := reader.request(t, http.MethodGet, "/ws/live").Header
		sockets[i] = testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, header).ServedBy(p.rig.Database).Read()
		if since := testserver.SubscribeEvents(t, sockets[i], "events", nil); i == 0 || since < after {
			after = since
		}
	}
	written := write(t)
	for i, reader := range readers {
		var read strings.Builder
		var events []sessionPersonFeedEvent
		for range 64 {
			frame, event := testserver.NextEvent(t, sockets[i], "events")
			read.Write(frame.Event)
			events = append(events, sessionPersonFeedEvent{Type: event.Type, IssueKey: event.IssueKey, Payload: event.Payload})
			if written.isMarker(events[len(events)-1]) {
				break
			}
		}
		if len(events) == 0 || !written.isMarker(events[len(events)-1]) {
			t.Fatalf("%s's events view did not reach the marker %s: %s", reader.name, written.marker, read.String())
		}
		written.check(t, reader.name+" on /ws/live", reader.sees, read.String(), events)
	}
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		for _, reader := range readers {
			read, events := written.readLog(t, p, reader, route, after)
			written.check(t, reader.name+" on "+route, reader.sees, read, events)
		}
	}
}

type sessionPersonFeedReader struct {
	name    string
	sees    bool
	request func(t *testing.T, method, path string) *http.Request
}

func personalTokenRequests(token string) func(t *testing.T, method, path string) *http.Request {
	return func(t *testing.T, method, path string) *http.Request {
		t.Helper()
		request := httptest.NewRequest(method, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
}

type sessionPersonFeedEvent struct {
	Type     string          `json:"type"`
	IssueKey *string         `json:"issue_key"`
	Payload  json.RawMessage `json:"payload"`
}

type sessionPersonDirectThread struct {
	note, reply, message, replyID, marker string
}

type sessionPersonKeptThread struct {
	name     string
	write    func(sessionPersonRig, *testing.T) sessionPersonDirectThread
	delivery string
}

var sessionPersonDirectThreads = []sessionPersonKeptThread{
	{
		name:     "kept as comments",
		write:    sessionPersonRig.writeDirectThread,
		delivery: `update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1`,
	},
	{
		name:  "kept as messages by an earlier build",
		write: sessionPersonRig.writeDirectMessages,
		delivery: `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session)
			values ($1, 'session:' || (select direct_session_id from comments where id = $1), 1, 'btw', $2::text, 'sent', true)`,
	},
}

func (p sessionPersonRig) writeDirectMessages(t *testing.T) sessionPersonDirectThread {
	t.Helper()
	written := sessionPersonDirectThread{
		note:    "A note for the agent of alice alone, in the event feeds.",
		reply:   "A reply in the thread of alice, in the event feeds.",
		message: "e0000005-0000-4000-8000-000000000001",
		replyID: "e0000005-0000-4000-8000-000000000002",
	}
	for _, post := range []struct {
		id, body, event, named string
		replyTo                *string
	}{
		{written.message, written.note, "message.created", "target", nil},
		{written.replyID, written.reply, "message.answered", "thread_target", &written.message},
	} {
		apitest.SeedExec(t, p.rig.Database, "an earlier build's direct message", `
			with written as (
				insert into comments (id, author, body, direct_session_id, reply_to, answers, moved)
				values ($1, $2::jsonb, $3, $4, $5, $5, true) returning *
			)
			insert into events (seq, type, actor, payload, notify)
			select 0, $6, author, jsonb_build_object('id', id, 'issue_key', null, 'author', author, 'body', body,
				'in_reply_to', answers, 'created_at', created_at, $7::text, 'session:' || direct_session_id), true
			from written
		`, post.id, apitest.IdPrefixAuthor, post.body, apitest.BrokerTestSession, post.replyTo, post.event, post.named)
	}
	written.marker = p.openMarker(t)
	return written
}

func (p sessionPersonRig) writeDirectThread(t *testing.T) sessionPersonDirectThread {
	t.Helper()
	written := sessionPersonDirectThread{
		note:  "A note for the agent of alice alone, in the event feeds.",
		reply: "A reply in the thread of alice, in the event feeds.",
	}
	send := func(body string, inReplyTo *string) string {
		t.Helper()
		input := map[string]any{"body": body, "delivery": "btw"}
		if inReplyTo != nil {
			input["in_reply_to"] = *inReplyTo
		}
		sent := apitest.WantStatus(t, "alice writes to her session", apitest.DispatchRequest(t, p.rig.Handler, http.MethodPost,
			"/api/v1/agents/"+apitest.BrokerTestSession+"/messages", input, apitest.BrokerTestPerson), http.StatusCreated)
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, sent).ID
	}
	written.message = send(written.note, nil)
	written.replyID = send(written.reply, &written.message)
	testserver.AwaitIntentsSettled(t, p.rig.Database, written.message, written.replyID)
	written.marker = p.openMarker(t)
	return written
}

func (p sessionPersonRig) openMarker(t *testing.T) string {
	t.Helper()
	opened := apitest.WantStatus(t, "alice opens the marker issue", apitest.DispatchRequest(t, p.rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "OWN", "title": "After the direct conversation", "spec": "A spec"}, apitest.BrokerTestPerson), http.StatusCreated)
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, opened).Key
}

func (w sessionPersonDirectThread) isMarker(event sessionPersonFeedEvent) bool {
	return event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == w.marker
}

func sessionPersonConversationEvents(t *testing.T, events []sessionPersonFeedEvent) int {
	t.Helper()
	count := 0
	for _, event := range events {
		if event.IssueKey != nil || !strings.HasPrefix(event.Type, "comment.") && !strings.HasPrefix(event.Type, "message.") {
			continue
		}
		var named struct {
			DirectSessionID *string `json:"direct_session_id"`
			Target          *string `json:"target"`
			ThreadTarget    string  `json:"thread_target"`
		}
		if err := json.Unmarshal(event.Payload, &named); err != nil {
			t.Fatalf("decode the payload of a %s event: %v", event.Type, err)
		}
		if strings.HasPrefix(event.Type, "comment.") {
			if core.Deref(named.DirectSessionID) == apitest.BrokerTestSession {
				count++
			}
			continue
		}
		if target := "session:" + apitest.BrokerTestSession; named.ThreadTarget == target || core.Deref(named.Target) == target {
			count++
		}
	}
	return count
}

func (w sessionPersonDirectThread) check(t *testing.T, what string, sees bool, read string, events []sessionPersonFeedEvent) {
	t.Helper()
	for _, words := range []string{w.note, w.reply} {
		if carried := strings.Contains(read, words); carried != sees {
			t.Errorf("%s carries %q = %t, want %t: %s", what, words, carried, sees, read)
		}
	}
	switch count := sessionPersonConversationEvents(t, events); {
	case sees && count < 2:
		t.Errorf("%s reads %d events of the conversation, want one for each post: %s", what, count, read)
	case !sees && count != 0:
		t.Errorf("%s reads %d events of the conversation, want none: %s", what, count, read)
	}
}

func (w sessionPersonDirectThread) readLog(t *testing.T, p sessionPersonRig, reader sessionPersonFeedReader, route string, after int64) (string, []sessionPersonFeedEvent) {
	t.Helper()
	type logRead struct {
		text   string
		events []sessionPersonFeedEvent
	}
	path := fmt.Sprintf("%s?after=%d&limit=1000", route, after)
	read := apitest.AwaitHorizonRead(t, p.rig.Database, reader.name+" on "+route, func() logRead {
		response := apitest.WantStatus(t, reader.name+" reads "+path, p.rig.Serve(reader.request(t, http.MethodGet, path)), http.StatusOK)
		var events []sessionPersonFeedEvent
		if strings.HasPrefix(route, "/api/v1/") {
			events = apitest.DecodeBody[[]sessionPersonFeedEvent](t, response)
		} else {
			events = apitest.DecodeBody[struct {
				Items []sessionPersonFeedEvent `json:"items"`
			}](t, response).Items
		}
		return logRead{text: response.Body.String(), events: events}
	}, func(read logRead) bool {
		return slices.ContainsFunc(read.events, w.isMarker)
	}, func(read logRead) string { return fmt.Sprintf("%d events", len(read.events)) })
	return read.text, read.events
}
