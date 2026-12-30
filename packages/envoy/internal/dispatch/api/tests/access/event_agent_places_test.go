//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentframetest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestNoListedEventNamesAHiddenAgent searches the whole bytes of each event in the lists, one event for each place in which
// an event can name an agent. The control in each case is the reader who sees the agent.
func TestNoListedEventNamesAHiddenAgent(t *testing.T) {
	t.Parallel()
	const outside, limited = "bob", "dave"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outside, "full", "")
	limitMember(t, rig.Database, limited, apitest.BrokerTestProject)
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil)
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?"})
	apitest.RequireTaken(t, "ask on the issue", asked, http.StatusCreated)
	scene := agentframetest.Scene{Issue: issue, IssueProject: apitest.BrokerTestProject, Question: apitest.DecodeBody[model.Ask](t, asked).ID,
		AgentProject: apitest.PrivateTestProject, Person: apitest.BrokerTestPerson, Limited: limited,
		Agent: agentframetest.Agent{ID: "the-agent-of-the-hidden-project", Title: "Night watch of the vault"}}
	scene.Seed(t, rig.Database)
	cases := scene.Cases(t)
	after := apitest.EventHead(t, rig.Database)
	ids := make([]int64, len(cases))
	for index, framed := range cases {
		actor, err := json.Marshal(framed.Event.Actor)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(framed.Event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.Database.Pool.QueryRow(t.Context(), `with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`,
			issue, framed.Event.Type, actor, payload).Scan(&ids[index]); err != nil {
			t.Fatalf("store %s: %v", framed.Name, err)
		}
	}
	rig.MakePrivate(t)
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
		for login, reader := range map[string]agentframetest.Reader{apitest.BrokerTestPerson: agentframetest.Inside, outside: agentframetest.Outside, limited: agentframetest.Limited} {
			frames := list(route, login)
			for index, framed := range cases {
				t.Run(route+"/"+string(reader)+"/"+framed.Name, func(t *testing.T) { framed.Check(t, reader, frames[ids[index]]) })
			}
		}
	}
}
