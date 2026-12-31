//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestWorkflowSocketKeepsPublicRecordsAndScopesTheirActors(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Relay: true})
	public := rig.Issue(t, apitest.BrokerTestProject, "Original public work", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Private taking team", nil)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "reader only sees the original issue", rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "approved reader sees the taking team", rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusOK)

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=actor-sight", header).
			ServedBy(rig.Database).Read()
	}
	publicReader, approvedReader := dial(t, apitest.ScopedToken), dial(t, apitest.NamingToken)
	publicAfter := testserver.SubscribeEvents(t, publicReader, "events", nil)
	approvedAfter := testserver.SubscribeEvents(t, approvedReader, "events", nil)

	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	foreignProject := apitest.PrivateTestProject
	actor := model.Actor{Kind: "session", ID: "foreign-workflow-actor", Project: &foreignProject, Proven: true}
	const result = "Original result stays visible"
	owner := model.Event{IssueKey: &public, Project: apitest.BrokerTestProject}
	written := map[int64]model.Event{}
	for _, write := range []model.Event{
		model.WorkflowTaskChanged.New(owner, actor, report.TaskChanged{Task: result}),
		model.WorkflowReportAccepted.New(owner, actor, report.Wake{Run: result, Receipt: "the report's receipt"}),
		model.HandoffRecorded.New(owner, actor, model.HandoffRecordedEventPayload{HandoffID: result, Phase: "implement", Version: 1}),
		model.PlanRecorded.New(owner, actor, model.PlanRecordedEventPayload{PlanRecord: model.PlanRecord{ID: result, Issue: public}}),
	} {
		event, err := rig.Deps.Events.Append(t.Context(), tx, write)
		if err != nil {
			t.Fatalf("append public %s: %v", write.Type, err)
		}
		written[event.ID] = write
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of workflow actor control", nil)

	check := func(t *testing.T, client *testserver.SocketClient, approved bool) {
		t.Helper()
		seen := make(map[int64]bool)
		for range 32 {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == marker {
				if len(seen) != len(written) {
					t.Errorf("received only %d of %d public records", len(seen), len(written))
				}
				return
			}
			wrote, wanted := written[event.ID]
			if !wanted {
				continue
			}
			seen[event.ID] = true
			var observed struct {
				Actor   model.Actor     `json:"actor"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &observed); err != nil {
				t.Fatal(err)
			}
			payload, err := model.DecodeEventPayload(wrote.Type, observed.Payload)
			if err != nil {
				t.Fatalf("decode the served %s payload %s: %v", wrote.Type, observed.Payload, err)
			}
			if served := model.DecodedEventPayload(model.Event{Type: wrote.Type, Payload: payload}); !reflect.DeepEqual(served, wrote.Payload) {
				t.Errorf("%s changed the public result: %+v, want %+v", wrote.Type, served, wrote.Payload)
			}
			if approved {
				if observed.Actor.ID != actor.ID || observed.Actor.Project == nil || *observed.Actor.Project != foreignProject {
					t.Errorf("%s concealed the taking team from its own reader: %+v", wrote.Type, observed.Actor)
				}
			} else if observed.Actor.Kind != "system" || observed.Actor.ID == actor.ID || observed.Actor.Project != nil {
				t.Errorf("%s exposed a private actor on the public record: %+v", wrote.Type, observed.Actor)
			}
		}
		t.Fatal("the public marker did not reach the socket")
	}
	t.Run("live", func(t *testing.T) {
		check(t, publicReader, false)
		check(t, approvedReader, true)
	})
	t.Run("replay", func(t *testing.T) {
		for _, reader := range []struct {
			token    string
			after    int64
			approved bool
		}{{apitest.ScopedToken, publicAfter, false}, {apitest.NamingToken, approvedAfter, true}} {
			client := dial(t, reader.token)
			if start := testserver.SubscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("resume could not include the original public writes: %+v", start)
			}
			check(t, client, reader.approved)
		}
	})
}
