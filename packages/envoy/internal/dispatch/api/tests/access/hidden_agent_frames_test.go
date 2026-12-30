//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agentframetest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestNoEventNamesAHiddenAgent searches the whole bytes of each event that a reader gets in the lists, as it is written on the live
// socket and in its replay: one event for each place in which an event can name an agent. The control in each case is the reader who
// sees the agent. A limited member has no live socket, so an agent that is held to the one project reads there.
func TestNoEventNamesAHiddenAgent(t *testing.T) {
	t.Parallel()
	const outside, limited = "bob", "dave"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outside, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "full", "")
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil)
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?"})
	apitest.RequireTaken(t, "ask on the issue", asked, http.StatusCreated)
	scene := agentframetest.Scene{Issue: issue, IssueProject: apitest.BrokerTestProject, Question: apitest.DecodeBody[model.Ask](t, asked).ID,
		AgentProject: apitest.PrivateTestProject, Person: apitest.BrokerTestPerson, Limited: limited,
		Agent: agentframetest.Agent{ID: "the-agent-of-the-hidden-project", Title: "Night watch of the vault"}}
	scene.Seed(t, rig.Database)
	cases := scene.Cases(t)
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "an agent of one project", "scopes": []string{}, "projects": []string{apitest.BrokerTestProject}}, limited)
	apitest.RequireTaken(t, "mint the token of an agent that is held to one project", minted, http.StatusCreated)
	held := apitest.WithBearer(apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token)
	dial := func(login string) *testserver.SocketClient {
		t.Helper()
		header := apitest.AsUser(login)
		if login == limited {
			header = held
		}
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=hidden-agent-test",
			header).ServedBy(rig.Database).Read()
	}
	readTo := func(client *testserver.SocketClient, last int64, frames map[int64][]byte) {
		t.Helper()
		for {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.ID == last {
				return
			}
			frames[event.ID] = frame.Event
		}
	}
	readers := map[string]agentframetest.Reader{apitest.BrokerTestPerson: agentframetest.Inside, outside: agentframetest.Outside, limited: agentframetest.Held}
	live, written, replayed := map[string]*testserver.SocketClient{}, map[string]map[int64][]byte{}, map[string]map[int64][]byte{}
	for login := range readers {
		live[login], written[login], replayed[login] = dial(login), map[int64][]byte{}, map[int64][]byte{}
		testserver.SubscribeEvents(t, live[login], "events", nil)
	}
	after := apitest.EventHead(t, rig.Database)
	ids := make([]int64, len(cases))
	var last int64
	appended := func(event model.Event) int64 {
		t.Helper()
		var stored model.Event
		if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) (err error) {
			stored, err = rig.Deps.Events.Append(t.Context(), tx, event)
			return err
		}); err != nil {
			t.Fatalf("append %s: %v", event.Type, err)
		}
		return stored.ID
	}
	for index, framed := range cases {
		ids[index] = appended(framed.Event)
		if (index+1)%32 != 0 && index+1 != len(cases) {
			continue
		}
		last = appended(agentframetest.Event(t, issue, "issue.updated", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, `{"key":"`+issue+`"}`))
		for login := range readers {
			readTo(live[login], last, written[login])
		}
	}
	for login := range readers {
		client := dial(login)
		if start := testserver.SubscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("the replay to %s left out events: %+v", login, start)
		}
		readTo(client, last, replayed[login])
	}
	for way, frames := range map[string]map[string]map[int64][]byte{"live": written, "replay": replayed} {
		for login, reader := range readers {
			for index, framed := range cases {
				t.Run(way+"/"+string(reader)+"/"+framed.Name, func(t *testing.T) { framed.Check(t, reader, frames[login][ids[index]]) })
			}
		}
	}

	readers[limited] = agentframetest.Limited
	limitMember(t, rig.Database, limited, apitest.BrokerTestProject)
	testserver.SettleServed(t, rig.Served)
	const page = "the page before its answer"
	list := func(route, login string) map[int64][]byte {
		t.Helper()
		served := map[int64][]byte{}
		keep := func(row []byte) int64 {
			var event struct{ ID, Seq int64 }
			var frame bytes.Buffer
			if json.Unmarshal(row, &event) != nil || json.Compact(&frame, row) != nil {
				t.Fatalf("%s for %s: %s", route, login, row)
			}
			served[event.ID] = frame.Bytes()
			if strings.Contains(route, "/issues/") {
				return event.Seq
			}
			return event.ID
		}
		if route == page {
			request := testserver.WithAdmittedCaller(t, rig.Served, apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/events/log", nil, "", ""), login))
			reader := rig.Served.RequestReader(request)
			ctx := core.WithRequestViewer(api.ServerRequestContextForTest(rig.Served, request.Context()), reader)
			events, err := api.ServerReadEventsAfterIDForTest(rig.Served, ctx, reader, after, apitest.EventHead(t, rig.Database), core.MaxEventReplayForTest)
			if err != nil {
				t.Fatalf("read the page of %s: %v", login, err)
			}
			for _, event := range events {
				row, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				keep(row)
			}
			return served
		}
		cursor := after
		if strings.Contains(route, "/issues/") {
			cursor = 0
		}
		for {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=%d", route, cursor, core.MaxEventPageForTest), nil, login)
			apitest.RequireTaken(t, "read "+route+" as "+login, response, http.StatusOK)
			var rows []json.RawMessage
			if strings.HasPrefix(route, "/api/v1/") {
				rows = apitest.DecodeBody[[]json.RawMessage](t, response)
			} else {
				rows = apitest.DecodeBody[struct {
					Items []json.RawMessage `json:"items"`
				}](t, response).Items
			}
			for _, row := range rows {
				cursor = keep(row)
			}
			if len(rows) < core.MaxEventPageForTest {
				return served
			}
		}
	}
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events", page} {
		for login, reader := range readers {
			frames := list(route, login)
			for index, framed := range cases {
				if framed.Event.IssueKey == nil && strings.Contains(route, "/issues/") {
					continue
				}
				t.Run(route+"/"+string(reader)+"/"+framed.Name, func(t *testing.T) { framed.Check(t, reader, frames[ids[index]]) })
			}
		}
	}
}
