//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
)

func v2Refusals(t *testing.T, table []core.ApiRouteForTest) {
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)

	t.Run("a missing issue's comments", func(t *testing.T) {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/NOPE-9/comments", nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
			t.Fatalf("GET /api/v2/issues/NOPE-9/comments answered %d %s, want 404 ISSUE_NOT_FOUND", response.Code, response.Body.String())
		}
	})

	t.Run("a session's route and the app-installation read answer as /api/v1 does", func(t *testing.T) {
		const session = "session-nobody-ever-ran"
		v1 := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, "alice")
		v2 := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/agents/"+session+"/messages", nil, "alice")
		if listed := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, v2); v1.Code != http.StatusOK || v1.Body.String() != "[]\n" ||
			v2.Code != http.StatusOK || listed.Total != 0 || len(listed.Items) != 0 {
			t.Fatalf("a session Dispatch has no row of: /api/v1 %d %s, /api/v2 %d %s, want both 200 and empty",
				v1.Code, v1.Body.String(), v2.Code, v2.Body.String())
		}
		v1 = apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/github/app-installation/nobody/nothing", nil, "alice")
		v2 = apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/repositories/nobody/nothing/app-installation", nil, "alice")
		if v1.Code != http.StatusOK || v2.Code != v1.Code || !apitest.JsonEqual(t, v2.Body.Bytes(), v1.Body.String()) {
			t.Fatalf("a repository GitHub does not show the App: /api/v1 %d %s, /api/v2 %d %s, want one answer",
				v1.Code, v1.Body.String(), v2.Code, v2.Body.String())
		}
	})

	t.Run("a parent loop and a dependency loop answer one code", func(t *testing.T) {
		project := tour.Project(t)
		create := func(title string, fields map[string]any) string {
			t.Helper()
			body := map[string]any{"project": project, "title": title, "force": true}
			maps.Copy(body, fields)
			created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create %q: %d %s", title, created.Code, created.Body.String())
			}
			return apitest.DecodeBody[apitest.TourIssue](t, created).Key
		}
		refusesTheLoop := func(loop, key string, patch map[string]any) {
			t.Helper()
			refused := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+key, patch, "alice")
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CYCLE" {
				t.Errorf("%s: PATCH /api/v2/issues/%s answered %d %s, want 409 ISSUE_CYCLE", loop, key, refused.Code, refused.Body.String())
			}
			read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+key, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("%s: GET /api/v2/issues/%s answered %d %s", loop, key, read.Code, read.Body.String())
			}
			if issue := apitest.DecodeBody[struct {
				Parent    *string  `json:"parent"`
				BlockedBy []string `json:"blocked_by"`
			}](t, read); issue.Parent != nil || len(issue.BlockedBy) != 0 {
				t.Errorf("%s: %s reads %s after the refusal, want it as it stood, with no parent and no blocked_by", loop, key, read.Body.String())
			}
		}
		root := create("A loop's root", nil)
		child := create("A loop's child", map[string]any{"parent": root})
		refusesTheLoop("a parent loop", root, map[string]any{"parent": child})
		blocker := create("A loop's blocker", nil)
		waiter := create("A loop's waiter", map[string]any{"blocked_by": []string{blocker}})
		refusesTheLoop("a dependency loop", blocker, map[string]any{"blocked_by": []string{waiter}})
	})
}
