package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASessionThatLostItsProjectSendsNoDirectMessageAndNoBroadcast: a session was placed in a
// project that is private now, and its person is off the project's list. A direct message gets one
// refusal, whoever it addresses, and so does a broadcast that reaches somebody. Neither stores
// anything. Something hidden that the request names is refused first, as a missing one is. The
// session's comment on a visible issue and its answer to a message that it got are taken.
func TestASessionThatLostItsProjectSendsNoDirectMessageAndNoBroadcast(t *testing.T) {
	t.Parallel()
	const (
		bob     = "bob@example.com"
		sender  = "session-that-lost-its-project"
		visible = "session-of-the-public-project"
		hidden  = "session-of-the-private-project"
		placing = "a-token-that-places-the-session"
		listing = "a-token-that-lists-the-project"
		bare    = "a-token-that-names-no-project"
	)
	session := fakeSession{capabilities: []string{"btw"}}
	listener := newQueueingListener(t, map[string]fakeSession{sender: session, visible: session, hidden: session})
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.url})
	seedMember(t, rig.database, rig.deps, bob, "full", privateTestProject)
	placer := liveNamedToken(rig.caller.jkt)
	placer.Session, placer.Person, placer.Projects = sender, bob, []string{privateTestProject}
	rig.broker.Says(placing, placer)
	for token, projects := range map[string][]string{listing: {privateTestProject}, bare: nil} {
		answer := personScopedTokenAnswer(rig.caller.jkt)
		answer.Session, answer.Person, answer.Projects = sender, bob, projects
		rig.broker.Says(token, answer)
	}
	requireTaken(t, "place the session", rig.send(t, placing, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	seedExec(t, rig.database, "the two recipients", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice'), ($3, $4, true, 'alice')`, visible, brokerTestProject, hidden, privateTestProject)

	direct := func(token, version, recipient string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, token, http.MethodPost, "/api/"+version+"/agents/"+recipient+"/messages",
			map[string]any{"body": "What the session found.", "delivery": "btw"})
	}
	broadcast := func(token, version, recipient string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, token, http.MethodPost, "/api/"+version+"/broadcasts",
			map[string]any{"body": "What the session found.", "delivery": "btw", "session_ids": []string{recipient}})
	}
	requireSent := func(when, token string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			requireTaken(t, when+", a direct message on "+version, direct(token, version, visible), http.StatusCreated)
			requireTaken(t, when+", a broadcast on "+version, broadcast(token, version, visible), http.StatusCreated)
		}
	}

	requireSent("with nothing private", bare)
	rig.makePrivate(t)
	requireSent("while the token lists the project and the person is a member", listing)

	issue := rig.issue(t, brokerTestProject, "Visible work", nil)
	fromAlice := func(recipient string) string {
		t.Helper()
		id := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+recipient+"/messages",
			map[string]any{"body": "What did you find?", "delivery": "btw"}))
		if state := awaitAttemptSettled(t, rig.database, id, "", 1); state != model.DeliveryStateSent {
			t.Fatalf("the message to %s is %s, want it sent", recipient, state)
		}
		return id
	}
	asked := map[string]string{"v1": fromAlice(sender), "v2": fromAlice(sender)}
	hiddenMessage := fromAlice(hidden)
	accessWrite(t, rig.database, "take the person off the project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, bob,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})

	before := storedSends(t, rig)
	for _, version := range []string{"v1", "v2"} {
		for _, token := range []string{bare, listing} {
			refusal := direct(token, version, visible)
			requireTaken(t, token+" sends a direct message on "+version, refusal, http.StatusForbidden)
			if code := responseCode(t, refusal); code != "SESSION_PROJECT_HIDDEN" || !strings.Contains(refusal.Body.String(), "start a new session") {
				t.Errorf("the refusal on %s is %s, want SESSION_PROJECT_HIDDEN, saying to start a new session", version, refusal.Body)
			}
			requireNoneOf(t, "the refusal on "+version, refusal.Body.String(), privateTestProject, sender, visible)
			for what, other := range map[string]*httptest.ResponseRecorder{
				"a direct message to a hidden session":         direct(token, version, hidden),
				"a direct message to an id that nobody has":    direct(token, version, missingResult),
				"a broadcast to a session that the token sees": broadcast(token, version, visible),
			} {
				if other.Code != refusal.Code || other.Body.String() != refusal.Body.String() {
					t.Errorf("%s with %s on %s = %d %s, want the refusal %s", what, token, version, other.Code, other.Body, refusal.Body)
				}
			}
			requireOneRefusal(t, "a broadcast to a hidden session alone on "+version, hidden, http.StatusBadRequest,
				func(recipient string) *httptest.ResponseRecorder { return broadcast(token, version, recipient) })
			requireOneRefusal(t, "a direct message that answers a hidden message on "+version, hiddenMessage, http.StatusBadRequest,
				func(parent string) *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPost, "/api/"+version+"/agents/"+hidden+"/messages",
						map[string]any{"body": "What the session found.", "delivery": "btw", "in_reply_to": parent})
				})
		}
	}
	if after := storedSends(t, rig); after != before {
		t.Errorf("the refused sends stored %d rows, want none", after-before)
	}

	for _, version := range []string{"v1", "v2"} {
		requireTaken(t, "the session comments on a visible issue on "+version, rig.send(t, bare, http.MethodPost, "/api/"+version+"/issues/"+issue+"/comments",
			map[string]any{"body": "The visible work goes on.", "actor": model.Actor{Kind: "session", ID: sender}}), http.StatusCreated)
		requireTaken(t, "the session answers the message that it got on "+version,
			sendAsReceiver(t, rig, bare, sender, "", version, asked[version], receiverCalls(version)["reply"]), http.StatusCreated)
	}
}

// TestATokenThatOnlyNamesAHiddenSessionSendsNothing: a personal token names a session in ?session=
// and proves none. Where that session is hidden from the token's person, a send answers as for a
// missing row and stores nothing. Where nobody has the id, the same send is taken, so the token's
// person can tell the two apart.
func TestATokenThatOnlyNamesAHiddenSessionSendsNothing(t *testing.T) {
	t.Parallel()
	const (
		bob     = "bob@example.com"
		visible = "session-of-the-public-project"
		hidden  = "session-of-the-private-project"
	)
	session := fakeSession{capabilities: []string{"btw"}}
	listener := newQueueingListener(t, map[string]fakeSession{visible: session, hidden: session})
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.url})
	seedMember(t, rig.database, rig.deps, bob, "full", "")
	seedExec(t, rig.database, "the two sessions", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice'), ($3, $4, true, 'alice')`, visible, brokerTestProject, hidden, privateTestProject)
	token := mintPersonalToken(t, rig.handler, bob, "a token that names sessions", []string{model.ScopePerson}).Token
	rig.makePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		for path, body := range map[string]map[string]any{
			"/agents/" + visible + "/messages": {"body": "What the session found.", "delivery": "btw"},
			"/broadcasts":                      {"body": "What the session found.", "delivery": "btw", "session_ids": []string{visible}},
		} {
			send := func(named string) *httptest.ResponseRecorder {
				t.Helper()
				return tokenRequest(t, rig.handler, http.MethodPost, "/api/"+version+path+"?session="+named, body, token, "")
			}
			what := "POST /api/" + version + path
			before := storedSends(t, rig)
			refusal := send(hidden)
			requireTaken(t, what+" that names the hidden session", refusal, http.StatusNotFound)
			if code := responseCode(t, refusal); code != "NOT_FOUND" {
				t.Errorf("%s that names the hidden session = %s, want NOT_FOUND", what, refusal.Body)
			}
			requireNoneOf(t, what, refusal.Body.String(), privateTestProject)
			if after := storedSends(t, rig); after != before {
				t.Errorf("%s that names the hidden session stored %d rows, want none", what, after-before)
			}
			requireTaken(t, what+" that names an id that nobody has", send(uuid.NewString()), http.StatusCreated)
		}
	}
}

func storedSends(t *testing.T, rig *privateProjectRig) int64 {
	t.Helper()
	return countRows(t, rig.database, `select (select count(*) from messages) + (select count(*) from broadcasts)`)
}
