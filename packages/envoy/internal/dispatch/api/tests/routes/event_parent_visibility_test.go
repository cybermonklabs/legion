//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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
	inside := dial(t, true)
	testserver.SubscribeEvents(t, inside, "events", nil)
	rig.MakePrivate(t)
	outside := dial(t, false)
	testserver.SubscribeEvents(t, outside, "events", nil)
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
	t.Run("live", func(t *testing.T) {
		assertSocket(t, readSocket(t, inside), true)
		assertSocket(t, readSocket(t, outside), false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := dial(t, authorized)
			if start := testserver.SubscribeEventsStart(t, client, "events", &after); start.ReplayComplete != authorized {
				t.Fatalf("a resume from before the parent was private began with %+v, want a complete replay only for the reader who still sees it, authorized=%t", start, authorized)
			}
			assertSocket(t, readSocket(t, client), authorized)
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

func TestGlobalChildEventsConcealPrivateChild(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	publicChild := rig.Issue(t, apitest.BrokerTestProject, "Public child", nil)
	privateChild := rig.Issue(t, apitest.PrivateTestProject, "Private child", nil)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the visible parent",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusOK)
	apitest.RequireTaken(t, "read the private child without access",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+privateChild, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "read the private child with access",
		rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v1/issues/"+privateChild, nil), http.StatusOK)

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			ServedBy(rig.Database).Read()
	}
	const sub = "events"
	outside, inside := dial(t, apitest.ScopedToken), dial(t, apitest.NamingToken)
	outsideAfter := testserver.SubscribeEvents(t, outside, sub, nil)
	insideAfter := testserver.SubscribeEvents(t, inside, sub, nil)

	for _, child := range []string{publicChild, privateChild} {
		for _, write := range []struct {
			name   string
			fields map[string]any
		}{
			{"link", map[string]any{"parent": parent}},
			{"change status of", map[string]any{"status": "in_progress"}},
			{"unlink", map[string]any{"parent": nil}},
		} {
			apitest.RequireTaken(t, write.name+" "+child,
				rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, write.fields), http.StatusOK)
		}
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of public and private child events", nil)

	checkThroughMarker := func(t *testing.T, client *testserver.SocketClient, seesPrivate bool) {
		t.Helper()
		seen := map[string][]string{}
		for {
			frame, event := testserver.NextEvent(t, client, sub)
			if event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == marker {
				break
			}
			if !strings.HasPrefix(event.Type, "child.") {
				continue
			}
			var payload struct {
				Child string `json:"child_key"`
				To    string `json:"to"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("decode child event %d: %v", event.ID, err)
			}
			if !seesPrivate && payload.Child == privateChild {
				t.Errorf("signed reader without access received %s for private child %s: %s", event.Type, privateChild, frame.Event)
				continue
			}
			if event.IssueKey == nil || *event.IssueKey != parent || (payload.Child != publicChild && payload.Child != privateChild) {
				t.Errorf("unexpected child event before marker %s: %s", marker, frame.Event)
				continue
			}
			if event.Type == "child.status" && payload.To != "in_progress" {
				t.Errorf("child status did not change to in_progress: %s", frame.Event)
			}
			seen[payload.Child] = append(seen[payload.Child], event.Type)
		}
		want := []string{"child.added", "child.status", "child.removed"}
		if got := seen[publicChild]; !slices.Equal(got, want) {
			t.Errorf("public child %s events before marker %s = %v, want %v", publicChild, marker, got, want)
		}
		if got := seen[privateChild]; seesPrivate && !slices.Equal(got, want) {
			t.Errorf("private child %s events before marker %s = %v, want %v", privateChild, marker, got, want)
		}
	}
	t.Run("live", func(t *testing.T) {
		checkThroughMarker(t, outside, false)
		checkThroughMarker(t, inside, true)
	})
	t.Run("replay", func(t *testing.T) {
		for _, reader := range []struct {
			token       string
			after       int64
			seesPrivate bool
		}{
			{apitest.ScopedToken, outsideAfter, false},
			{apitest.NamingToken, insideAfter, true},
		} {
			client := dial(t, reader.token)
			start := testserver.SubscribeEventsStart(t, client, sub, &reader.after)
			if !start.ReplayComplete || start.Since != strconv.FormatInt(reader.after, 10) {
				t.Fatalf("events_start = %+v, want complete replay from %d", start, reader.after)
			}
			checkThroughMarker(t, client, reader.seesPrivate)
		}
	})
}

func TestChildRemovalReplaysAndRereadsAfterAccessChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	root := rig.Issue(t, apitest.BrokerTestProject, "Visible ancestor", nil)
	next := rig.Issue(t, apitest.BrokerTestProject, "Current visible ancestor", nil)
	middle := rig.Issue(t, apitest.PrivateTestProject, "Private ancestor", map[string]any{"parent": root})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", map[string]any{"parent": middle})
	child := rig.Issue(t, apitest.BrokerTestProject, "Departing child", map[string]any{"parent": parent})
	after := apitest.EventHead(t, rig.Database)
	apitest.RequireTaken(t, "unlink the child", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+child,
		map[string]any{"parent": nil}), http.StatusOK)
	queue := func(t *testing.T, kinds ...string) []core.QueuedLiveEvent {
		t.Helper()
		rows, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, 0, time.Time{}, apitest.EventHead(t, rig.Database), core.MaxEventReplay)
		if err != nil {
			t.Fatal(err)
		}
		var frames []core.QueuedLiveEvent
		for _, event := range rows {
			if event.ID <= after || !slices.Contains(kinds, event.Type) {
				continue
			}
			encoded, err := core.EncodeLiveEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			frames = append(frames, api.LiveEventFrameAtForTest("events", events.RelayedEvent{Event: event, Encoded: encoded}, nil))
		}
		return frames
	}
	frames := queue(t, "child.removed")
	if len(frames) != 1 || !strings.Contains(string(frames[0].Wire.Event), middle) {
		t.Fatalf("expected one queued removal naming %s before revocation, got %+v", middle, frames)
	}
	apitest.RequireTaken(t, "move the ancestor after the removal was queued",
		rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+middle, map[string]any{"parent": next}), http.StatusOK)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the ancestor after revocation",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+middle, nil), http.StatusNotFound)
	check := func(t *testing.T, frame core.LiveEventFrame) {
		t.Helper()
		var event struct {
			IssueKey string `json:"issue_key"`
			Payload  struct {
				Child     string   `json:"child_key"`
				Ancestors []string `json:"ancestors"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatal(err)
		}
		if event.IssueKey != parent || event.Payload.Child != child || len(event.Payload.Ancestors) != 1 ||
			event.Payload.Ancestors[0] != next || strings.Contains(string(frame.Event), middle) {
			t.Fatalf("removal must name parent %s, child %s and only current visible ancestor %s: %s", parent, child, next, frame.Event)
		}
	}
	t.Run("replay", func(t *testing.T) {
		server := httptest.NewServer(rig.Handler)
		testcleanup.Add(t, server.Close)
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			ServedBy(rig.Database).Read()
		if start := testserver.SubscribeEventsStart(t, client, "events", &after); start.ReplayComplete {
			t.Fatalf("a resume from before the reader lost %s began with %+v, want an incomplete replay that tells it to read again",
				apitest.PrivateTestProject, start)
		}
		frame, _ := testserver.EventOfType(t, client, "events", "child.removed")
		check(t, frame)
	})
	t.Run("reread", func(t *testing.T) {
		ctx := core.WithHeldViewer(t.Context(), model.Viewer{Sees: []string{apitest.BrokerTestProject}})
		if err := api.SocketEventDeliveryRereadDiscardedForTest(rig.Served, ctx, after, frames); err != nil {
			t.Fatal(err)
		}
		check(t, frames[0].Wire)
	})
	t.Run("reread drops a hidden child", func(t *testing.T) {
		queued := queue(t, "child.added", "child.removed")
		childOf := func(frame core.QueuedLiveEvent) string {
			var event struct {
				Payload struct {
					Child string `json:"child_key"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(frame.Wire.Event, &event); err != nil {
				t.Fatal(err)
			}
			return event.Payload.Child
		}
		if len(queued) != 3 || childOf(queued[0]) != child || childOf(queued[1]) != middle || childOf(queued[2]) != middle {
			t.Fatalf("expected the queued removal of %s, then the move of %s from %s to %s, got %+v", child, middle, root, next, queued)
		}
		ctx := core.WithHeldViewer(t.Context(), model.Viewer{Sees: []string{apitest.BrokerTestProject}})
		if err := api.SocketEventDeliveryRereadDiscardedForTest(rig.Served, ctx, after, queued); err != nil {
			t.Fatal(err)
		}
		check(t, queued[0].Wire)
		for _, frame := range queued[1:] {
			if frame.Wire.Event != nil {
				t.Errorf("the reread kept event %d, whose child %s is in %s, for a reader who sees only %s: %s",
					frame.Position, middle, apitest.PrivateTestProject, apitest.BrokerTestProject, frame.Wire.Event)
			}
		}
	})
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
		model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, model.IssueEventPayload{Issue: model.Issue{Key: child, Parent: &parent}}))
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
