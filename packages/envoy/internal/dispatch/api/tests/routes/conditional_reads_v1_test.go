//go:build testhooks

package routes_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAV1ReadAnswersAsItDidBefore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := apitest.IssueWithComments(t, handler, "VONE", 1)
	testserver.AwaitSettledDocuments(t, database)
	target := "/api/v1/issues/" + key
	first := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	if first.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s, want 200", target, first.Code, first.Body.String())
	}
	if got := first.Header().Values("ETag"); len(got) > 0 {
		t.Errorf("GET %s carries ETag %q, want none", target, got)
	}
	if got := first.Header().Get("Cache-Control"); got != api.TaggedAnswerCacheControlForTest {
		t.Errorf("GET %s carries Cache-Control %q, want %q", target, got, api.TaggedAnswerCacheControlForTest)
	}

	v2Tag := apitest.ListETagOf(t, testserver.ListRead(t, handler, "/api/v2/issues/"+key, apitest.ListReadOptions{}), "GET /api/v2/issues/"+key)
	for _, tag := range []string{"*", v2Tag} {
		again := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: tag})
		if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("GET %s naming If-None-Match: %s answered %d with %d bytes, want 200 with the %d bytes it answered without",
				target, tag, again.Code, again.Body.Len(), first.Body.Len())
		}
	}
}

const v1ConditionalProject = "CONDVONE"

type v1ConditionalRig struct {
	handler  http.Handler
	database *store.Store
	listener *apitest.FakeListener
	broker   *apitest.TourSecretsBroker
	issue    string
}

func newV1ConditionalRig(t *testing.T, withBroker bool) *v1ConditionalRig {
	t.Helper()
	listenerURL, listener := testserver.NewFakeListener(t, nil, []map[string]any{apitest.StatesSession("session-condvone-first", apitest.StatesSeen)})
	rig := &v1ConditionalRig{listener: listener}
	options := testserver.TestServerOptions{EnvoyURL: listenerURL, ListenerRosterUncached: true}
	if withBroker {
		rig.broker = apitest.NewTourSecretsBroker(t)
		rig.broker.Answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []any{}})
		options.AgentSecretsURL = rig.broker.Server.URL
	}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	rig.handler, rig.database = handler, database
	rig.issue = testserver.CreateTestIssue(t, handler, v1ConditionalProject, "An issue of alice's")
	testserver.AwaitSettledDocuments(t, database)
	return rig
}

func (rig *v1ConditionalRig) changeSessions(change func([]map[string]any) []map[string]any) {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	rig.listener.Sessions = change(rig.listener.Sessions)
}

func (rig *v1ConditionalRig) openAskForAlice(t *testing.T, question string) {
	t.Helper()
	testserver.OpenAskAs(t, rig.handler, rig.issue, "session-condvone-asker", question)
	testserver.AwaitSettledDocuments(t, rig.database)
}

func (rig *v1ConditionalRig) putPendingRequest() {
	rig.broker.Answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []map[string]any{{
		"record_id": "rec-condvone", "kind": "agent_secret", "identifiers": []string{"GITHUB_TOKEN"},
		"requested_at": "2026-12-05T22:00:00Z", "state": "pending", "reason": "a read of the repository",
	}}})
}

type v1ConditionalReadRow struct {
	name        string
	route       string
	target      string
	noBroker    bool
	seed        func(t *testing.T, rig *v1ConditionalRig)
	answers     string
	change      func(t *testing.T, rig *v1ConditionalRig)
	otherReader string
}

func theV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, routes []core.ApiRouteForTest) {
	openAnAsk := func(t *testing.T, rig *v1ConditionalRig) { rig.openAskForAlice(t, "Which way first?") }
	openAnotherAsk := func(t *testing.T, rig *v1ConditionalRig) { rig.openAskForAlice(t, "Which way next?") }
	registerSecond := func(_ *testing.T, rig *v1ConditionalRig) {
		rig.changeSessions(apitest.SessionsWith(apitest.StatesSession("session-condvone-second", apitest.StatesSeen)))
	}
	rows := []v1ConditionalReadRow{{
		name: "agents, a session registers", route: "GET /api/v1/agents", target: "/api/v1/agents",
		change: registerSecond,
	}, {
		name:   "agents/states of two sessions, one goes unresponsive",
		route:  "GET /api/v1/agents/states",
		target: "/api/v1/agents/states?id=session-condvone-first&id=session-condvone-second",
		seed:   registerSecond,
		change: func(_ *testing.T, rig *v1ConditionalRig) {
			rig.changeSessions(apitest.SessionSet("session-condvone-first", "state", envoy.StateUnresponsive))
		},
	}, {
		name: "inbox, an ask opens", route: "GET /api/v1/inbox", target: "/api/v1/inbox",
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "inbox of one project, an ask opens",
		route: "GET /api/v1/inbox", target: "/api/v1/inbox?project=" + v1ConditionalProject,
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "credential requests with a broker, a request waits",
		route: "GET /api/v1/credential-requests", target: "/api/v1/credential-requests?approver=me",
		change: func(_ *testing.T, rig *v1ConditionalRig) { rig.putPendingRequest() },
	}, {
		name:  "credential requests with no broker",
		route: "GET /api/v1/credential-requests", target: "/api/v1/credential-requests?approver=me",
		noBroker: true, answers: "null",
	}, {
		name:  "inbox of the person an ask waits on, read by another",
		route: "GET /api/v1/inbox", target: "/api/v1/inbox?assignee=me",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "waiting count, an ask opens",
		route: "GET /api/v1/me/asks/waiting-count", target: "/api/v1/me/asks/waiting-count",
		seed: openAnAsk, answers: `{"count":1}`, change: openAnotherAsk,
	}, {
		name:  "waiting count of the person an ask waits on, read by another",
		route: "GET /api/v1/me/asks/waiting-count", target: "/api/v1/me/asks/waiting-count",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "waiting count of one project, an ask opens",
		route: "GET /api/v1/projects/{key}/asks/waiting-count", target: "/api/v1/projects/" + v1ConditionalProject + "/asks/waiting-count",
		seed: openAnAsk, answers: `{"count":1}`, change: openAnotherAsk,
	}, {
		name:  "waiting count of one project, of the person an ask waits on, read by another",
		route: "GET /api/v1/projects/{key}/asks/waiting-count", target: "/api/v1/projects/" + v1ConditionalProject + "/asks/waiting-count",
		seed: openAnAsk, otherReader: "bob",
	}, {
		name:  "counts by session, an ask opens",
		route: "GET /api/v1/me/asks/by-session", target: "/api/v1/me/asks/by-session",
		seed: openAnAsk, change: openAnotherAsk,
	}, {
		name:  "counts by session of the person an ask waits on, read by another",
		route: "GET /api/v1/me/asks/by-session", target: "/api/v1/me/asks/by-session",
		seed: openAnAsk, otherReader: "bob",
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newV1ConditionalRig(t, !row.noBroker)
			if row.seed != nil {
				row.seed(t, rig)
			}
			index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == row.route })
			if index < 0 {
				t.Fatalf("the server mounts no %s", row.route)
			}
			if route := routes[index]; route.Version != core.ApiV1ForTest || !core.ApiRouteTagsItsAnswersForTest(route) {
				t.Fatalf("%s is no /api/v1 read the conditional-read layer serves, so the row reads no layer", row.route)
			}
			read := func(login string, gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return testserver.ListRead(t, rig.handler, row.target, apitest.ListReadOptions{Login: login, Gzip: gzip, Etag: ifNoneMatch})
			}
			if !requireConditionalReads(t, routes[index], func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return read("alice", gzip, ifNoneMatch)
			}) {
				t.Fatalf("UNKNOWN: GET %s answered no JSON, so its reads prove nothing of the layer", row.target)
			}
			first := read("alice", false, "")
			tag := apitest.ListETagOf(t, first, "GET "+row.target)
			if got := strings.TrimSpace(first.Body.String()); row.answers != "" && got != row.answers {
				t.Errorf("GET %s answered %s, want %s", row.target, got, row.answers)
			}

			if row.otherReader != "" {
				theirs := read(row.otherReader, false, "")
				theirTag := apitest.ListETagOf(t, theirs, "GET "+row.target+" as "+row.otherReader)
				if bytes.Equal(theirs.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("UNKNOWN: GET %s answers %s the bytes it answers alice, so the row proves nothing of a tag across readers",
						row.target, row.otherReader)
				}
				crossed := read(row.otherReader, false, tag)
				if crossed.Code != http.StatusOK || crossed.Header().Get("ETag") != theirTag || !bytes.Equal(crossed.Body.Bytes(), theirs.Body.Bytes()) {
					t.Errorf("GET %s as %s naming alice's tag %s answered %d with ETag %q and %d bytes, want 200 with their own %s and their %d bytes",
						row.target, row.otherReader, tag, crossed.Code, crossed.Header().Get("ETag"), crossed.Body.Len(), theirTag, theirs.Body.Len())
				}
			}

			if row.change == nil {
				return
			}
			row.change(t, rig)
			after := read("alice", false, tag)
			if after.Code != http.StatusOK || after.Body.Len() == 0 {
				t.Fatalf("GET %s naming the tag %s it had before the change answered %d %s, want 200 and the new answer",
					row.target, tag, after.Code, after.Body.String())
			}
			if moved := after.Header().Get("ETag"); moved == tag || moved != apitest.BodyETag(after.Body.Bytes()) {
				t.Errorf("GET %s after the change carries ETag %q, want %s, the SHA-256 of the %d bytes it sent, and not the %s it had before",
					row.target, moved, apitest.BodyETag(after.Body.Bytes()), after.Body.Len(), tag)
			}
			if got := after.Header().Get("Cache-Control"); got != api.TaggedAnswerCacheControlForTest {
				t.Errorf("GET %s after the change carries Cache-Control %q, want %q", row.target, got, api.TaggedAnswerCacheControlForTest)
			}
		})
	}
}
