//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEventLogsAndHandoffsAnswerTheSameInEachStateOfRowSecurity gives each reader the same events of an issue and of a document, and the
// same handoffs, in each state of row security, and of what they may not see the answer of a missing one.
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
	apitest.SeedExec(t, rig.Database, "the private issue records a result on the public one's check", `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'result.recorded', '{"kind":"user","id":"alice"}', jsonb_build_object('check_issue', $1::text, 'issue', $2::text,
			'result_id', gen_random_uuid()::text, 'verdict', 'fail'), false
		from next`, places[public].issue, places[private].issue)
	rig.MakePrivate(t)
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
	requireAsMissing := func(what string, handler http.Handler, route int, login string) {
		t.Helper()
		hidden := places[private]
		want, got := read(handler, route, missing, login), read(handler, route, hidden, login)
		named := strings.NewReplacer(missing.issue, hidden.issue, missing.document, hidden.document, missing.handoff, hidden.handoff)
		if got.Code != want.Code || got.Body.String() != named.Replace(want.Body.String()) {
			t.Errorf("%s: %d %s, want what a missing one answers, %d %s", what, got.Code, got.Body, want.Code, want.Body)
		}
	}

	colleague := regexp.MustCompile(`"thread_logins":\[[^]]*"` + regexp.QuoteMeta(outsider) + `"`)
	first := map[string]string{}
	requireAsFirst := func(what string, route int, project, login string) {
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
	}
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", public) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for route := range routes {
			state.RequireRole(t, routes[route].pattern, func() {
				for _, login := range []string{member, outsider, limited} {
					what := "while " + state.Name + ", " + login + " reads " + routes[route].pattern
					requireAsFirst(what+" of the public project", route, public, login)
					if login == member {
						requireAsFirst(what+" of the private project", route, private, login)
					} else {
						requireAsMissing(what+" of the private project", rig.Handler, route, login)
					}
				}
			})
			if state.Policies {
				requireAsMissing("while "+state.Name+", without the server's own check, "+routes[route].pattern, ungated, route, outsider)
			}
		}
	})

	page := apitest.DecodeBody[struct {
		Total int
		Items []model.Event
	}](t, read(rig.Handler, 1, places[public], outsider))
	recorded := slices.ContainsFunc(page.Items, func(event model.Event) bool { return event.Type == "result.recorded" })
	if !recorded || len(page.Items) != page.Total {
		t.Errorf("the public issue has %d events of %d, with the result that the private one recorded: %t, want all of them with it", len(page.Items), page.Total, recorded)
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
	}
}
