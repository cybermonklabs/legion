//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARestrictedMemberChangesNoProjectSetting(t *testing.T) {
	t.Parallel()
	const repo = "sample/guide"
	f := testserver.NewAccessFixture(t, testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake(repo)))
	type settingWrite struct {
		name, version, method, suffix string
		body                          any
		status                        int
		seed                          func(*testing.T, string, string)
	}
	put, patch, del := http.MethodPut, http.MethodPatch, http.MethodDelete
	ok, gone := http.StatusOK, http.StatusNoContent
	ownerWrite := func(t *testing.T, path string, input any) {
		t.Helper()
		res := f.Send(t, put, path, input, apitest.AccessOwner)
		if res.Code != ok {
			t.Fatalf("seed %s: %d %s", path, res.Code, res.Body.String())
		}
	}
	seedByPutting := func(input any) func(*testing.T, string, string) {
		return func(t *testing.T, path, _ string) { ownerWrite(t, path, input) }
	}
	branch := map[string]any{"branch": "main"}
	daemon := map[string]any{"state_url": "https://daemon.example.com"}
	seedController := func(t *testing.T, _, project string) {
		t.Helper()
		apitest.SeedExec(t, f.Database, "seed a controller that can be cleared", `insert into project_controllers
			(project_key, session, written_at) values ($1, 'controller-session', now())`, project)
	}
	writes := []settingWrite{
		{"default-assignee", "v1", put, "/default-assignee", map[string]any{"assignee": apitest.AccessFull}, ok, nil},
		{"default-repository", "v1", put, "/default-repository", map[string]any{"repo": repo}, ok, nil},
		{"gated-steps", "v1", put, "/gated-steps", map[string]any{"steps": []string{"criteria"}}, ok, nil},
		{"enable-proven-sessions", "v1", put, "/proven-sessions", nil, ok, nil},
		{"disable-proven-sessions", "v1", del, "/proven-sessions", nil, ok, seedByPutting(nil)},
		{"add-spec-source", "v1", put, "/spec-sources/" + repo, branch, ok, nil},
		{"remove-spec-source", "v1", del, "/spec-sources/" + repo, nil, gone, seedByPutting(branch)},
		{"patch-default-assignee", "v2", patch, "", map[string]any{"default_assignee": apitest.AccessFull}, ok, nil},
		{"patch-default-repository", "v2", patch, "", map[string]any{"default_repository": repo}, ok, nil},
		{"patch-gated-steps", "v2", patch, "", map[string]any{"gated_steps": []string{"criteria"}}, ok, nil},
		{"patch-proven-sessions", "v2", patch, "", map[string]any{"proven_sessions": true}, ok, nil},
	}
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes,
			settingWrite{"add-architecture-source", version, put, "/architecture-sources/" + repo, branch, ok, nil},
			settingWrite{"remove-architecture-source", version, del, "/architecture-sources/" + repo, nil, gone, seedByPutting(branch)},
			settingWrite{"set-daemon", version, put, "/legion/daemon", daemon, ok, nil},
			settingWrite{"clear-daemon", version, del, "/legion/daemon", nil, gone, seedByPutting(daemon)},
			settingWrite{"clear-controller", version, put, "/controller", map[string]any{"session": nil}, ok, seedController},
		)
	}
	mint := func(t *testing.T, login, project string, scopes ...string) string {
		t.Helper()
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": "settings probe", "scopes": scopes, "projects": []string{project},
		}, login)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint token listing %s: %d %s", project, minted.Code, minted.Body.String())
		}
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
		if token == "" {
			t.Fatal("mint returned an empty token")
		}
		return token
	}
	for i, row := range writes {
		t.Run(row.version+"/"+row.name, func(t *testing.T) {
			for a, caller := range []string{"owner", "sign-in", "agent-token"} {
				t.Run(caller, func(t *testing.T) {
					project := fmt.Sprintf("SET%dX%d", i, a)
					f.Project(t, project)
					base := "/api/" + row.version + "/projects/" + project
					path := base + row.suffix
					if row.seed != nil {
						row.seed(t, path, project)
					}
					if listed := f.Send(t, put, base+"/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner); listed.Code != ok {
						t.Fatalf("list limited member: %d %s", listed.Code, listed.Body.String())
					}
					f.MakePrivate(t, project)
					var token string
					if caller == "agent-token" {
						token = mint(t, apitest.AccessRestricted, project, model.ScopePerson, model.ScopeSettings)
					}
					before := projectSettingsSnapshot(t, f, project)
					var response *httptest.ResponseRecorder
					switch caller {
					case "owner":
						response = f.Send(t, row.method, path, row.body, apitest.AccessOwner)
					case "sign-in":
						response = f.Send(t, row.method, path, row.body, apitest.AccessRestricted)
					case "agent-token":
						input := row.body
						if row.name != "default-assignee" {
							fields := map[string]any{"actor": apitest.SessionActor()}
							if original, ok := row.body.(map[string]any); ok {
								for k, v := range original {
									fields[k] = v
								}
							}
							input = fields
						}
						response = apitest.AgentRequest(t, f.Handler, row.method, path, input, token)
					}
					after := projectSettingsSnapshot(t, f, project)
					if caller == "owner" {
						apitest.WantAccess(t, "owner control", response, row.status, apicode.Code{})
						if before == after {
							t.Error("owner control did not change the setting")
						}
						return
					}
					apitest.WantAccess(t, "limited member", response, http.StatusForbidden, apicode.RestrictedMember)
					if before != after {
						t.Errorf("limited member changed a setting or its event log: before %s; after %s", before, after)
					}
				})
			}
		})
	}
	const scopeProject = "NOCFG"
	f.Project(t, scopeProject)
	if listed := f.Send(t, put, "/api/v1/projects/"+scopeProject+"/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner); listed.Code != ok {
		t.Fatalf("list limited member for scope control: %d %s", listed.Code, listed.Body.String())
	}
	f.MakePrivate(t, scopeProject)
	for _, row := range []struct {
		login string
		code  apicode.Code
	}{
		{apitest.AccessOwner, apicode.OAuthScopeRequired},
		{apitest.AccessRestricted, apicode.RestrictedMember},
	} {
		t.Run(row.login+" without settings scope", func(t *testing.T) {
			token := mint(t, row.login, scopeProject, model.ScopeP0)
			before := projectSettingsSnapshot(t, f, scopeProject)
			response := apitest.AgentRequest(t, f.Handler, put, "/api/v1/projects/"+scopeProject+"/default-assignee",
				map[string]any{"assignee": apitest.AccessFull}, token)
			apitest.WantAccess(t, "write without settings scope", response, http.StatusForbidden, row.code)
			if after := projectSettingsSnapshot(t, f, scopeProject); after != before {
				t.Error("the token without settings scope changed the project")
			}
		})
	}
	t.Run("settings refusal precedes the history query", func(t *testing.T) {
		path := "/api/v1/projects/" + scopeProject + "/gated-steps?as_of=2026-01-01T00:00:00Z"
		body := map[string]any{"steps": []string{"criteria"}}
		token := mint(t, apitest.AccessRestricted, scopeProject, model.ScopePerson)
		before := projectSettingsSnapshot(t, f, scopeProject)
		apitest.WantAccess(t, "owner control", f.Send(t, put, path, body, apitest.AccessOwner), http.StatusBadRequest, apicode.AsOfNotServed)
		apitest.WantAccess(t, "limited sign-in", f.Send(t, put, path, body, apitest.AccessRestricted), http.StatusForbidden, apicode.RestrictedMember)
		apitest.WantAccess(t, "limited token", apitest.AgentRequest(t, f.Handler, put, path, body, token), http.StatusForbidden, apicode.RestrictedMember)
		if after := projectSettingsSnapshot(t, f, scopeProject); after != before {
			t.Error("a request with as_of changed the project")
		}
	})
}

func TestTheSettingsListsLeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	const hiddenDefault, hiddenRepo = "hidden.default@example.com", "sample/hidden"
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "SHOWN")
	f.Project(t, "HIDDEN")
	testserver.SeedMember(t, f.Database, f.Deps, hiddenDefault, string(model.MemberFull), "")
	apitest.SeedExec(t, f.Database, "the hidden project's default assignee", `update projects set default_assignee = $1 where key = 'HIDDEN'`, hiddenDefault)
	apitest.SeedExec(t, f.Database, "an architecture source of each project", `
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values
			('HIDDEN', 1, $1, 'main', 1, '{"kind":"system","id":"test"}'),
			('SHOWN', 2, 'sample/shown', 'main', 1, '{"kind":"system","id":"test"}')`, hiddenRepo)
	lists := map[string]string{
		"/api/v1/settings/project-default-assignees": hiddenDefault,
		"/api/v1/settings/architecture-sources":      hiddenRepo,
	}
	read := func(path, login string) (body, headers string) {
		t.Helper()
		response := f.Send(t, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, path+" as "+login, response, http.StatusOK)
		return response.Body.String(), fmt.Sprint(response.Header())
	}
	public := map[string]string{}
	for path, named := range lists {
		public[path], _ = read(path, apitest.AccessFull)
		if !strings.Contains(public[path], `"HIDDEN"`) || !strings.Contains(public[path], named) || !strings.Contains(public[path], `"SHOWN"`) {
			t.Fatalf("%s while both projects are public answers %s, want both and %s", path, public[path], named)
		}
	}
	f.MakePrivate(t, "HIDDEN")
	for path, named := range lists {
		if inside, _ := read(path, apitest.AccessOwner); inside != public[path] {
			t.Errorf("%s answers HIDDEN's owner %s, want %s", path, inside, public[path])
		}
		outside, headers := read(path, apitest.AccessFull)
		if !strings.Contains(outside, `"SHOWN"`) || strings.Contains(outside+headers, "HIDDEN") || strings.Contains(outside+headers, named) {
			t.Errorf("%s answers a full member outside HIDDEN %s with the headers %s, want SHOWN alone", path, outside, headers)
		}
	}
}

func projectSettingsSnapshot(t *testing.T, f testserver.AccessFixture, project string) string {
	t.Helper()
	var state string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'project', to_jsonb(p),
			'architecture_sources', (select jsonb_agg(to_jsonb(a) order by a.repo) from architecture_sources a where a.project_key = p.key),
			'spec_sources', (select jsonb_agg(to_jsonb(s) order by s.repo) from spec_sources s where s.project_key = p.key),
			'daemon', (select to_jsonb(l) from legion_settings l where l.project = p.key),
			'controller', (select to_jsonb(c) from project_controllers c where c.project_key = p.key),
			'events', (select jsonb_agg(jsonb_build_array(e.id, e.seq, e.type, e.actor, e.payload) order by e.id)
				from events e where e.project_key = p.key)
		)::text from projects p where p.key = $1`, project).Scan(&state); err != nil {
		t.Fatalf("read settings and events of %s: %v", project, err)
	}
	return state
}
