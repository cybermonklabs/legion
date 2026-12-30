//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGlobalChildEventsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, authorized bool) *testserver.SocketClient {
		t.Helper()
		header := apitest.AsUser(apitest.BrokerTestPerson)
		if !authorized {
			header = rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
		}
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			ServedBy(rig.Database).Read()
	}
	after := apitest.EventHead(t, rig.Database)
	inside, outside := dial(t, true), dial(t, false)
	testserver.SubscribeEvents(t, inside, "events", nil)
	testserver.SubscribeEvents(t, outside, "events", nil)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the private parent without access",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "change the public child's status",
		rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	const markerTitle = "End of public child events"
	last := rig.Issue(t, apitest.BrokerTestProject, markerTitle, nil)

	assert := func(t *testing.T, events []json.RawMessage, authorized bool) {
		t.Helper()
		for _, raw := range events {
			var event struct {
				Type     string          `json:"type"`
				IssueKey json.RawMessage `json:"issue_key"`
				Project  *string         `json:"project"`
				Payload  struct {
					Child string `json:"child_key"`
					To    string `json:"to"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "child.status" || event.Payload.Child != child {
				continue
			}
			if event.Payload.To != "in_progress" {
				t.Errorf("visible child status missing: %s", raw)
			}
			if authorized {
				if string(event.IssueKey) != fmt.Sprintf("%q", parent) || event.Project == nil || *event.Project != apitest.PrivateTestProject {
					t.Errorf("authorized reader lost the parent address: %s", raw)
				}
			} else if string(event.IssueKey) != "null" || event.Project == nil || *event.Project != "" || strings.Contains(string(raw), parent) {
				t.Errorf("public child event names its private parent: %s", raw)
			}
			return
		}
		t.Errorf("public child's status event is missing (authorized=%t): %s", authorized, events)
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient) []json.RawMessage {
		t.Helper()
		var events []json.RawMessage
		for {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
				return events
			}
			events = append(events, frame.Event)
		}
	}
	assertSocket := func(t *testing.T, events []json.RawMessage, authorized bool) {
		t.Helper()
		if authorized {
			assert(t, events, true)
			return
		}
		for _, raw := range events {
			if strings.Contains(string(raw), `"child.status"`) || strings.Contains(string(raw), parent) {
				t.Errorf("the reader who does not see the parent got an event of it: %s", raw)
			}
		}
	}
	resume := func(t *testing.T, client *testserver.SocketClient, authorized bool) {
		t.Helper()
		if start := testserver.SubscribeEventsStart(t, client, "events", &after); start.ReplayComplete != authorized {
			t.Fatalf("a resume from before the parent was private began with %+v, want a complete replay only for the reader who still sees it, authorized=%t", start, authorized)
		}
		assertSocket(t, readSocket(t, client), authorized)
	}
	t.Run("live", func(t *testing.T) {
		assertSocket(t, readSocket(t, inside), true)
		if reason := testserver.EndedReasonOf(t, outside.Next(t, "the end of the view of the reader who lost the parent"), "events"); reason != api.LiveEndedBehindForTest {
			t.Fatalf("the view of the reader who lost the parent ended as %q, want %q", reason, api.LiveEndedBehindForTest)
		}
		resume(t, outside, false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			resume(t, dial(t, authorized), authorized)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for _, authorized := range []bool{true, false} {
				body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
					var response *httptest.ResponseRecorder
					if authorized {
						response = rig.AsPerson(t, http.MethodGet, path, nil)
					} else {
						response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
					}
					apitest.RequireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
				var events []json.RawMessage
				var err error
				if base == "/api/v2/events" {
					var page struct{ Items []json.RawMessage }
					err = json.Unmarshal([]byte(body), &page)
					events = page.Items
				} else {
					err = json.Unmarshal([]byte(body), &events)
				}
				if err != nil {
					t.Fatal(err)
				}
				assert(t, events, authorized)
			}
		})
	}
}

func TestLiveProjectionReadsGrantsBeforeALowerEventIDArrives(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Clock: held, LiveSocketClock: held})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent whose project closes", nil)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
		ServedBy(rig.Database).Read()
	testserver.SubscribeEvents(t, client, "events", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	_, warm := testserver.EventOfType(t, client, "events", "issue.created")
	if warm.IssueKey == nil || *warm.IssueKey != child || !strings.Contains(string(warm.Payload), parent) {
		t.Fatalf("the reader did not first receive the child's public parent: %+v %s", warm, warm.Payload)
	}

	ctx := t.Context()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	queued, err := rig.Deps.Events.Append(ctx, tx, core.OwnerEventForTest(core.IssueOwnerForTest(child), "issue.updated",
		model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, map[string]any{"key": child, "parent": parent}))
	if err != nil {
		t.Fatal(err)
	}
	rig.MakePrivate(t)
	if high := apitest.EventHead(t, rig.Database); high <= queued.ID {
		t.Fatalf("the access change id %d must commit ahead of the lower id %d", high, queued.ID)
	}
	apitest.RequireTaken(t, "read the parent after its project closes",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		_, event := testserver.NextEvent(t, client, "events")
		if event.ID < queued.ID {
			continue
		}
		if event.ID != queued.ID || event.IssueKey == nil || *event.IssueKey != child {
			t.Fatalf("the visible queued event %d was lost before the access-change event: %+v", queued.ID, event)
		}
		if strings.Contains(string(event.Payload), parent) {
			t.Errorf("queued event %d named the parent after revocation: %s", event.ID, event.Payload)
		}
		break
	}
}
