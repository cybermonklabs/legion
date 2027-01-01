//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func readMarksOf(t *testing.T, client *testserver.SocketClient, person, marker string) (sessions, frames []string) {
	t.Helper()
	for {
		frame, event := testserver.NextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == marker {
			slices.Sort(sessions)
			return sessions, frames
		}
		var mark model.UserAgentStateEventPayload
		if event.Type != "user_agent_state.updated" || json.Unmarshal(event.Payload, &mark) != nil || mark.Login != person {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(frame.Event, &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "id")
		delete(fields, "created_at")
		alike, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, mark.SessionID)
		frames = append(frames, strings.ReplaceAll(string(alike), mark.SessionID, "<session>"))
	}
}

func serveSockets(t *testing.T, rig *testserver.PrivateProjectRig) (dial func(http.Header) *testserver.SocketClient) {
	t.Helper()
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	return func(header http.Header) *testserver.SocketClient {
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=dev", header).ServedBy(rig.Database).Read()
	}
}

func TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker(t *testing.T) {
	t.Parallel()
	const hidden, missing, visible = "hidden-own-mark-session", "absent-own-mark-session", "visible-own-mark-session"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for _, login := range []string{"bob", "dave"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	apitest.SeedSession(t, rig.Database, hidden, apitest.PrivateTestProject)
	apitest.SeedSession(t, rig.Database, visible, apitest.BrokerTestProject)
	rig.MakePrivate(t)
	dial := serveSockets(t, rig)

	const bobSessionToken = "bob-session-token-with-person-scope"
	bobSession := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	bobSession.Person, bobSession.Session = "bob", "bob-person-scoped-session"
	rig.Broker.Says(bobSessionToken, bobSession)
	user := func(login string) func() http.Header {
		return func() http.Header { return apitest.AsUser(login) }
	}
	personal := func(scopes ...string) func() http.Header {
		token := testserver.PersonalTokenOwnedBy(t, rig.Database, "bob", scopes...)
		return func() http.Header { return apitest.WithBearer(token) }
	}
	broker := func(token string) func() http.Header {
		return func() http.Header { return rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header }
	}
	every := []string{missing, hidden, visible}
	readers := []struct {
		name   string
		header func() http.Header
		maker  bool
		want   []string
	}{
		{"bob", user("bob"), true, every},
		{"bob's personal token with the person scope", personal(model.ScopePerson), false, []string{visible}},
		{"bob's broker token with the person scope", broker(bobSessionToken), false, []string{visible}},
		{"bob's agent without the person scope", personal(), false, []string{visible}},
		{"dave", user("dave"), false, []string{visible}},
		{"alice, who sees every project", user("alice"), false, []string{hidden, visible}},
		{"alice's agent of the public project", broker(apitest.ScopedToken), false, []string{visible}},
	}
	after := apitest.EventHead(t, rig.Database)
	clients := make([]*testserver.SocketClient, len(readers))
	for index, reader := range readers {
		clients[index] = dial(reader.header())
		testserver.SubscribeEvents(t, clients[index], "events", nil)
	}
	for _, session := range []string{hidden, missing, visible} {
		apitest.RequireTaken(t, "pin "+session, apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
			"/api/v1/me/agents/"+session+"/state", map[string]any{"pinned": true}, "bob"), http.StatusOK)
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of agent marks", nil)
	for index, reader := range readers {
		replayed := dial(reader.header())
		testserver.SubscribeEvents(t, replayed, "events", &after)
		slices.Sort(reader.want)
		for where, client := range map[string]*testserver.SocketClient{"live feed": clients[index], "replay": replayed} {
			got, frames := readMarksOf(t, client, "bob", marker)
			if !reader.maker {
				got = slices.DeleteFunc(got, func(session string) bool { return session == missing })
			}
			if !slices.Equal(got, reader.want) {
				t.Errorf("the %s gives %s bob's marks on %v, want %v", where, reader.name, got, reader.want)
			}
			if alike := slices.Compact(frames); len(alike) > 1 {
				t.Errorf("the %s of %s tells one of bob's marks from another: %s", where, reader.name, alike)
			}
		}
	}
}
