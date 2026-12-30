//go:build testhooks

package conversations_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestALimitedMemberReadsARowOfNoProjectOnlyAsItsParty(t *testing.T) {
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	const session = "session-of-no-project"
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "dave", "full", "")
	apitest.SeedExec(t, rig.Database, "a session of no project and no person", `insert into agent_sessions (id) values ($1)`, session)
	type message struct{ id, person, words string }
	var messages []message
	for _, person := range []string{"alice", "bob"} {
		words := person + "'s own direct words."
		id := testserver.CreatedID(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
			map[string]any{"body": words, "delivery": "btw"}, person))
		messages = append(messages, message{id: id, person: person, words: words})
	}
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "restricted", "")
	}
	for index, stored := range messages {
		var project *string
		var owner string
		var parties []string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key, owner, parties from messages where id = $1`, stored.id).Scan(&project, &owner, &parties); err != nil {
			t.Fatal(err)
		}
		if project != nil || owner != "person:"+stored.person || !slices.Equal(parties, []string{"person:" + stored.person}) {
			t.Fatalf("%s's message: project=%v owner=%q parties=%v; want its writer as its only person party", stored.person, project, owner, parties)
		}
		other := messages[1-index].person
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/messages/" + stored.id
			for _, reader := range []string{stored.person, "dave"} {
				read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader)
				apitest.RequireTaken(t, reader+" reads "+stored.person+"'s message", read, http.StatusOK)
				if !strings.Contains(read.Body.String(), stored.words) {
					t.Errorf("%s's message as %s lacks its words: %s", stored.person, reader, read.Body)
				}
			}
			hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, other)
			if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), stored.words) {
				t.Errorf("%s reads %s's message: %d %s", other, stored.person, hidden.Code, hidden.Body)
			}
		}
	}
}

func TestASessionNameDoesNotGrantAnotherPersonsDirectWords(t *testing.T) {
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	const session = "shared-direct-session"
	const words = "Alice's own direct words."
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	apitest.SeedExec(t, rig.Database, "the session used by different people", `insert into agent_sessions (id, person) values ($1, null)`, session)
	id := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{"body": words, "delivery": "btw"}))
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "restricted", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + id + "?session=" + session
		inside := rig.AsPerson(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "the person party reads their direct words", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the writer's direct read lacks its words: %s", inside.Body)
		}
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("another person naming the same session: %d %s", hidden.Code, hidden.Body)
		}
	}
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	answer.Session, answer.Person = session, "bob"
	const token = "another-person-of-the-same-session"
	rig.Broker.Says(token, answer)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + id + "?session=" + session
		hidden := rig.Send(t, token, http.MethodGet, path, nil)
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("another credential proving the same session: %d %s", hidden.Code, hidden.Body)
		}
	}
}

func TestConversationBroadcastsUseTheirWritersProtection(t *testing.T) {
	const session = "broadcast-recipient"
	const words = "A broadcast held to the private project."
	const writerPerson = "writer@example.com"
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		session: {Title: session, Capabilities: []string{"btw"}},
	})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	testserver.SeedMember(t, rig.Database, rig.Deps, writerPerson, "restricted", apitest.PrivateTestProject)
	storetest.CompleteSessionHistory(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "the broadcast recipient", `insert into agent_sessions (id, person) values ($1, $2)`, session, writerPerson)
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private broadcast", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.PrivateTestProject},
	}, writerPerson)
	apitest.RequireTaken(t, "mint the broadcast writer", minted, http.StatusCreated)
	writer := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	created := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": words, "delivery": "btw", "session_ids": []string{session},
	}, writer)
	id := testserver.CreatedID(t, created)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/broadcasts/" + id
		inside := rig.AsPerson(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "member reads the private broadcast", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("private broadcast read lacks its words: %s", inside.Body)
		}
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("outsider reads private broadcast: %d %s", hidden.Code, hidden.Body)
		}
		listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/broadcasts", nil, "bob")
		apitest.RequireTaken(t, "outsider lists visible broadcasts", listed, http.StatusOK)
		if strings.Contains(listed.Body.String(), words) || strings.Contains(listed.Body.String(), id) {
			t.Errorf("broadcast list disclosed private content: %s", listed.Body)
		}
	}
}
