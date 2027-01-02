//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var sightMachineWrites = regexp.MustCompile(`/runs/|/steps/\{id\}/(rating|experiment)|attestations/|/role-holder|/notice-comments|/tasks/|/workflow/|/legion/fence|/legion-outages|/privacy-state/` +
	`|/session-moves/(assign|consume)|/projects/\{key\}/(spec-check-)?results|/credential-|/machine-login-lookups|/members/|/projects/\{key\}/access|/deliveries/\{attempt\}|/settings/delivery`)

func (w *sightWalk) machines(writer sightCaller) {
	w.t.Helper()
	for _, name := range slices.Sorted(maps.Keys(w.routes)) {
		route := w.routes[name]
		if route.Method == http.MethodGet || strings.Contains(route.Pattern, "/_test") || !sightMachineWrites.MatchString(route.Pattern) {
			continue
		}
		body, _ := testserver.RouteProbeBodyValue(route).(map[string]any)
		path := w.f.Path(route, w.f.Seen, false)
		response := w.send(writer, sightWrite{step: name, method: route.Method, path: path, body: body})
		w.judge.answer(route, writer.who, apitest.SightCall{Target: path, Sent: []string{w.f.Seen.Issue}}, response)
		if response.Code >= http.StatusInternalServerError {
			w.t.Errorf("%s as %s answers %d %.300s", name, writer.who, response.Code, response.Body.String())
		}
	}
}

func (w *sightWalk) projects(writer sightCaller, repo string) {
	w.t.Helper()
	visible, hidden, cited := w.routed.visible.Key, w.f.HiddenSession, w.cited()
	const post, put, patch, remove = http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete
	const key = "/projects/{key}"
	own := map[string]any{"kind": "session", "id": "session-of-" + writer.who}
	if writer.agent != nil {
		own["id"] = writer.agent.Token
	}
	ask := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		if writer.agent != nil && body != nil {
			body["actor"] = own
		}
		return w.try(writer, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, sent: []string{cited}})
	}
	for _, v := range []string{"/api/v1", "/api/v2"} {
		first := v == "/api/v1"
		at := v + "/projects/" + apitest.SightSeen
		if first {
			ask("the default assignee", put, v+key+"/default-assignee", at+"/default-assignee", map[string]any{"assignee": "alice"})
			ask("the default repository", put, v+key+"/default-repository", at+"/default-repository", map[string]any{"repo": "acme/visible"})
			ask("the gated steps", put, v+key+"/gated-steps", at+"/gated-steps", map[string]any{"steps": []string{"spec"}})
			ask("proven sessions on", put, v+key+"/proven-sessions", at+"/proven-sessions", map[string]any{})
			ask("proven sessions off", remove, v+key+"/proven-sessions", at+"/proven-sessions", map[string]any{})
		} else {
			ask("the project's settings", patch, v+key, at, map[string]any{"default_assignee": "alice", "gated_steps": []string{"spec"}})
			ask("the project's settings back", patch, v+key, at, map[string]any{"gated_steps": []string{}})
		}
		ask("a source of specs", put, v+key+"/spec-sources/{owner}/{repo}", at+"/spec-sources/"+repo, map[string]any{"branch": "main"})
		ask("the source of specs removed", remove, v+key+"/spec-sources/{owner}/{repo}", at+"/spec-sources/"+repo, map[string]any{})
		w.send(sightCaller{login: "alice"}, sightWrite{step: "the controller", method: put, path: at + "/controller", body: map[string]any{"session": nil}})
		ask("the controller cleared", put, v+key+"/controller", at+"/controller", map[string]any{"session": nil})
		ask("a source of the architecture", put, v+key+"/architecture-sources/{owner}/{repo}", at+"/architecture-sources/"+repo, map[string]any{"branch": "main"})
		if first {
			ask("the one source read again", post, v+key+"/architecture-source/sync", at+"/architecture-source/sync", map[string]any{})
			ask("every source read again", post, v+key+"/architecture-sources/sync", at+"/architecture-sources/sync", map[string]any{})
			ask("a source read again", post, v+key+"/architecture-sources/{owner}/{repo}/sync", at+"/architecture-sources/"+repo+"/sync", map[string]any{})
		} else {
			ask("every source read again", post, v+key+"/architecture-syncs", at+"/architecture-syncs", map[string]any{})
		}
		ask("the source removed", remove, v+key+"/architecture-sources/{owner}/{repo}", at+"/architecture-sources/"+repo, map[string]any{})
		if !first {
			both := map[string]any{"architecture": map[string]any{"branch": "main"}, "spec": map[string]any{"branch": "main"}}
			ask("both parts of a source", put, v+key+"/sources/{owner}/{repo}", at+"/sources/"+repo, both)
			ask("both parts of the source removed", remove, v+key+"/sources/{owner}/{repo}", at+"/sources/"+repo, map[string]any{})
		}
		ask("the address of the daemon", put, v+key+"/legion/daemon", at+"/legion/daemon", map[string]any{"state_url": sightHiddenDaemon(w.t)})
		ask("the daemon removed", remove, v+key+"/legion/daemon", at+"/legion/daemon", nil)

		run, on := uuid.NewString(), v+"/issues/"+visible
		ask("a plan of the visible issue", put, v+"/issues/{key}/plans/{id}", on+"/plans/"+run, apitest.TourDefaultPlan())
		ask("a step of the visible issue", put, v+"/issues/{key}/steps/{id}", on+"/steps/"+run, apitest.TourStepStart())
		ask("the commits of that step", put, v+"/issues/{key}/steps/{id}/commit-set", on+"/steps/"+run+"/commit-set", apitest.TourCommits())
	}
	const deploys = "/api/v2/deploys"
	w.try(writer, "", sightWrite{step: "a deploy", method: post, pattern: deploys, path: deploys,
		body: map[string]any{"repo": "acme/visible", "program": "sight-" + uuid.NewString()[:8], "commit": apitest.TourDeployCommit}})
	const setting = "/api/v2/settings/new-issue"
	set := w.send(w.member, sightWrite{step: "the session for new issues", method: put, path: setting, body: map[string]any{"label": "sight", "session": hidden}})
	if set.Code != http.StatusOK {
		w.t.Errorf("seed the hidden session as the one for new issues: %d %.300s", set.Code, set.Body.String())
	}
	ask("the hidden session for new issues removed", remove, setting, setting, nil)
	w.try(writer, "", sightWrite{step: "the hidden session for new issues", method: put, pattern: setting, path: setting,
		body: map[string]any{"label": "sight", "session": hidden}, sent: []string{hidden}, pair: true})
	const settings = "/api/v2/settings"
	w.try(writer, "", sightWrite{step: "the hidden session among the settings", method: patch, pattern: settings, path: settings,
		body: map[string]any{"new_issue": map[string]any{"label": "sight", "session": hidden}}, sent: []string{hidden}, pair: true})
	w.send(sightCaller{login: "alice"}, sightWrite{step: "the setting back", method: remove, path: setting})
	w.reset()
}

func (w *sightWalk) walkProjects() {
	w.t.Helper()
	w.reset()
	repo := strings.ToLower(w.tour.ArchitectureRepo(w.t))
	for _, writer := range w.some(w.member, w.outsider, w.restricted, w.agent) {
		w.projects(writer, repo)
	}
	for _, reader := range w.some(w.outsider, w.restricted, w.agent) {
		w.machines(reader)
	}
}
