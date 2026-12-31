//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func liveSocketsOf(t *testing.T, rig *testserver.PrivateProjectRig) func(t *testing.T, authorized bool) *testserver.SocketClient {
	t.Helper()
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	return func(t *testing.T, authorized bool) *testserver.SocketClient {
		t.Helper()
		header := apitest.AsUser(apitest.BrokerTestPerson)
		if !authorized {
			header = rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
		}
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			ServedBy(rig.Database).Read()
	}
}

func TestAnEventThatDoesNotDecodeConcealsAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	private := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Public issue", nil)
	dial := liveSocketsOf(t, rig)
	after := apitest.EventHead(t, rig.Database)
	inside := dial(t, true)
	testserver.SubscribeEvents(t, inside, "events", nil)
	rig.MakePrivate(t)
	outside := dial(t, false)
	testserver.SubscribeEvents(t, outside, "events", nil)

	references := fmt.Sprintf(`[{"kind":"issue","id":%q,"project":%q}]`, private, apitest.PrivateTestProject)
	type brokenEvent struct {
		kind, member, payload string
		namesItReadably       bool
	}
	broken := map[int64]brokenEvent{}
	for _, stored := range []brokenEvent{
		{"issue.updated", "title", fmt.Sprintf(`{"key":%q,"title":7,"parent":%q,"ancestors":[%[2]q],"blocked_by":[%[2]q],"needs":[%[2]q],"approval_followers":[%[2]q],"references_changed":%s}`, public, private, references), true},
		{"issue.role_holders_changed", "key", fmt.Sprintf(`{"key":7,"holders":{"of":%q},"previous_holders":[%[1]q]}`, private), false},
		{model.CheckStateChangedEventType, "state", fmt.Sprintf(`{"state":7,"results":{"of":%q},"roles":{"of":%[1]q}}`, private), false},
		{"comment.created", "body", fmt.Sprintf(`{"id":"7f9d2c1e-0b1a-4c3d-8e5f-6a7b8c9d0e1f","issue_key":%q,"author":{"kind":"system","id":%q},"body":7,"ask_sessions":{"of":%q},"suppressed_authors":{"of":%[3]q},"deliveries":{"of":%[3]q},"mentions":[%[3]q],"references_changed":%s}`, public, contracts.DispatchStatusCommentActor, private, references), true},
	} {
		if _, err := model.DecodeEventPayload(stored.kind, []byte(stored.payload)); err == nil {
			t.Fatalf("the payload of %s decodes: %s", stored.kind, stored.payload)
		}
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		written, err := events.NewBroker().Append(t.Context(), tx, model.IssueUpdated.New(
			model.Event{IssueKey: &public}, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, model.IssueEventPayload{}))
		if err == nil {
			_, err = tx.Exec(t.Context(), `update events set type = $2, payload = $3 where id = $1`, written.ID, stored.kind, stored.payload)
		}
		if err == nil {
			err = tx.Commit(t.Context())
		}
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(t.Context()))
			t.Fatal(err)
		}
		broken[written.ID] = stored
	}

	assert := func(t *testing.T, id int64, payload any, answered string, authorized bool) {
		t.Helper()
		members := model.StoredPayloadMembers(payload)
		if string(members[broken[id].member]) != "7" {
			t.Errorf("event %d lost the member that does not decode: %s", id, answered)
		}
		want := authorized && broken[id].namesItReadably
		if named := strings.Contains(answered, private); named != want {
			t.Errorf("event %d names the private issue: %t, want %t: %s", id, named, want, answered)
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient, authorized bool) {
		t.Helper()
		for seen := 0; seen < len(broken); {
			frame, event := testserver.NextEvent(t, client, "events")
			if _, wanted := broken[event.ID]; wanted {
				seen++
				assert(t, event.ID, event.Payload, string(frame.Event), authorized)
			}
		}
	}
	for _, authorized := range []bool{true, false} {
		t.Run(fmt.Sprintf("the live socket, authorized=%t", authorized), func(t *testing.T) {
			client := inside
			if !authorized {
				client = outside
			}
			readSocket(t, client, authorized)
			replayed := dial(t, authorized)
			testserver.SubscribeEventsStart(t, replayed, "events", &after)
			readSocket(t, replayed, authorized)
		})
		for _, path := range []string{"/api/v1/issues/{key}/events", "/api/v2/issues/{key}/events", "/api/v1/events/log", "/api/v2/events"} {
			t.Run(fmt.Sprintf("%s, authorized=%t", path, authorized), func(t *testing.T) {
				target := strings.Replace(path, "{key}", public, 1)
				if !strings.Contains(path, "{key}") {
					target = fmt.Sprintf("%s?after=%d", path, after)
				}
				answer := apitest.AwaitHorizonRead(t, rig.Database, target, func() *httptest.ResponseRecorder {
					if authorized {
						return rig.AsPerson(t, http.MethodGet, target, nil)
					}
					return rig.Send(t, apitest.ScopedToken, http.MethodGet, target, nil)
				}, func(answer *httptest.ResponseRecorder) bool {
					return answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), "comment.created")
				}, func(answer *httptest.ResponseRecorder) string { return answer.Body.String() })
				apitest.RequireTaken(t, target, answer, http.StatusOK)
				var read []model.Event
				switch path {
				case "/api/v1/issues/{key}/events":
					for _, row := range apitest.DecodeBody[[]core.ScopedEvent](t, answer) {
						read = append(read, row.Event)
					}
				case "/api/v2/issues/{key}/events":
					testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET "+path), answer)
					for _, row := range apitest.DecodeBody[core.Page[core.ScopedEvent]](t, answer).Items {
						read = append(read, row.Event)
					}
				case "/api/v1/events/log":
					read = apitest.DecodeBody[[]model.Event](t, answer)
				default:
					testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET "+path), answer)
					read = apitest.DecodeBody[core.LogPage[model.Event]](t, answer).Items
				}
				seen := 0
				for _, event := range read {
					if _, wanted := broken[event.ID]; !wanted {
						continue
					}
					seen++
					payload, err := json.Marshal(event.Payload)
					if err != nil {
						t.Fatal(err)
					}
					assert(t, event.ID, event.Payload, string(payload), authorized)
				}
				if seen != len(broken) {
					t.Errorf("%d of the %d events that do not decode are in the answer: %s", seen, len(broken), answer.Body)
				}
			})
		}
	}
}

func TestGlobalChildEventsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	dial := liveSocketsOf(t, rig)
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

	assert := func(t *testing.T, read []model.Event, raw []json.RawMessage, authorized bool) {
		t.Helper()
		for at, event := range read {
			payload := model.StoredPayloadMembers(event.Payload)
			if event.Type != "child.status" || string(payload["child_key"]) != fmt.Sprintf("%q", child) {
				continue
			}
			if string(payload["to"]) != `"in_progress"` {
				t.Errorf("visible child status missing: %s", raw[at])
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(raw[at], &members); err != nil {
				t.Fatal(err)
			}
			if authorized {
				if event.IssueKey == nil || *event.IssueKey != parent || event.Project != apitest.PrivateTestProject {
					t.Errorf("authorized reader lost the parent address: %s", raw[at])
				}
			} else if string(members["issue_key"]) != "null" || string(members["project"]) != `""` || strings.Contains(string(raw[at]), parent) {
				t.Errorf("public child event names its private parent: %s", raw[at])
			}
			return
		}
		t.Errorf("public child's status event is missing (authorized=%t): %s", authorized, raw)
	}
	assertSeen := func(t *testing.T, read []model.Event, raw []json.RawMessage, authorized bool) {
		t.Helper()
		if authorized {
			assert(t, read, raw, true)
			return
		}
		for _, event := range raw {
			if strings.Contains(string(event), `"child.status"`) || strings.Contains(string(event), parent) {
				t.Errorf("the reader who does not see the parent got an event of it: %s", event)
			}
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient, authorized bool) {
		t.Helper()
		var read []model.Event
		var raw []json.RawMessage
		for {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
				assertSeen(t, read, raw, authorized)
				return
			}
			var sent model.Event
			if err := json.Unmarshal(frame.Event, &sent); err != nil {
				t.Fatal(err)
			}
			read, raw = append(read, sent), append(raw, frame.Event)
		}
	}
	t.Run("live", func(t *testing.T) {
		readSocket(t, inside, true)
		readSocket(t, outside, false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := dial(t, authorized)
			if start := testserver.SubscribeEventsStart(t, client, "events", &after); start.ReplayComplete != authorized {
				t.Fatalf("a resume from before the parent was private began with %+v, want a complete replay only for the reader who still sees it, authorized=%t", start, authorized)
			}
			readSocket(t, client, authorized)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for _, authorized := range []bool{true, false} {
				answer := apitest.AwaitHorizonRead(t, rig.Database, path, func() *httptest.ResponseRecorder {
					var response *httptest.ResponseRecorder
					if authorized {
						response = rig.AsPerson(t, http.MethodGet, path, nil)
					} else {
						response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
					}
					apitest.RequireTaken(t, path, response, http.StatusOK)
					return response
				}, func(answer *httptest.ResponseRecorder) bool {
					return strings.Contains(answer.Body.String(), markerTitle)
				}, func(answer *httptest.ResponseRecorder) string { return answer.Body.String() })
				var read []model.Event
				var raw []json.RawMessage
				if base == "/api/v2/events" {
					testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET "+base), answer)
					read = apitest.DecodeBody[core.LogPage[model.Event]](t, answer).Items
					raw = apitest.DecodeBody[struct {
						Items []json.RawMessage `json:"items"`
					}](t, answer).Items
				} else {
					read = apitest.DecodeBody[[]model.Event](t, answer)
					raw = apitest.DecodeBody[[]json.RawMessage](t, answer)
				}
				assertSeen(t, read, raw, authorized)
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
