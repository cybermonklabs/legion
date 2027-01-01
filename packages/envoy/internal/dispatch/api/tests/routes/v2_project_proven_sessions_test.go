//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func v2ListedProvenSessions(t *testing.T, handler http.Handler, project string) bool {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects?limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects on /api/v2: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range apitest.DecodeBody[core.PageForTest[apitest.ProvenSessionsRow]](t, response).Items {
		if row.Key != project {
			continue
		}
		if row.ProvenSessions == nil {
			t.Fatalf("GET /api/v2/projects lists %s with no proven_sessions: %s", project, response.Body.String())
		}
		return *row.ProvenSessions
	}
	t.Fatalf("project %s is not in the /api/v2 list: %s", project, response.Body.String())
	return false
}

// TestV2PatchWritesAndRemovesTheProvenSessionsSetting: proven_sessions is a setting, so a patch
// naming it, true or false, needs the settings scope: the shared token is 403 OAUTH_SCOPE_REQUIRED
// for both and changes nothing. PATCH /api/v2/projects/{key} with proven_sessions true from a token
// holding settings alone turns the setting on as PUT /api/v1/projects/{key}/proven-sessions does -
// the answer, GET /api/v2/projects and GET /api/v1/projects all read it on, and one project.updated
// names the session that wrote it - and a second such patch changes nothing and appends nothing.
// proven_sessions false from a personal token holding person and settings turns the setting off as
// the DELETE does, and its event names the person. A PUT on /api/v1 and a patch on /api/v2 read
// back the same setting in both versions.
func TestV2PatchWritesAndRemovesTheProvenSessionsSetting(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	const project, writer = "PROVENV2", "ses-turns-proven-sessions-on-v2"
	path := "/api/v2/projects/" + project
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": project, "name": "Proven sessions on /api/v2"}); created.Code != http.StatusCreated {
		t.Fatalf("a person's create of %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	requireSetting := func(t *testing.T, what string, want bool, updates int) {
		t.Helper()
		if listed := v2ListedProvenSessions(t, rig.Handler, project); listed != want {
			t.Errorf("%s: GET /api/v2/projects lists %s with proven_sessions %t, want %t", what, project, listed, want)
		}
		if listed := apitest.ListedProvenSessions(t, rig.Handler, project); listed != want {
			t.Errorf("%s: GET /api/v1/projects lists %s with proven_sessions %t, want %t", what, project, listed, want)
		}
		if count := apitest.ProjectUpdates(t, rig.Database, project); count != updates {
			t.Errorf("%s: %s holds %d project.updated events, want %d", what, project, count, updates)
		}
	}
	requireWriter := func(t *testing.T, what string, recorded model.Actor, want bool) {
		t.Helper()
		update := apitest.LatestProjectUpdate(t, rig.Database, project)
		if update.Actor.Kind != recorded.Kind || update.Actor.ID != recorded.ID {
			t.Errorf("%s: the project.updated event records %s:%s, want %s:%s", what, update.Actor.Kind, update.Actor.ID, recorded.Kind, recorded.ID)
		}
		if update.ProvenSessions == nil || *update.ProvenSessions != want {
			t.Errorf("%s: the project.updated event carries proven_sessions %v, want %t", what, update.ProvenSessions, want)
		}
	}
	requireSetting(t, "a new project", false, 0)
	settingsOnly := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "a settings-scoped token", []string{model.ScopeSettings}).Token

	for _, on := range []bool{true, false} {
		refused := rig.Serve(apitest.BrokerRequest(t, http.MethodPatch, path, map[string]any{
			"proven_sessions": on, "actor": map[string]any{"kind": "session", "id": writer},
		}, "Bearer agent-token", ""))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
			t.Errorf("the shared token's patch of proven_sessions %t: status=%d body=%s, want 403 %s",
				on, refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.Name())
		}
		requireSetting(t, "after the shared token's patch", false, 0)
	}

	turnOn := func(t *testing.T) *httptest.ResponseRecorder {
		return rig.Serve(apitest.BrokerRequest(t, http.MethodPatch, path, map[string]any{
			"proven_sessions": true, "actor": map[string]any{"kind": "session", "id": writer},
		}, "Bearer "+settingsOnly, ""))
	}
	if !apitest.AnsweredProvenSessions(t, "the settings-scoped token's patch of proven_sessions true", http.StatusOK, turnOn(t)) {
		t.Errorf("the settings-scoped token's patch of proven_sessions true answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's patch", true, 1)
	requireWriter(t, "the settings-scoped token's patch", model.Actor{Kind: "session", ID: writer}, true)
	if !apitest.AnsweredProvenSessions(t, "the settings-scoped token's second patch", http.StatusOK, turnOn(t)) {
		t.Errorf("the settings-scoped token's second patch answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's second patch", true, 1)

	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "a person's settings token", []string{model.ScopePerson, model.ScopeSettings}).Token
	turnOff := rig.Serve(apitest.BrokerRequest(t, http.MethodPatch, path, map[string]any{"proven_sessions": false}, "Bearer "+personal, ""))
	if apitest.AnsweredProvenSessions(t, "the personal token's patch of proven_sessions false", http.StatusOK, turnOff) {
		t.Errorf("the personal token's patch of proven_sessions false answers proven_sessions true, want false")
	}
	requireSetting(t, "after the personal token's patch", false, 2)
	requireWriter(t, "the personal token's patch", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, false)

	if on := rig.Serve(apitest.BrokerRequest(t, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", map[string]any{
		"actor": map[string]any{"kind": "session", "id": writer},
	}, "Bearer "+settingsOnly, "")); on.Code != http.StatusOK {
		t.Fatalf("the settings-scoped token's PUT on /api/v1: status=%d body=%s", on.Code, on.Body.String())
	}
	requireSetting(t, "after the settings-scoped token's PUT on /api/v1", true, 3)
	if apitest.AnsweredProvenSessions(t, "the personal token's second patch of proven_sessions false", http.StatusOK,
		rig.Serve(apitest.BrokerRequest(t, http.MethodPatch, path, map[string]any{"proven_sessions": false}, "Bearer "+personal, ""))) {
		t.Errorf("the personal token's second patch answers proven_sessions true, want false")
	}
	requireSetting(t, "after the personal token's second patch", false, 4)
}
