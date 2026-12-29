package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session that a broker-issued token proved is its person's: Dispatch ties the two in
// session_owners as it verifies the token (recordSessionToken). A personal token proves no session
// of its own, so it names one in the request body, and that name is the person's word alone. These
// tests hold that word to the person rule: a personal token of another person that names the
// session is refused, a token of the session's own person, used from any of that person's
// machines, is taken, and a session no broker token proved stays any caller's to name, as it was.

const (
	sessionPersonOther        = "bob"
	sessionPersonOtherSession = "ses_0b0b0b0b0b0b"
	sessionPersonUnprovedID   = "session-no-broker-token-proved"
)

type sessionPersonRig struct {
	rig      *brokerTokenRig
	caller   *brokerCaller
	token    string
	key      string
	artifact string
}

// newSessionPersonRig serves an issue that alice's own session, proved by her broker token,
// claims; that request ties brokerTestSession to alice.
func newSessionPersonRig(t *testing.T) sessionPersonRig {
	t.Helper()
	return newSessionPersonRigOn(t, testServerOptions{})
}

func newSessionPersonRigOn(t *testing.T, serving testServerOptions) sessionPersonRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, serving)
	caller := newBrokerCaller(t)
	const token = "alices-session-broker-token"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	issue := createInteractionIssue(t, rig.handler, "OWN", "A session's person", "A spec")
	claimed := wantStatus(t, "alice's session claims "+issue.Key+" with its broker token",
		rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", token, map[string]any{})), http.StatusOK)
	if held := decodeBody[claimedIssue](t, claimed).Claim; held == nil || held.Actor.ID != brokerTestSession {
		t.Fatalf("the claim = %+v, want %s's", held, brokerTestSession)
	}
	return sessionPersonRig{rig: rig, caller: caller, token: token, key: issue.Key, artifact: issue.PrimaryArtifactID}
}

// tokens mints bob's personal token and alice's from another of her machines, each holding
// scopes.
func (p sessionPersonRig) tokens(t *testing.T, scopes []string) (bob, alice agentTokenResponse) {
	t.Helper()
	bob = mintPersonalToken(t, p.rig.handler, sessionPersonOther, "bobs token", scopes)
	alice = mintPersonalToken(t, p.rig.handler, brokerTestPerson, "alices other machine", scopes)
	return bob, alice
}

// commentAs comments on the rig's issue with a personal token whose body's actor names session.
func (p sessionPersonRig) commentAs(t *testing.T, token, session string) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, p.rig.handler, http.MethodPost, "/api/v1/issues/"+p.key+"/comments",
		map[string]any{"body": "Written as the session.", "actor": namedSession(session)}, token)
}

// proves presents who's broker token for brokerTestSession to whoami, which ties the session to
// the token's person.
func (p sessionPersonRig) proves(t *testing.T, who string, caller *brokerCaller, token string) {
	t.Helper()
	wantStatus(t, who+"'s broker token proves the session",
		p.rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)), http.StatusOK)
}

func (p sessionPersonRig) claimHolder(t *testing.T) string {
	t.Helper()
	read := wantStatus(t, "read "+p.key,
		dispatchRequest(t, p.rig.handler, http.MethodGet, "/api/v1/issues/"+p.key, nil, brokerTestPerson), http.StatusOK)
	if claim := decodeBody[claimedIssue](t, read).Claim; claim != nil {
		return claim.Actor.ID
	}
	return ""
}

func namedSession(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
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
		return agentRequest(t, p.rig.handler, http.MethodDelete, "/api/v1/issues/"+p.key+"/claim",
			map[string]any{"actor": namedSession(brokerTestSession)}, token)
	}

	requireSessionOfAnotherPersonRefused(t, "bob's token releases the claim of alice's session by naming it", release(bob.Token))
	if holder := p.claimHolder(t); holder != brokerTestSession {
		t.Fatalf("after bob's refused release the claim names %q, want %s", holder, brokerTestSession)
	}
	requireSessionOfAnotherPersonRefused(t, "bob's token comments as alice's session", p.commentAs(t, bob.Token, brokerTestSession))
	wantStatus(t, "bob's token comments as a session no broker token proved", p.commentAs(t, bob.Token, sessionPersonUnprovedID), http.StatusCreated)

	wantStatus(t, "alice's token comments as her own session", p.commentAs(t, alice.Token, brokerTestSession), http.StatusCreated)
	wantStatus(t, "alice's token releases her own session's claim", release(alice.Token), http.StatusOK)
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
	handler := p.rig.handler
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	bob, alice := p.tokens(t, scopes)

	asked := openAskAs(t, handler, p.key, "session-asking", "Which option, for alice's session?")
	requireSessionOfAnotherPersonRefused(t, "bob's token answers naming alice's session in ?session=",
		answerAsToken(t, handler, asked, bob.Token, brokerTestSession, map[string]any{"selected": []string{"Yes"}}))
	wantStatus(t, "alice's token answers naming her own session",
		answerAsToken(t, handler, asked, alice.Token, brokerTestSession, map[string]any{"selected": []string{"Yes"}}), http.StatusOK)
	requireActingToken(t, "alice's stored answer", storedAskAnswer(t, p.rig.database, asked).Act, brokerTestSession, alice,
		model.ScopePerson, model.ScopeApprove)
	other := openAskAs(t, handler, p.key, "session-asking", "Which option, for a session no broker token proved?")
	wantStatus(t, "bob's token answers naming a session no broker token proved",
		answerAsToken(t, handler, other, bob.Token, sessionPersonUnprovedID, map[string]any{"selected": []string{"No"}}), http.StatusOK)

	reviews := "/api/v1/artifacts/" + p.artifact + "/reviews"
	review := map[string]any{"state": "approved", "actor": namedSession(brokerTestSession)}
	requireSessionOfAnotherPersonRefused(t, "bob's token reviews naming alice's session in the body",
		agentRequest(t, handler, http.MethodPost, reviews, review, bob.Token))
	reviewed := wantStatus(t, "alice's token reviews naming her own session in the body",
		agentRequest(t, handler, http.MethodPost, reviews, review, alice.Token), http.StatusCreated)
	requireActingToken(t, "alice's review", decodeBody[model.ArtifactReview](t, reviewed).Actor.Act, brokerTestSession, alice,
		model.ScopePerson, model.ScopeApprove)
}

// TestAPersonsTokenWritesNoAskAsASessionOfAnotherPerson: each write of an ask names, in its body's
// actor, the session that acted. bob's token may not name alice's session there, in /api/v1 or
// /api/v2, and the refused write leaves every ask as it was. alice's own token may.
func TestAPersonsTokenWritesNoAskAsASessionOfAnotherPerson(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.handler
	bob, alice := p.tokens(t, []string{model.ScopePerson, model.ScopeApprove})
	stored := func() string {
		t.Helper()
		var rows string
		if err := p.rig.database.Pool.QueryRow(context.Background(), `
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
		{"a follow of another session", http.MethodPut, ask + "/followers/" + sessionPersonUnprovedID, map[string]any{}, http.StatusNoContent},
	} {
		t.Run(write.what, func(t *testing.T) {
			path := strings.ReplaceAll(write.path, "{ask}", openAskAs(t, handler, p.key, "session-asking", "Which option?"))
			write.body["actor"] = namedSession(brokerTestSession)
			before := stored()
			requireSessionOfAnotherPersonRefused(t, "bob's token, "+write.what+" naming alice's session in the body",
				agentRequest(t, handler, write.method, path, write.body, bob.Token))
			if after := stored(); after != before {
				t.Fatalf("bob's refused %s changed the stored asks from %s to %s", write.what, before, after)
			}
			wantStatus(t, "alice's token, "+write.what+" naming her own session in the body",
				agentRequest(t, handler, write.method, path, write.body, alice.Token), write.taken)
		})
	}
}

// requireSessionOfAnotherPersonRefused holds response to the person rule's refusal: 403
// ACTOR_SESSION_MISMATCH, pointing at whoami, which names the person the caller's credential acts
// for, and naming neither the session nor the person it acts for.
func requireSessionOfAnotherPersonRefused(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	words := response.Body.String()
	if response.Code != http.StatusForbidden || responseCode(t, response) != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("%s: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH", what, response.Code, words)
	}
	if !strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, brokerTestSession) || strings.Contains(words, brokerTestPerson) {
		t.Fatalf("%s: refusal %s, want a pointer to /api/v1/whoami that names neither %s nor %s", what, words, brokerTestSession, brokerTestPerson)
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
	envoyURL, listener := newFakeListener(t, nil, nil)
	p := newSessionPersonRigOn(t, testServerOptions{envoyURL: envoyURL})
	handler := p.rig.handler
	bob, alice := p.tokens(t, []string{model.ScopePerson})
	asked := openAskAs(t, handler, p.key, "session-asking", "Follow?")
	thread := wantStatus(t, "alice's session comments", p.rig.serve(p.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+p.key+"/comments", p.token,
		map[string]any{"body": "A thread alice's session started."})), http.StatusCreated)
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, thread).ID
	document := createProjectDocument(t, handler, "OWN", "Design notes", "# Design notes\n")
	listener.mu.Lock()
	listener.interests[brokerTestSession] = []string{
		"notifications.dispatch.issue." + p.key + ".>",
		"notifications.dispatch.document." + document.Project + "." + document.Slug + ".>",
	}
	listener.mu.Unlock()
	unsubscribed := func() int {
		listener.mu.Lock()
		defer listener.mu.Unlock()
		return len(listener.calls)
	}

	for _, change := range []struct {
		what, method, path string
		taken              int
	}{
		{"a follow of an ask", http.MethodPut, "/api/v1/asks/" + asked + "/followers/" + brokerTestSession, http.StatusNoContent},
		{"an unfollow of an ask", http.MethodDelete, "/api/v1/asks/" + asked + "/followers/" + brokerTestSession, http.StatusNoContent},
		{"a follow of an ask in /api/v2", http.MethodPut, "/api/v2/asks/" + asked + "/followers/" + brokerTestSession, http.StatusOK},
		{"an unfollow of an ask in /api/v2", http.MethodDelete, "/api/v2/asks/" + asked + "/followers/" + brokerTestSession, http.StatusNoContent},
		{"a follow of a comment thread", http.MethodPut, "/api/v1/comments/" + comment + "/followers/" + brokerTestSession, http.StatusNoContent},
		{"a request to remove an issue subscription", http.MethodDelete, "/api/v1/issues/" + p.key + "/subscribers/" + brokerTestSession, http.StatusAccepted},
		{"a request to remove a document subscription", http.MethodDelete, "/api/v1/artifacts/" + document.ID + "/subscribers/" + brokerTestSession, http.StatusAccepted},
	} {
		before, calls := readAskFollowers(t, handler, asked), unsubscribed()
		requireSessionOfAnotherPersonRefused(t, "bob's token, "+change.what+" of alice's session",
			agentRequest(t, handler, change.method, change.path, nil, bob.Token))
		if after := readAskFollowers(t, handler, asked); !slices.Equal(after, before) {
			t.Fatalf("bob's refused %s changed the ask's followers from %v to %v", change.what, before, after)
		}
		if after := unsubscribed(); after != calls {
			t.Fatalf("bob's refused %s asked the Envoy listener to unsubscribe %d times, want none", change.what, after-calls)
		}
		wantStatus(t, "alice's token, "+change.what+" of her own session",
			agentRequest(t, handler, change.method, change.path, nil, alice.Token), change.taken)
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
	path := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests"
	requireSessionOfAnotherPersonRefused(t, "bob's token, the unsubscribe requests of alice's session",
		agentRequest(t, p.rig.handler, http.MethodGet, path, nil, bob.Token))
	wantStatus(t, "alice's token, the unsubscribe requests of her own session",
		agentRequest(t, p.rig.handler, http.MethodGet, path, nil, alice.Token), http.StatusOK)
}

// TestTheNewestTieOfASessionDecidesItsPerson: the broker gives a session's name to another person
// once the name's last holder has let it go, so a session can be tied to two persons in turn. The
// person whose broker token proved it last is the one it acts for: after bob's broker token proves
// alice's former session, bob's personal token names it and alice's is refused, and after alice's
// broker token proves it again the two are the other way round.
func TestTheNewestTieOfASessionDecidesItsPerson(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	bob, alice := p.tokens(t, []string{})

	bobsCaller := newBrokerCaller(t)
	const bobsBrokerToken = "bobs-broker-token-for-the-session-alice-let-go"
	bobsAnswer := personScopedTokenAnswer(bobsCaller.jkt)
	bobsAnswer.Person = sessionPersonOther
	p.rig.broker.Says(bobsBrokerToken, bobsAnswer)
	p.proves(t, "bob", bobsCaller, bobsBrokerToken)
	requireSessionOfAnotherPersonRefused(t, "alice's token names the session bob's broker token proved last", p.commentAs(t, alice.Token, brokerTestSession))
	wantStatus(t, "bob's token names the session his broker token proved last", p.commentAs(t, bob.Token, brokerTestSession), http.StatusCreated)

	p.proves(t, "alice", p.caller, p.token)
	requireSessionOfAnotherPersonRefused(t, "bob's token names the session alice's broker token proved again", p.commentAs(t, bob.Token, brokerTestSession))
	wantStatus(t, "alice's token names the session her broker token proved again", p.commentAs(t, alice.Token, brokerTestSession), http.StatusCreated)
}

// TestATieAnotherProcessWroteMakesThisOneTieAgain: Dispatch runs more than one process, and each
// remembers the sessions it tied (recordSessionToken), so that a session's later requests write
// nothing. Another process ties alice's session to bob, here access.TieSession called directly,
// which announces the tie on events.SessionAccessChannel. This process then forgets what it
// remembered, so alice's next proof here ties the session to her again, and her personal token
// names it. A process that kept remembering would skip that tie, and the session would stay bob's.
func TestATieAnotherProcessWroteMakesThisOneTieAgain(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRigOn(t, testServerOptions{relay: true})
	alice := mintPersonalToken(t, p.rig.handler, brokerTestPerson, "alices other machine", []string{})
	remembered := func() bool {
		records := &p.rig.served.sessionRecords
		records.mu.Lock()
		defer records.mu.Unlock()
		_, held := records.items[brokerTestSession]
		return held
	}
	// The tie the rig's claim wrote was announced too, which forgets it here; a proof after that
	// announcement writes nothing and is remembered.
	testwait.Eventually(t, "this process remembers the session alice's broker token proved", func() bool {
		p.proves(t, "alice", p.caller, p.token)
		return remembered()
	})

	if err := access.TieSession(t.Context(), p.rig.database.Pool, brokerTestSession, sessionPersonOther); err != nil {
		t.Fatalf("another process ties the session to bob: %v", err)
	}
	requireSessionOfAnotherPersonRefused(t, "alice's token names the session another process tied to bob last", p.commentAs(t, alice.Token, brokerTestSession))
	testwait.Eventually(t, "this process forgets the sessions it tied, once another process announces a tie", func() bool {
		return !remembered()
	})
	p.proves(t, "alice", p.caller, p.token)
	wantStatus(t, "alice's token names the session her broker token proved last, here", p.commentAs(t, alice.Token, brokerTestSession), http.StatusCreated)
}

// TestATieWrittenAcrossAForgetIsNotRemembered: a proof ties its session under the person's lock and
// the session's (access.TieSession), and waits there while another writer holds either. A tie
// another process announces meanwhile makes this process forget every session it remembered
// (sessionRecords.forget). The waiting proof read what this process remembered before that, and its
// tie may stand behind the one the other process wrote, so this process does not remember it and
// the session's next proof ties it again. A proof that no forget crossed is remembered.
func TestATieWrittenAcrossAForgetIsNotRemembered(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	records := &p.rig.served.sessionRecords
	remembered := func() bool {
		records.mu.Lock()
		defer records.mu.Unlock()
		_, held := records.items[brokerTestSession]
		return held
	}
	proof := ciphertoken.Caller{Session: brokerTestSession, Person: brokerTestPerson}
	records.forget()
	// A change of a project's access holds the person's lock, which a tie takes shared.
	holder, err := p.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1), hashtext($2))`, accessrule.SessionOwnerLock, brokerTestPerson); err != nil {
		t.Fatalf("hold alice's lock: %v", err)
	}
	tied := make(chan error, 1)
	go func() { tied <- p.rig.served.recordSessionToken(context.WithoutCancel(t.Context()), proof) }()
	testwait.Eventually(t, "the proof waits on alice's lock", func() bool {
		var waiting bool
		if err := p.rig.database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
				and query like '%dispatch-session-tie%')
		`).Scan(&waiting); err != nil {
			t.Fatalf("read whether the proof waits: %v", err)
		}
		return waiting
	})
	records.forget()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release alice's lock: %v", err)
	}
	if err := testwait.Receive(t, "the waiting proof's tie", tied); err != nil {
		t.Fatalf("the waiting proof ties the session: %v", err)
	}
	if remembered() {
		t.Fatal("this process remembers the tie a proof wrote across a forget; want the next proof to tie the session again")
	}
	if err := p.rig.served.recordSessionToken(t.Context(), proof); err != nil {
		t.Fatalf("the next proof ties the session: %v", err)
	}
	if !remembered() {
		t.Fatal("this process does not remember the tie of a proof no forget crossed")
	}
}

func TestAForeignSessionDoesNotRevealAmbiguousDirectMessages(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	for _, id := range []string{
		"e0000002-0000-4000-8000-000000000001",
		"e0000002-0000-4000-8000-000000000002",
	} {
		seedExec(t, p.rig.database, "a direct message for alice's session", `
			insert into messages (id, author, body, target)
			values ($1, $2::jsonb, 'A private first line.', $3)
		`, id, idPrefixAuthor, "session:"+brokerTestSession)
	}
	const issueMessage = "e0000004-0000-4000-8000-000000000001"
	seedExec(t, p.rig.database, "an issue message", `
		insert into messages (id, issue_key, author, body)
		values ($1, $2, $3::jsonb, 'A message on the issue.')
	`, issueMessage, p.key, idPrefixAuthor)
	bob, alice := p.tokens(t, []string{})
	// A token with the person scope reads any direct conversation, by a whole id or a short one,
	// so the session= it sends names no reader and is not judged (readableThreadAs).
	bobPerson := mintPersonalToken(t, p.rig.handler, sessionPersonOther, "bobs person token", []string{model.ScopePerson})
	for _, version := range []string{"v1", "v2"} {
		read := "/api/" + version + "/messages/e0000002?session=" + brokerTestSession
		own := agentRequest(t, p.rig.handler, http.MethodGet, read, nil, alice.Token)
		if responseCode(t, own) != "ID_AMBIGUOUS" || !strings.Contains(own.Body.String(), "A private first line.") {
			t.Fatalf("alice's token should see the two candidates' first lines: status=%d body=%s", own.Code, own.Body.String())
		}
		requireSessionOfAnotherPersonRefused(t, "bob's token resolves a direct message prefix as alice's session",
			agentRequest(t, p.rig.handler, http.MethodGet, read, nil, bob.Token))
		if wide := agentRequest(t, p.rig.handler, http.MethodGet, read, nil, bobPerson.Token); responseCode(t, wide) != "ID_AMBIGUOUS" {
			t.Fatalf("bob's person-scope token resolves the prefix as it reads a whole id: status=%d body=%s", wide.Code, wide.Body.String())
		}
		for _, id := range []string{issueMessage, issueMessage[:8]} {
			wantStatus(t, "bob reads an issue message with an unused session parameter",
				agentRequest(t, p.rig.handler, http.MethodGet, "/api/"+version+"/messages/"+id+"?session="+brokerTestSession, nil, bob.Token),
				http.StatusOK)
		}
	}
}

func TestARefusedDirectReadDoesNotStoreDisplayTrees(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	const id = "e0000003-0000-4000-8000-000000000001"
	const body = "A **private** direct message for the display tree test."
	seedExec(t, p.rig.database, "a direct message for alice's session", `
		insert into messages (id, author, body, target)
		values ($1, $2::jsonb, $3, $4)
	`, id, idPrefixAuthor, body, "session:"+brokerTestSession)
	sum := sha256.Sum256([]byte(body))
	checkStored := func(want bool) {
		t.Helper()
		p.rig.served.detached.Wait()
		var stored bool
		err := p.rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from text_trees where sum = $1)`, sum[:]).Scan(&stored)
		if err != nil || stored != want {
			t.Fatalf("the message's display tree is stored = %t, err %v, want %t", stored, err, want)
		}
	}
	bob, alice := p.tokens(t, []string{})
	read := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+id+"?session="+brokerTestSession, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(texttrees.Header, "1")
		return p.rig.serve(req)
	}
	checkStored(false)
	requireSessionOfAnotherPersonRefused(t, "bob reads as alice's session with display trees", read(bob.Token))
	checkStored(false)
	wantStatus(t, "alice reads as her own session with display trees", read(alice.Token), http.StatusOK)
	checkStored(true)
}

// TestATokenReadsNoDirectConversationAsAnotherPersonsSession: a credential without the person scope
// reads a direct conversation as the session it names in `session=`. bob's token may not name a
// session alice's broker token proved, in /api/v1 or /api/v2, and alice's own token may.
func TestATokenReadsNoDirectConversationAsAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRig(t)
	handler := p.rig.handler
	bob, alice := p.tokens(t, []string{})
	sent := wantStatus(t, "alice sends her session a direct message", dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+brokerTestSession+"/messages",
		map[string]any{"body": "A note for alice's agent alone.", "delivery": "btw"}, brokerTestPerson), http.StatusCreated)
	message := decodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	for _, version := range []string{"v1", "v2"} {
		read := "/api/" + version + "/messages/" + message + "?session=" + brokerTestSession
		requireSessionOfAnotherPersonRefused(t, "bob's token reads, in "+version+", as alice's session",
			agentRequest(t, handler, http.MethodGet, read, nil, bob.Token))
		wantStatus(t, "alice's token reads, in "+version+", as her own session",
			agentRequest(t, handler, http.MethodGet, read, nil, alice.Token), http.StatusOK)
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
	handler := p.rig.handler
	bob, alice := p.tokens(t, []string{})
	const note = "A note for the answers of alice's agent alone."
	sent := wantStatus(t, "alice sends her session a direct message", dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+brokerTestSession+"/messages",
		map[string]any{"body": note, "delivery": "btw"}, brokerTestPerson), http.StatusCreated)
	message := decodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	// The answers list a direct message once the session's listener took its delivery.
	awaitIntentsSettled(t, p.rig.database, message)
	seedExec(t, p.rig.database, "the listener took the direct message", `update message_deliveries set state = 'sent', session_id = $2 where message_id = $1`, message, brokerTestSession)
	answers := "/api/v1/agents/" + brokerTestSession + "/answers"
	listed := wantStatus(t, "alice's token reads her own session's answers", agentRequest(t, handler, http.MethodGet, answers, nil, alice.Token), http.StatusOK)
	if !strings.Contains(listed.Body.String(), note) {
		t.Fatalf("alice's read of her session's answers = %s, want the direct message %q", listed.Body.String(), note)
	}
	cursor := decodeBody[struct {
		Cursor string `json:"cursor"`
	}](t, listed).Cursor
	if cursor == "" {
		t.Fatalf("alice's read of her session's answers = %s, want a cursor", listed.Body.String())
	}
	for _, read := range []string{answers, answers + "?after=" + cursor, "/api/v2/agents/" + brokerTestSession + "/answers"} {
		requireSessionOfAnotherPersonRefused(t, "bob's token reads "+read, agentRequest(t, handler, http.MethodGet, read, nil, bob.Token))
		wantStatus(t, "alice's token reads "+read, agentRequest(t, handler, http.MethodGet, read, nil, alice.Token), http.StatusOK)
	}
	wantStatus(t, "bob's token reads the answers of a session no broker token proved",
		agentRequest(t, handler, http.MethodGet, "/api/v1/agents/"+sessionPersonUnprovedID+"/answers", nil, bob.Token), http.StatusOK)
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
// it, and the person-scoped broker tokens of alice's session and of bob's.
func TestTheEventFeedsCarryNoDirectMessageOfAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRigOn(t, testServerOptions{relay: true})
	bob, alice := p.tokens(t, []string{})
	bobPerson := mintPersonalToken(t, p.rig.handler, sessionPersonOther, "bobs person token", []string{model.ScopePerson})
	p.checkEventFeeds(t, []sessionPersonFeedReader{
		{name: "bob's token", sees: false, request: personalTokenRequests(bob.Token)},
		{name: "the project broker token of bob's session", sees: false, request: p.bobsSession(t, false)},
		{name: "alice's token", sees: true, request: personalTokenRequests(alice.Token)},
		{name: "the person-scoped broker token of alice's session", sees: true, request: brokerRequests(p.caller, p.token)},
		{name: "the person-scoped broker token of bob's session", sees: true, request: p.bobsSession(t, true)},
		{name: "bob's person-scope token", sees: true, request: personalTokenRequests(bobPerson.Token)},
	}, p.writeDirectThread)
}

// TestABrokerTokenReadsTheDirectEventsItsOwnSessionTookPartIn: a broker-issued token is held to the
// person rule of the event log as a personal token is, but reads the events of a conversation with
// another person's session that its own session took part in. bob's session, proved by his broker
// token, took a delivery of alice's message, as a session that replaced hers would: his broker
// token then reads that message's events, and still none of her reply, which never reached his
// session. His personal token reads neither.
func TestABrokerTokenReadsTheDirectEventsItsOwnSessionTookPartIn(t *testing.T) {
	t.Parallel()
	p := newSessionPersonRigOn(t, testServerOptions{relay: true})
	bob, _ := p.tokens(t, []string{})
	bobsSession := sessionPersonFeedReader{name: "the project broker token of bob's session", request: p.bobsSession(t, false)}
	bobsToken := sessionPersonFeedReader{name: "bob's token", request: personalTokenRequests(bob.Token)}
	written := p.writeDirectThread(t)
	awaitIntentsSettled(t, p.rig.database, written.message, written.replyID)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		read, events := written.readLog(t, p, bobsSession, route, 0)
		written.check(t, bobsSession.name+" on "+route+", before his session took part", false, read, events)
	}
	seedExec(t, p.rig.database, "bob's session took the delivery of alice's message",
		`update message_deliveries set state = 'sent', session_id = $2 where message_id = $1`, written.message, sessionPersonOtherSession)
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

// bobsSession has the broker answer a token of bob's own session, sessionPersonOtherSession, proves
// it, which ties the session to bob, and answers the token's requests. A person-scoped token holds
// the person scope (brokerPersonScopes); any other names the rig's project and holds no scope.
func (p sessionPersonRig) bobsSession(t *testing.T, personScoped bool) func(t *testing.T, method, path string) *http.Request {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "bobs-project-session-broker-token"
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{"OWN"}
	if personScoped {
		token, answer = "bobs-person-session-broker-token", personScopedTokenAnswer(caller.jkt)
	}
	answer.Session, answer.Person = sessionPersonOtherSession, sessionPersonOther
	p.rig.broker.Says(token, answer)
	p.proves(t, "bob", caller, token)
	return brokerRequests(caller, token)
}

// brokerRequests builds a reader's requests under the broker-issued token token, which caller
// presents.
func brokerRequests(caller *brokerCaller, token string) func(t *testing.T, method, path string) *http.Request {
	return func(t *testing.T, method, path string) *http.Request {
		t.Helper()
		return caller.presenting(t, method, path, token, nil)
	}
}

// checkEventFeeds subscribes each reader to the events view of /ws/live, has write write alice's
// direct conversation, and holds what each reader then reads of it on the socket, in GET
// /api/v1/events/log and in GET /api/v2/events to what it sees.
func (p sessionPersonRig) checkEventFeeds(t *testing.T, readers []sessionPersonFeedReader, write func(*testing.T) sessionPersonDirectThread) {
	t.Helper()
	server := httptest.NewServer(p.rig.handler)
	testcleanup.Add(t, server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=session-person"
	sockets := make([]*socketClient, len(readers))
	var after int64
	for i, reader := range readers {
		header := reader.request(t, http.MethodGet, "/ws/live").Header
		sockets[i] = openLiveSocketAt(t, gws.DefaultDialer, url, header).servedBy(p.rig.database).read()
		if since := subscribeEvents(t, sockets[i], "events", nil); i == 0 || since < after {
			after = since
		}
	}
	written := write(t)
	for i, reader := range readers {
		var read strings.Builder
		var events []sessionPersonFeedEvent
		for range 64 {
			frame, event := nextEvent(t, sockets[i], "events")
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

// sessionPersonFeedReader is one caller of checkEventFeeds: request builds a request under its
// credential, and sees is whether it reads the words of alice's direct conversation.
type sessionPersonFeedReader struct {
	name    string
	sees    bool
	request func(t *testing.T, method, path string) *http.Request
}

// personalTokenRequests builds a reader's requests under the personal token token.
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

// sessionPersonDirectThread is a direct conversation alice wrote to her session, a message and
// her reply under it, and the issue she opened after it, whose issue.created marks where a read of
// a feed has read past the conversation.
type sessionPersonDirectThread struct {
	note, reply, message, replyID, marker string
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
		sent := wantStatus(t, "alice writes to her session", dispatchRequest(t, p.rig.handler, http.MethodPost,
			"/api/v1/agents/"+brokerTestSession+"/messages", input, brokerTestPerson), http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, sent).ID
	}
	written.message = send(written.note, nil)
	written.replyID = send(written.reply, &written.message)
	opened := wantStatus(t, "alice opens the marker issue", dispatchRequest(t, p.rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "OWN", "title": "After the direct conversation", "spec": "A spec"}, brokerTestPerson), http.StatusCreated)
	written.marker = decodeBody[struct {
		Key string `json:"key"`
	}](t, opened).Key
	return written
}

func (w sessionPersonDirectThread) isMarker(event sessionPersonFeedEvent) bool {
	return event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == w.marker
}

// sessionPersonConversationEvents counts the events of a direct conversation with brokerTestSession: a
// message event on no issue whose payload names the session as its target or its thread's.
func sessionPersonConversationEvents(t *testing.T, events []sessionPersonFeedEvent) int {
	t.Helper()
	count := 0
	for _, event := range events {
		if !strings.HasPrefix(event.Type, "message.") || event.IssueKey != nil {
			continue
		}
		var named struct {
			Target       *string `json:"target"`
			ThreadTarget string  `json:"thread_target"`
		}
		if err := json.Unmarshal(event.Payload, &named); err != nil {
			t.Fatalf("decode the payload of a %s event: %v", event.Type, err)
		}
		if named.ThreadTarget == "session:"+brokerTestSession || named.Target != nil && *named.Target == "session:"+brokerTestSession {
			count++
		}
	}
	return count
}

// check holds one reader's read of a feed, read as text and as events, to what it sees: both
// messages' words and the conversation's created and answered events, or no word and no event.
func (w sessionPersonDirectThread) check(t *testing.T, what string, sees bool, read string, events []sessionPersonFeedEvent) {
	t.Helper()
	for _, words := range []string{w.note, w.reply} {
		if carried := strings.Contains(read, words); carried != sees {
			t.Errorf("%s carries %q = %t, want %t: %s", what, words, carried, sees, read)
		}
	}
	switch count := sessionPersonConversationEvents(t, events); {
	case sees && count < 2:
		t.Errorf("%s reads %d events of the conversation, want its message.created and message.answered: %s", what, count, read)
	case !sees && count != 0:
		t.Errorf("%s reads %d events of the conversation, want none: %s", what, count, read)
	}
}

// readLog reads route, the event log in /api/v1 or /api/v2, after after as reader, until the
// read reaches the marker, and answers the read's text and its events.
func (w sessionPersonDirectThread) readLog(t *testing.T, p sessionPersonRig, reader sessionPersonFeedReader, route string, after int64) (string, []sessionPersonFeedEvent) {
	t.Helper()
	type logRead struct {
		text   string
		events []sessionPersonFeedEvent
	}
	path := fmt.Sprintf("%s?after=%d&limit=1000", route, after)
	read := awaitHorizonRead(t, p.rig.database, reader.name+" on "+route, func() logRead {
		response := wantStatus(t, reader.name+" reads "+path, p.rig.serve(reader.request(t, http.MethodGet, path)), http.StatusOK)
		var events []sessionPersonFeedEvent
		if strings.HasPrefix(route, "/api/v1/") {
			events = decodeBody[[]sessionPersonFeedEvent](t, response)
		} else {
			events = decodeBody[struct {
				Items []sessionPersonFeedEvent `json:"items"`
			}](t, response).Items
		}
		return logRead{text: response.Body.String(), events: events}
	}, func(read logRead) bool {
		return slices.ContainsFunc(read.events, w.isMarker)
	}, func(read logRead) string { return fmt.Sprintf("%d events", len(read.events)) })
	return read.text, read.events
}
