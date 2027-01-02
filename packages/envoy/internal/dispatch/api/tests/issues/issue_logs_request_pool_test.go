//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEventLogsAndHandoffsAnswerTheSameInEachStateOfRowSecurity gives each reader the same events of an issue and of a document, and the
// same handoffs, in each state of row security, and of what they may not see the answer of a missing one. An event names two passes that
// were carried along, one from a pass of the public issue and one from a pass of the private issue at the same commit. Who sees the first
// issue alone reads the id and the role of its pass alone, in the logs and in a live view.
func TestEventLogsAndHandoffsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, limited = apitest.BrokerTestPerson, "erin@example.com", "dave@example.com"
		public, private           = apitest.BrokerTestProject, apitest.PrivateTestProject
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{outsider, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	created := func(path string, body map[string]any) string {
		t.Helper()
		answer := rig.AsPerson(t, http.MethodPost, path, body)
		apitest.RequireTaken(t, "post to "+path, answer, http.StatusCreated)
		return apitest.DecodeBody[struct{ ID string }](t, answer).ID
	}
	type place struct{ issue, document, handoff string }
	places := map[string]place{}
	for _, project := range []string{public, private} {
		made := place{
			issue:    rig.Issue(t, project, "An issue with a log", map[string]any{"assignee": outsider}),
			document: testserver.CreateProjectDocument(t, rig.Handler, project, "notes.md", "# Notes\n").ID,
		}
		made.handoff = apitest.RecordedHandoff(t, rig.Handler, made.issue, "implement", `{"note":"Ready."}`).ID
		for _, owner := range []string{"/api/v1/issues/" + made.issue, "/api/v1/artifacts/" + made.document} {
			root := created(owner+"/comments", map[string]any{"body": "Please look.", "mentions": []map[string]string{{"target": "person:" + outsider}}})
			created(owner+"/comments", map[string]any{"body": "It is ready.", "reply_to": root})
			created(owner+"/asks", map[string]any{"question": "Which one?"})
		}
		places[project] = made
	}
	pass := func(issue, role, commit string, from *string) string {
		t.Helper()
		id := uuid.NewString()
		apitest.SeedExec(t, rig.Database, "a pass of "+issue+" on the public issue's check", `
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, run, commit_sha, carried_from, verdict, actor)
			values ($1, $2, $3, $4, 'k1', 1, 'the text', $5, $5, $6, $7, 'pass', '{"kind":"user","id":"alice"}')`,
			id, issue, places[public].issue, places[public].document, role, commit, from)
		return id
	}
	carried := map[string]string{"role-of-public": "", "role-of-private": ""}
	pass(places[public].issue, "role-of-public", apitest.FormerA, nil)
	pass(places[private].issue, "role-of-private", apitest.FormerA, nil)
	for role := range carried {
		carried[role] = pass(places[public].issue, role, apitest.FormerB, &apitest.FormerA)
	}
	record := func(kind string, payload map[string]any) (id int64) {
		t.Helper()
		stored, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode %s: %v", kind, err)
		}
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, last_seq, $2, '{"kind":"user","id":"alice"}', $3::text::jsonb, false from next returning id`,
			places[public].issue, kind, string(stored)).Scan(&id); err != nil {
			t.Fatalf("record %s on the public issue: %v", kind, err)
		}
		return id
	}
	recorded := record("result.recorded", map[string]any{"check_issue": places[public].issue, "issue": places[private].issue, "result_id": uuid.NewString(), "verdict": "fail"})
	changed := record(model.CheckStateChangedEventType, map[string]any{"issue": places[public].issue, "state": "yes",
		"results": slices.Collect(maps.Values(carried)), "roles": slices.Collect(maps.Keys(carried))})
	testserver.SettleServed(t, rig.Served)
	rig.MakePrivate(t)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	missing := place{issue: public + "-999", document: uuid.NewString(), handoff: uuid.NewString()}

	routes := []struct {
		pattern, query, says, reads string
		events                      bool
	}{
		{"/api/v1/issues/{key}/events", "?before=%d", `"comment.created"`, "issues", true},
		{"/api/v2/issues/{key}/events", "?before=%d", `"comment.created"`, "issues", true},
		{"/api/v1/artifacts/{id}/events", "?before=%d", `"comment.created"`, "artifacts", true},
		{"/api/v2/artifacts/{id}/events", "?before=%d", `"comment.created"`, "artifacts", true},
		{"/api/v1/issues/{key}/handoffs", "", `"implement"`, "handoffs", false},
		{"/api/v2/issues/{key}/handoffs", "", `"implement"`, "handoffs", false},
		{"/api/v1/issues/{key}/handoffs/bodies", "?ids={handoff}", `Ready.`, "handoffs", false},
		{"/api/v2/issues/{key}/handoffs/bodies", "?ids={handoff}", `Ready.`, "handoffs", false},
		{"/api/v1/issues/{key}/handoffs/implement/latest", "", `Ready.`, "handoffs", false},
	}
	ungated := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		for _, moved := range routes {
			if route.Method == http.MethodGet && route.Pattern == strings.Replace(moved.pattern, "/implement/", "/{phase}/", 1) {
				ungated.Handle(route.Method+" "+route.Pattern, rig.HandlerWithNoGate(t, route))
			}
		}
	}
	before := 2000
	read := func(handler http.Handler, route int, of place, login string) *httptest.ResponseRecorder {
		t.Helper()
		target := routes[route].pattern + routes[route].query
		if routes[route].events {
			before++
			target = fmt.Sprintf(target, before)
		}
		target = strings.NewReplacer("{key}", of.issue, "{id}", of.document, "{handoff}", of.handoff).Replace(target)
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
	requireAsMissing := func(what string, handler http.Handler, route int, hidden place, login string) {
		t.Helper()
		want, got := read(handler, route, missing, login), read(handler, route, hidden, login)
		named := strings.NewReplacer(missing.issue, hidden.issue, missing.document, hidden.document, missing.handoff, hidden.handoff)
		if got.Code != want.Code || got.Body.String() != named.Replace(want.Body.String()) {
			t.Errorf("%s: %d %s, want what a missing one answers, %d %s", what, got.Code, got.Body, want.Code, want.Body)
		}
	}

	colleague := regexp.MustCompile(`"thread_logins":\[[^]]*"` + regexp.QuoteMeta(outsider) + `"`)
	first := map[string]string{}
	requireAsFirst := func(what string, route int, project, login string) string {
		t.Helper()
		answer := read(rig.Handler, route, places[project], login)
		body, key := answer.Body.String(), routes[route].pattern+" "+project+" "+login
		if answer.Code != http.StatusOK || !strings.Contains(body, routes[route].says) || routes[route].events && !colleague.MatchString(body) {
			t.Fatalf("%s: %d %s, want 200 with %s", what, answer.Code, body, routes[route].says)
		}
		if _, asked := first[key]; !asked {
			first[key] = body
		}
		if body != first[key] {
			t.Errorf("%s:\n%s\nwant what it answered first:\n%s", what, body, first[key])
		}
		return body
	}
	requireCarried := func(what, answer, login string) {
		t.Helper()
		for role, id := range carried {
			reads := login == member || role == "role-of-public"
			if strings.Contains(answer, id) != reads || strings.Contains(answer, `"`+role+`"`) != reads {
				t.Errorf("%s: %s\nwant the carried pass %s of %s in it: %t", what, answer, id, role, reads)
			}
		}
	}
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", public) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for route := range routes {
			state.RequireRole(t, routes[route].pattern, func() {
				for _, login := range []string{member, outsider, limited} {
					what := "while " + state.Name + ", " + login + " reads " + routes[route].pattern
					answer := requireAsFirst(what+" of the public project", route, public, login)
					if routes[route].reads == "issues" {
						requireCarried(what, answer, login)
					}
					if login == member {
						requireAsFirst(what+" of the private project", route, private, login)
					} else {
						requireAsMissing(what+" of the private project", rig.Handler, route, places[private], login)
					}
				}
			})
			if state.Policies {
				requireAsMissing("while "+state.Name+", without the server's own check, "+routes[route].pattern, ungated, route, places[private], outsider)
			}
		}
		for _, login := range []string{member, outsider, limited} {
			client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=dev", apitest.AsUser(login)).
				ServedBy(rig.Database).Read()
			testserver.SubscribeEvents(t, client, "events", &recorded)
			frame := testserver.EventFeedEvent(t, client, "events")
			for frame.ID != strconv.FormatInt(changed, 10) {
				frame = testserver.EventFeedEvent(t, client, "events")
			}
			requireCarried("while "+state.Name+", "+login+" reads a live view", string(frame.Event), login)
		}
	})

	page := apitest.DecodeBody[struct {
		Total int
		Items []model.Event
	}](t, read(rig.Handler, 1, places[public], outsider))
	given := slices.ContainsFunc(page.Items, func(event model.Event) bool { return event.ID == recorded })
	if !given || len(page.Items) != page.Total {
		t.Errorf("the public issue has %d events of %d, with the result that the private one recorded: %t, want all of them with it", len(page.Items), page.Total, given)
	}
	for at, event := range page.Items {
		if want := page.Total - at; event.Seq != want {
			t.Errorf("the event %d of the public issue has the place %d, want %d", event.ID, event.Seq, want)
		}
	}
	storetest.HideFromRequests(t, rig.Database, "events", "true")
	storetest.HideFromRequests(t, rig.Database, "people", `email <> '`+limited+`'`)
	for route := range routes {
		for _, login := range []string{member, limited} {
			requireAsFirst("with the events and everybody else hidden from the role of requests, "+login+" reads "+routes[route].pattern, route, public, login)
		}
	}
	for _, table := range []string{"issues", "artifacts", "handoffs"} {
		storetest.HideFromRequests(t, rig.Database, table, "true")
	}
	for route, moved := range routes {
		if answer := read(rig.Handler, route, places[public], member); strings.Contains(answer.Body.String(), moved.says) {
			t.Errorf("with the %s hidden from the role of requests, %s still answers %s", moved.reads, moved.pattern, answer.Body)
		}
		if moved.reads == "artifacts" {
			requireAsMissing("with the documents hidden from the role of requests, "+moved.pattern, rig.Handler, route, places[public], outsider)
		}
	}
}
