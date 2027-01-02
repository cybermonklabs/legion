//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestSourceReadsAnswerTheSameInEachStateOfRowSecurity reads the architecture sources and the spec sources of a public project, of
// a private one and of one that doesn't exist, beside a request pool: with row security off, with it off and a member limited, and
// with it on. Each caller gets the same answers in all three, and a caller who may not read a project gets what a project that
// doesn't exist answers. At the end the public project's sources are hidden from the role of requests, and no route names one: none
// was read as the owner. The architecture sources are disabled, so that no import in the background changes an answer.
func TestSourceReadsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		publicRepo, privateRepo    = "acme/public-notes", "acme/private-notes"
		missing                    = "NOSUCH"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for project, repo := range map[string]string{apitest.BrokerTestProject: publicRepo, apitest.PrivateTestProject: privateRepo} {
		for table, statement := range map[string]string{
			"architecture_sources": `insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
				values ($1, $2, 'main', false, 7, '{"kind":"user","id":"alice"}')`,
			"spec_sources": `insert into spec_sources (project_key, repo, branch, enabled, created_by)
				values ($1, $2, 'main', true, '{"kind":"user","id":"alice"}')`,
		} {
			if _, err := rig.Database.Pool.Exec(t.Context(), statement, project, repo); err != nil {
				t.Fatalf("store a row of %s for %s: %v", table, project, err)
			}
		}
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")

	routes := []string{
		"/api/v1/projects/{key}/architecture-source",
		"/api/v1/projects/{key}/architecture-sources",
		"/api/v2/projects/{key}/architecture-sources",
		"/api/v1/projects/{key}/spec-sources",
		"/api/v2/projects/{key}/spec-sources",
	}
	read := func(route, project, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, strings.Replace(route, "{key}", project, 1), nil, login)
	}
	type caller struct {
		login           string
		public, private bool
	}
	full := []caller{{apitest.BrokerTestPerson, true, true}, {outsider, true, false}}
	limited := []caller{{listed, false, true}, {unlisted, true, false}}
	first := map[string]string{}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		for _, route := range routes {
			state.RequireRole(t, route, func() {
				for _, caller := range callers {
					gone := read(route, missing, caller.login)
					apitest.RequireRefused(t, gone, http.StatusNotFound, apicode.ProjectNotFound.Name())
					for _, project := range []struct {
						key, repo string
						sees      bool
					}{{apitest.BrokerTestProject, publicRepo, caller.public}, {apitest.PrivateTestProject, privateRepo, caller.private}} {
						answer := read(route, project.key, caller.login)
						body := answer.Body.String()
						if !project.sees {
							if got := strings.ReplaceAll(body, project.key, missing); answer.Code != gone.Code || got != gone.Body.String() {
								t.Errorf("%s reads %s of %s while %s: %d %s, want what a project that doesn't exist answers, %d %s",
									caller.login, route, project.key, state.Name, answer.Code, body, gone.Code, gone.Body)
							}
							continue
						}
						if answer.Code != http.StatusOK || !strings.Contains(body, `"`+project.repo+`"`) {
							t.Errorf("%s reads %s of %s while %s: %d %s, want %s", caller.login, route, project.key, state.Name, answer.Code, body, project.repo)
						}
						if before, known := first[route+project.key]; !known {
							first[route+project.key] = body
						} else if body != before {
							t.Errorf("%s reads %s of %s while %s: %s, want %s", caller.login, route, project.key, state.Name, body, before)
						}
					}
				}
			})
		}
	})

	for _, table := range []string{"architecture_sources", "spec_sources"} {
		storetest.HideFromRequests(t, rig.Database, table, `project_key = '`+apitest.BrokerTestProject+`'`)
	}
	for _, route := range routes {
		if answer := read(route, apitest.BrokerTestProject, apitest.BrokerTestPerson); answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), publicRepo) {
			t.Errorf("with the project's sources hidden from the role of requests, %s answers %d %s", route, answer.Code, answer.Body)
		}
	}
}
