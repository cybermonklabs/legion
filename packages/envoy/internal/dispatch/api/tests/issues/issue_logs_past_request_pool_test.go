//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEventLogsAtAPastTimeAnswerTheSameInEachStateOfRowSecurity gives each reader the events that stood at a past time, in each state of
// row security, and of a log that they may not see the answer of a missing one, also where the server's own check is left out.
func TestEventLogsAtAPastTimeAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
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
	type place struct{ issue, document string }
	places := map[string]place{}
	write := func(when string) {
		t.Helper()
		for _, of := range places {
			for _, owner := range []string{"/api/v1/issues/" + of.issue, "/api/v1/artifacts/" + of.document} {
				answer := rig.AsPerson(t, http.MethodPost, owner+"/comments", map[string]any{"body": "Written " + when + "."})
				apitest.RequireTaken(t, "comment "+when+" on "+owner, answer, http.StatusCreated)
			}
		}
	}
	for _, project := range []string{public, private} {
		places[project] = place{
			issue:    rig.Issue(t, project, "An issue with a log", nil),
			document: testserver.CreateProjectDocument(t, rig.Handler, project, "notes.md", "# Notes\n").ID,
		}
	}
	write("before")
	past := time.Now().UTC().Format(time.RFC3339Nano)
	write("after")
	rig.MakePrivate(t)
	missing := place{issue: public + "-999", document: uuid.NewString()}

	patterns := []string{"/api/v1/issues/{key}/events", "/api/v1/artifacts/{id}/events"}
	ungated := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		for _, pattern := range patterns {
			if route.Method == http.MethodGet && route.Pattern == pattern {
				ungated.Handle(route.Method+" "+route.Pattern, rig.HandlerWithNoGate(t, route))
			}
		}
	}
	read := func(handler http.Handler, pattern string, of place, login string) *httptest.ResponseRecorder {
		t.Helper()
		target := strings.NewReplacer("{key}", of.issue, "{id}", of.document).Replace(pattern)
		return apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOfValue(t, target, past), nil, login)
	}
	requireAsMissing := func(what string, handler http.Handler, pattern, login string) {
		t.Helper()
		hidden := places[private]
		want, got := read(handler, pattern, missing, login), read(handler, pattern, hidden, login)
		named := strings.NewReplacer(missing.issue, hidden.issue, missing.document, hidden.document)
		if got.Code != want.Code || got.Body.String() != named.Replace(want.Body.String()) {
			t.Errorf("%s: %d %s, want what a missing one answers, %d %s", what, got.Code, got.Body, want.Code, want.Body)
		}
	}
	first := map[string]string{}
	requireAsFirst := func(what, pattern, project, login string) {
		t.Helper()
		answer := read(rig.Handler, pattern, places[project], login)
		body, key := answer.Body.String(), pattern+" "+project+" "+login
		if answer.Code != http.StatusOK || !strings.Contains(body, "Written before.") || strings.Contains(body, "Written after.") {
			t.Fatalf("%s: %d %s, want 200 with the comment from before the time alone", what, answer.Code, body)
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
		for _, pattern := range patterns {
			for _, login := range []string{member, outsider, limited} {
				what := "while " + state.Name + ", " + login + " reads " + pattern
				requireAsFirst(what+" of the public project", pattern, public, login)
				if login == member {
					requireAsFirst(what+" of the private project", pattern, private, login)
				} else {
					requireAsMissing(what+" of the private project", rig.Handler, pattern, login)
				}
			}
			if state.Policies {
				requireAsMissing("while "+state.Name+", without the server's own check, "+pattern, ungated, pattern, outsider)
			}
		}
	})
}
