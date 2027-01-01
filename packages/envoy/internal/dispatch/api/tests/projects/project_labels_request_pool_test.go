//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestProjectLabelsAnswerTheSameInEachStateOfRowSecurity reads the labels of a public project, of a private one and of one
// that doesn't exist, beside a request pool: with row security off, with it off and a member limited, and with it on. Each
// caller gets the same answers in all three, and the database role shows that the route's own statements ran as a request.
// Without the server's own check in front of it, the route shows an outsider the private project's labels only while no row
// policy holds it, so in the two other states the policies alone are enough.
func TestProjectLabelsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon                  = "the private project's own daemon"
		publicLabel, privateLabel  = "shared-label", "private-label"
		missing                    = "NOSUCH"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for project, label := range map[string]string{apitest.BrokerTestProject: publicLabel, apitest.PrivateTestProject: privateLabel} {
		rig.Issue(t, project, "An issue with a label", map[string]any{"labels": []string{label}})
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	path := func(project string) string { return "/api/v2/projects/" + project + "/labels" }
	type caller struct {
		name            string
		send            func(project string) *httptest.ResponseRecorder
		public, private bool
	}
	person := func(name, login string, public, private bool) caller {
		return caller{name, func(project string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path(project), nil, login)
		}, public, private}
	}
	full := []caller{
		person("a member", apitest.BrokerTestPerson, true, true),
		person("a full member who isn't on the list", outsider, true, false),
		{ownDaemon + ", whose person isn't on the list", func(project string) *httptest.ResponseRecorder {
			return rig.Send(t, ownDaemon, http.MethodGet, path(project), nil)
		}, true, true},
	}
	limited := []caller{
		person("a limited member on the list", listed, false, true),
		person("a limited member who isn't on the list", unlisted, true, false),
	}

	ungated := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Method == http.MethodGet && route.Pattern == path("{key}") {
			ungated.Handle(route.Method+" "+route.Pattern, rig.HandlerWithNoGate(t, route))
		}
	}
	requireLabels := func(who string, answer *httptest.ResponseRecorder, label string) {
		t.Helper()
		if want := `{"labels":["` + label + `"]}` + "\n"; answer.Code != http.StatusOK || answer.Body.String() != want {
			t.Errorf("%s: %d %s, want 200 %s", who, answer.Code, answer.Body, want)
		}
	}
	for _, state := range []struct {
		name, role string
		enter      func()
		callers    []caller
		policies   bool
	}{
		{"row security is off and nobody is limited", store.OpenRole, func() {}, full, false},
		{"row security is off and a member is limited", store.RequestRole, func() {
			testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
			testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
		}, append(full, limited...), true},
		{"row security is on", store.RequestRole, func() { storetest.TurnRowSecurityOn(t, rig.Database) }, append(full, limited...), true},
	} {
		state.enter()
		roles.Store(&storetest.RequestRoles{})
		for _, caller := range state.callers {
			who := "while " + state.name + ", " + caller.name
			gone := caller.send(missing)
			apitest.RequireRefused(t, gone, http.StatusNotFound, apicode.ProjectNotFound.Name())
			for _, project := range []struct {
				key, label string
				sees       bool
			}{{apitest.BrokerTestProject, publicLabel, caller.public}, {apitest.PrivateTestProject, privateLabel, caller.private}} {
				answer := caller.send(project.key)
				if project.sees {
					requireLabels(who+", at "+project.key, answer, project.label)
					continue
				}
				if got := strings.ReplaceAll(answer.Body.String(), project.key, missing); answer.Code != gone.Code || got != gone.Body.String() {
					t.Errorf("%s, at %s: %d %s, want what a project that doesn't exist answers, %d %s", who, project.key, answer.Code, answer.Body, gone.Code, gone.Body)
				}
			}
		}
		roles.Load().Require(t, "while "+state.name, state.role)

		answer := apitest.DispatchRequest(t, ungated, http.MethodGet, path(apitest.PrivateTestProject), nil, outsider)
		if state.policies {
			apitest.RequireRefused(t, answer, http.StatusNotFound, apicode.ProjectNotFound.Name())
		} else {
			requireLabels("without the server's own check, while "+state.name, answer, privateLabel)
		}
	}
}
