//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	seesBoth       = apitest.BrokerTestPerson
	seesChildAlone = "carol@example.com"
	parentFollower = "session-following-the-parent"
	childFollower  = "session-following-the-child"
)

type followedIssues struct {
	*testserver.PrivateProjectRig
	parent string
	mu     sync.Mutex
	topics map[string][]string
}

func newFollowedIssues(t *testing.T) *followedIssues {
	t.Helper()
	f := &followedIssues{topics: map[string][]string{}}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		followers := []map[string]any{}
		for session, topics := range f.topics {
			if slices.ContainsFunc(topics, func(topic string) bool { return routing.Match(topic, r.URL.Query().Get("subject")) }) {
				followers = append(followers, map[string]any{"session_id": session, "topics": topics, "updated_at": time.Now().UnixMilli()})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(followers)
	}))
	testcleanup.Add(t, listener.Close)
	f.PrivateProjectRig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Lifetime: t.Context()})
	api.ServerDepsForTest(f.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Database}, ids)
	}
	testserver.SeedMember(t, f.Database, f.Deps, seesChildAlone, "full", "")
	f.parent = f.Issue(t, apitest.PrivateTestProject, "A parent that turns private", nil)
	f.follow(parentFollower, f.parent)
	return f
}

func (f *followedIssues) follow(session, issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.topics[session] = append(f.topics[session], "notifications.dispatch.issue."+issue+".>")
}

type statusForm struct {
	name, method, path string
	body               func(last int64) map[string]any
}

func toInProgress(int64) map[string]any { return map[string]any{"status": "in_progress"} }

var statusForms = []statusForm{
	{"a v1 patch", http.MethodPatch, "/api/v1/issues/%s", toInProgress},
	{"a v2 patch", http.MethodPatch, "/api/v2/issues/%s", toInProgress},
	{"a v1 status change", http.MethodPost, "/api/v1/issues/%s/status-change", toInProgress},
	{"a v2 status write", http.MethodPost, "/api/v2/issues/%s/status-writes", func(last int64) map[string]any {
		return map[string]any{"status": "in_progress", "expected_sequence": last, "write_id": uuid.NewString()}
	}},
}

type keyedStatus struct {
	name, login, child, method, path, key string
	body                                  map[string]any
}

func (f *followedIssues) statusOfNewChild(t *testing.T, login string, form statusForm) keyedStatus {
	t.Helper()
	child := f.Issue(t, apitest.BrokerTestProject, "A public child", map[string]any{"parent": f.parent})
	f.follow(childFollower, child)
	var last int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, child).Scan(&last); err != nil {
		t.Fatal(err)
	}
	return keyedStatus{name: form.name, login: login, child: child, method: form.method, path: fmt.Sprintf(form.path, child), key: uuid.NewString(), body: form.body(last)}
}

func (f *followedIssues) send(t *testing.T, status keyedStatus) (model.WriteRecipients, string) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, status.method, status.path, status.body, status.login)
	request.Header.Set(contracts.IdempotencyKeyHeader, status.key)
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, request)
	apitest.RequireTaken(t, status.login+" writes "+status.child+"'s status with "+status.name, response, http.StatusOK)
	return audienceOf(t, response), response.Body.String()
}

func (f *followedIssues) requireAnswer(t *testing.T, what string, status keyedStatus, namesParent bool) model.WriteRecipients {
	t.Helper()
	answer, body := f.send(t, status)
	var own, above, told int
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where id = any($1) and issue_key = $2), count(*) filter (where id = any($1) and issue_key = $3),
		       count(*) filter (where issue_key = $3 and type = 'child.status' and payload->>'child_key' = $2)
		from events
	`, answer.EventIDs, status.child, f.parent).Scan(&own, &above, &told); err != nil {
		t.Fatal(err)
	}
	if told != 1 || own == 0 {
		t.Fatalf("%s, %s: the write told the parent %d times and names %d events of its own issue, want 1 and at least 1", what, status.name, told, own)
	}
	names := func(session string) bool {
		return slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "session" && item.ID == session })
	}
	if !names(childFollower) {
		t.Errorf("%s, %s: the answer to %s leaves out the child's own follower: %s", what, status.name, status.login, body)
	}
	if namesParent {
		if !names(parentFollower) || above == 0 || !answer.Known {
			t.Errorf("%s, %s: the answer to %s, who sees the parent, names its follower %t, %d of its events and known %t, want all of them",
				what, status.name, status.login, names(parentFollower), above, answer.Known)
		}
		return answer
	}
	if strings.Contains(body, parentFollower) {
		t.Errorf("%s, %s: the answer to its writer names a follower of the parent that the writer may not see: %s", what, status.name, body)
	}
	if above != 0 {
		t.Errorf("%s, %s: the answer to its writer names %d events of the hidden parent, want none", what, status.name, above)
	}
	return answer
}

func TestAHiddenParentsFollowersReachNobodyThroughItsChild(t *testing.T) {
	t.Parallel()
	t.Run("the answer to the writer of the child's status", answerNamesNoHiddenFollower)
	t.Run("the event of the child's status", eventNamesNoHiddenParent)
	t.Run("the event routes of the parent alone", parentsOwnEventsAreMissing)
	t.Run("the answer of a route that reads no projects", answerWithoutProjectsIsWhole)
}

func answerWithoutProjectsIsWhole(t *testing.T) {
	t.Parallel()
	f := newFollowedIssues(t)
	const session = "session-told-to-unsubscribe"
	by := model.Actor{Kind: "user", ID: seesBoth}
	asked := testserver.SeedUnsubscribeEvent(t, f.Database, core.IssueOwner(f.parent), "subscription.remove_requested", by, map[string]any{
		"session_id": session, "by": by, "topics": []string{"notifications.dispatch.issue." + f.parent + ".>"},
	}, time.Time{})
	encoded, err := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, asked.ID), bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Prefer", recipientPrefer)
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, request)
	apitest.RequireTaken(t, "a session reports that it unsubscribed", response, http.StatusOK)
	answer := audienceOf(t, response)
	if !answer.Known || len(answer.EventIDs) != 1 {
		t.Errorf("the answer to a session that sees the issue is %s, want its one event and known true", response.Body)
	}
}

func answerNamesNoHiddenFollower(t *testing.T) {
	t.Parallel()
	f := newFollowedIssues(t)
	each := func(login string) []keyedStatus {
		var writes []keyedStatus
		for _, form := range statusForms {
			writes = append(writes, f.statusOfNewChild(t, login, form))
		}
		return writes
	}
	before, beforeByBoth := each(seesChildAlone), each(seesBoth)
	after, afterByBoth := each(seesChildAlone), each(seesBoth)
	for _, status := range slices.Concat(before, beforeByBoth) {
		f.requireAnswer(t, "while the parent is public", status, true)
	}
	f.MakePrivate(t)
	for _, status := range before {
		const what = "the same request again, after the parent turned private"
		if answer := f.requireAnswer(t, what, status, false); answer.Known {
			t.Errorf("%s, %s: the answer leaves out an event that the first one named, and says known: true", what, status.name)
		}
	}
	for _, status := range after {
		f.requireAnswer(t, "the first request under a hidden parent", status, false)
		f.requireAnswer(t, "its repeat", status, false)
	}
	for _, status := range beforeByBoth {
		f.requireAnswer(t, "the same request again, by a person who sees the private parent", status, true)
	}
	for _, status := range afterByBoth {
		f.requireAnswer(t, "the first request under a private parent that its writer sees", status, true)
		f.requireAnswer(t, "its repeat", status, true)
	}
}

func eventNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	f := newFollowedIssues(t)
	status := f.statusOfNewChild(t, seesChildAlone, statusForms[0])
	server := httptest.NewServer(f.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *testserver.SocketClient {
		t.Helper()
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=hidden-parent-test", apitest.AsUser(login)).
			ServedBy(f.Database).Read()
	}
	readers := []string{seesBoth, seesChildAlone}
	after := apitest.EventHead(t, f.Database)
	live := map[string]*testserver.SocketClient{}
	for _, login := range readers {
		live[login] = dial(t, login)
		testserver.SubscribeEvents(t, live[login], "events", nil)
	}
	f.MakePrivate(t)
	f.send(t, status)
	const markerTitle = "The end of the child's events"
	last := f.Issue(t, apitest.BrokerTestProject, markerTitle, nil)

	requireEvent := func(t *testing.T, where, login string, events []json.RawMessage) {
		t.Helper()
		for _, raw := range events {
			var event struct {
				Type     string  `json:"type"`
				IssueKey *string `json:"issue_key"`
				Project  string  `json:"project"`
				Payload  struct {
					Child string `json:"child_key"`
					To    string `json:"to"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "child.status" || event.Payload.Child != status.child {
				continue
			}
			if event.Payload.To != "in_progress" {
				t.Errorf("%s: %s gets the child's status %q, want in_progress: %s", where, login, event.Payload.To, raw)
			}
			if strings.Contains(string(raw), parentFollower) {
				t.Errorf("%s: the event names the parent's follower to %s: %s", where, login, raw)
			}
			if login == seesBoth {
				if event.IssueKey == nil || *event.IssueKey != f.parent || event.Project != apitest.PrivateTestProject {
					t.Errorf("%s: %s, who sees the parent, gets the event without its key and project: %s", where, login, raw)
				}
			} else if event.IssueKey != nil || event.Project != "" || strings.Contains(string(raw), f.parent) {
				t.Errorf("%s: the event names the hidden parent to %s: %s", where, login, raw)
			}
			return
		}
		t.Errorf("%s: %s does not get the event of the child's status: %s", where, login, events)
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
	for _, login := range readers {
		requireEvent(t, "the live socket", login, readSocket(t, live[login]))
		again := dial(t, login)
		if start := testserver.SubscribeEventsStart(t, again, "events", &after); !start.ReplayComplete {
			t.Fatalf("the socket's replay for %s left events out: %+v", login, start)
		}
		requireEvent(t, "the socket's replay", login, readSocket(t, again))
		for _, log := range []string{"/api/v1/events/log", "/api/v2/events"} {
			path := fmt.Sprintf("%s?after=%d", log, after)
			body := apitest.AwaitHorizonRead(t, f.Database, path, func() string {
				response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, login)
				apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
				return response.Body.String()
			}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
			var page struct{ Items []json.RawMessage }
			into := any(&page.Items)
			if log == "/api/v2/events" {
				into = &page
			}
			if err := json.Unmarshal([]byte(body), into); err != nil {
				t.Fatal(err)
			}
			requireEvent(t, log, login, page.Items)
		}
	}
}

func parentsOwnEventsAreMissing(t *testing.T) {
	t.Parallel()
	f := newFollowedIssues(t)
	status := f.statusOfNewChild(t, seesChildAlone, statusForms[0])
	f.MakePrivate(t)
	f.send(t, status)
	missing := apitest.PrivateTestProject + "-9999"
	for _, route := range []func(key string) string{
		func(key string) string { return "/api/v1/issues/" + key + "/events" },
		func(key string) string { return "/api/v2/issues/" + key + "/events" },
		func(key string) string { return "/api/v2/events/pages?" + url.Values{"issue": {key}}.Encode() },
	} {
		read := func(login, key string) (int, string) {
			response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, route(key), nil, login)
			return response.Code, strings.ReplaceAll(response.Body.String(), key, "THE-ISSUE")
		}
		hiddenCode, hidden := read(seesChildAlone, f.parent)
		if missingCode, absent := read(seesChildAlone, missing); hiddenCode != missingCode || hidden != absent {
			t.Errorf("%s answers the hidden parent %d %s, and a missing issue %d %s", route("{key}"), hiddenCode, hidden, missingCode, absent)
		}
		if code, body := read(seesBoth, f.parent); code != http.StatusOK || !strings.Contains(body, "child.status") {
			t.Errorf("%s answers a person who sees the parent %d %s, want its events", route("{key}"), code, body)
		}
	}
}
