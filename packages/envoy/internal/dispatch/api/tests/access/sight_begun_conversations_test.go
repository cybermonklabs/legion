//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type begunConversation struct {
	root, answer, word string
}

// TestAnAgentFindsNoConversationWhoseAnswersItMayNotRead: an agent writes to an agent of HIDDEN as its person, and that one answers.
// The asking agent reads its own message, and its person's lists hold no such conversation for it, whether the person is on the
// project's list or not. The agent that a conversation is addressed to keeps it there, also where an agent of HIDDEN began it.
func TestAnAgentFindsNoConversationWhoseAnswersItMayNotRead(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := testserver.SightFixtureOn(t, sightTourRig(tour), nil)
	const outsidersAgent, membersAgent, addressedAgent = "session-that-asks-for-the-outsider", "session-that-asks-for-the-member", "session-that-a-hidden-one-asks"
	type caller struct {
		name    string
		request func(method, path string, body any) *http.Request
	}
	person := func(login string) caller {
		return caller{login, func(method, path string, body any) *http.Request {
			return apitest.NewDispatchRequest(t, method, path, body, login)
		}}
	}
	agent := func(session, login, project string) caller {
		if project != apitest.SightHidden {
			apitest.SeedExec(t, f.Rig.Database, "place a visible agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
		}
		if err := access.TieSession(t.Context(), f.Rig.Database.Pool, session, login); err != nil {
			t.Fatal(err)
		}
		broker := testserver.NewBrokerCaller(t)
		answer := apitest.PersonScopedTokenAnswer(broker.Jkt)
		answer.Session, answer.Person, answer.Projects = session, login, []string{project}
		tour.BrokerSays("token-of-"+session, answer)
		return caller{session, func(method, path string, body any) *http.Request {
			return broker.Presenting(t, method, path, "token-of-"+session, body)
		}}
	}
	outsider, member := person(apitest.SightOutsider), person(apitest.SightControl)
	asking, listed := agent(outsidersAgent, apitest.SightOutsider, apitest.SightSeen), agent(membersAgent, apitest.SightControl, apitest.SightSeen)
	addressed, hidden := agent(addressedAgent, apitest.SightControl, apitest.SightSeen), agent(apitest.SightHiddenSession, apitest.SightControl, apitest.SightHidden)

	serve := func(by caller, method, path string, body any) *httptest.ResponseRecorder {
		request := by.request(method, path, body)
		if method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	write := func(by caller, path string, body map[string]any) string {
		t.Helper()
		response := serve(by, http.MethodPost, path, body)
		var made struct {
			ID string `json:"id"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil || made.ID == "" {
			t.Fatalf("%s writes to %s: %d %.500s, want 201 and an id", by.name, path, response.Code, response.Body.String())
		}
		return made.ID
	}
	begin := func(by, to caller, word string) begunConversation {
		t.Helper()
		root := write(by, "/api/v1/agents/"+to.name+"/messages", map[string]any{"body": "Which port is it?", "delivery": "btw"})
		return begunConversation{root, write(to, "/api/v1/messages/"+root+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": to.name}, "attempt": 1, "body": "It is: " + word + "."}), word}
	}
	askedForTheOutsider := begin(asking, hidden, "answeredtotheoutsider")
	askedForTheMember := begin(listed, hidden, "answeredtothemember")
	askedByHidden := begin(hidden, addressed, "answeredtothehiddenone")
	conversations := []begunConversation{askedForTheOutsider, askedForTheMember, askedByHidden}

	readers := []struct {
		caller
		finds []begunConversation
	}{
		{asking, nil},
		{outsider, nil},
		{listed, nil},
		{addressed, []begunConversation{askedByHidden}},
		{hidden, []begunConversation{askedForTheMember, askedByHidden}},
		{member, []begunConversation{askedForTheMember, askedByHidden}},
	}
	wantIn := func(paths ...string) {
		t.Helper()
		for _, reader := range readers {
			for _, path := range paths {
				response := serve(reader.caller, http.MethodGet, path, nil)
				if response.Code != http.StatusOK {
					t.Fatalf("%s reads %s: %d %.500s, want 200", reader.name, path, response.Code, response.Body.String())
				}
				held := map[string]bool{}
				for _, conversation := range reader.finds {
					held[conversation.root] = true
				}
				for _, conversation := range conversations {
					for what, text := range map[string]string{"first message": conversation.root, "answer": conversation.answer, "answer's words": conversation.word} {
						if strings.Contains(response.Body.String(), text) != held[conversation.root] {
							t.Errorf("%s reads %s, which holds the %s %s: %t, want %t", reader.name, path, what, text, !held[conversation.root], held[conversation.root])
						}
					}
				}
			}
		}
	}
	for asker, conversation := range map[*caller]begunConversation{&asking: askedForTheOutsider, &listed: askedForTheMember} {
		if own := serve(*asker, http.MethodGet, "/api/v1/messages/"+conversation.root, nil); own.Code != http.StatusOK {
			t.Errorf("%s reads the message that it wrote: %d %s, want 200", asker.name, own.Code, own.Body.String())
		}
	}
	for _, state := range []string{"inbox", "unread"} {
		wantIn("/api/v1/me/replies?kind=agent&state="+state, "/api/v2/me/threads?kind=agent&state="+state)
	}

	for login, begun := range map[string][]string{
		apitest.SightOutsider: {askedForTheOutsider.root},
		apitest.SightControl:  {askedForTheMember.root, askedByHidden.root},
	} {
		apitest.SeedExec(t, f.Rig.Database, "dismiss the conversations of "+login, `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) select $1, unnest($2::uuid[]), now()`,
			model.CanonicalLogin(login), begun)
	}
	wantIn("/api/v1/me/replies?kind=agent&state=dismissed", "/api/v2/me/threads?kind=agent&state=dismissed",
		"/api/v2/me/threads?kind=agent&state=dismissed&after=2000-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000")
}
