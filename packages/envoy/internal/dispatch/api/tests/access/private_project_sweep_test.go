//go:build testhooks

package access_test

import (
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var sweepKinds = []string{"issues", "projects", "artifacts", "asks", "comments", "messages", "results"}

func sweepKind(pattern string) string {
	kind, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/api/v1/"), "/")
	if !slices.Contains(sweepKinds, kind) {
		return ""
	}
	return kind
}

var sweepWildcard = regexp.MustCompile(`\{([a-z_]+)\}`)

func sweepPath(pattern, id string) string {
	first := true
	return sweepWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if first {
			first = false
			return id
		}
		switch wildcard {
		case "{slug}":
			return "design-notes"
		case "{block_id}":
			return "k1"
		case "{session_id}", "{session}":
			return "a-session"
		case "{phase}":
			return "implement"
		case "{owner}":
			return "owner"
		case "{repo}":
			return "repo"
		}
		return "1"
	})
}

func sweepMissing(pattern, kind string) string {
	switch kind {
	case "issues":
		return sweepPath(pattern, apitest.MissingIssue)
	case "projects":
		return sweepPath(pattern, apitest.MissingProject)
	}
	return sweepPath(pattern, uuid.NewString())
}

func sweepHeld(pattern string, ids []string) []string {
	held := make([]string, 0, len(ids))
	for _, id := range ids {
		held = append(held, sweepPath(pattern, id))
	}
	return held
}

func projectWriteRoutes() []string {
	var routes []string
	for _, route := range core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()) {
		if route.WriteClass == core.ScopeProjectForTest {
			routes = append(routes, route.Method+" "+route.Pattern)
		}
	}
	sort.Strings(routes)
	return routes
}

// If this test fails because it is brittle, delete it.
func TestEveryProjectRouteWritesAnotherPublicProjectsObject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	var reached, routes atomic.Int64
	// Each route is a direct parallel subtest, so its wait for a parallel slot is not counted as this
	// test's own time. The check that the walk reached a route's project check runs when the test
	// cleans up, after every route subtest has ended.
	testcleanup.Add(t, func() {
		t.Logf("the walk reached the project check of %d routes, at %d objects", routes.Load(), reached.Load())
		if reached.Load() == 0 {
			t.Error("the walk reached no route's project check")
		}
	})
	for _, route := range projectWriteRoutes() {
		t.Run("each route/"+route, func(t *testing.T) {
			t.Parallel()
			method, pattern, _ := strings.Cut(route, " ")
			kind := sweepKind(pattern)
			if kind == "" {
				return
			}
			absent := rig.SweepSend(t, apitest.ScopedToken, method, sweepMissing(pattern, kind))
			if absent.Code == "OAUTH_SCOPE_REQUIRED" || absent.Code == "NOT_JSON" {
				return
			}
			if absent.Code != apicode.ProjectScope.V1Name() {
				t.Errorf("%s at an object that does not exist: %d %s, want 403 %s", route, absent.Status, absent.Code, apicode.ProjectScope.V1Name())
			}
			for _, path := range sweepHeld(pattern, rig.SweepMake(t, "PUB", kind)) {
				if got := rig.SweepSend(t, apitest.ScopedToken, method, path); got.Code == apicode.ProjectScope.V1Name() {
					t.Errorf("%s at %s: %d %s, want the handler's answer, as a credential that names no project gets", route, path, got.Status, got.Code)
				}
				reached.Add(1)
			}
			routes.Add(1)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne(t *testing.T) {
	t.Parallel()
	byKind := map[string][]string{}
	for _, route := range projectWriteRoutes() {
		_, pattern, _ := strings.Cut(route, " ")
		kind := sweepKind(pattern)
		if kind == "" {
			continue
		}
		byKind[kind] = append(byKind[kind], route)
	}
	storetest.SkipWithoutDatabase(t)
	var refused, routes atomic.Int64
	t.Run("each kind", func(t *testing.T) {
		for _, kind := range sweepKinds {
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
				type objects struct {
					route, method string
					held          []string
					missing       string
				}
				var filed []objects
				for _, route := range byKind[kind] {
					method, pattern, _ := strings.Cut(route, " ")
					held := sweepHeld(pattern, rig.SweepMake(t, apitest.PrivateTestProject, kind))
					filed = append(filed, objects{route, method, held, sweepMissing(pattern, kind)})
				}
				rig.MakePrivate(t)
				for _, set := range filed {
					before := rig.Written(t)
					absent := rig.SweepSend(t, apitest.ScopedToken, set.method, set.missing)
					reached := false
					for _, path := range set.held {
						got := rig.SweepSend(t, apitest.ScopedToken, set.method, path)
						if got.Status < http.StatusBadRequest {
							t.Errorf("%s at %s by a token that does not name the private project: %d, want a refusal", set.route, path, got.Status)
						}
						if got != absent {
							t.Errorf("%s at %s: %d %s, and at an object that does not exist %d %s, want one answer", set.route, path, got.Status, got.Code, absent.Status, absent.Code)
						}
						if got.Code == apicode.ProjectScope.V1Name() {
							refused.Add(1)
							reached = true
						}
					}
					if reached {
						routes.Add(1)
					}
					if after := rig.Written(t); after != before {
						t.Errorf("%s changed %s to %s for a token that does not name the private project", set.route, before, after)
					}
				}
				for _, route := range byKind[kind] {
					method, pattern, _ := strings.Cut(route, " ")
					for _, path := range sweepHeld(pattern, rig.SweepMake(t, apitest.PrivateTestProject, kind)) {
						if got := rig.SweepSend(t, apitest.NamingToken, method, path); got.Code == apicode.ProjectScope.V1Name() {
							t.Errorf("%s at %s by the token that names the private project: %d %s, want the handler's answer", route, path, got.Status, got.Code)
						}
					}
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	t.Logf("the walk reached the project check of %d routes: %d objects were refused %s", routes.Load(), refused.Load(), apicode.ProjectScope.V1Name())
	if refused.Load() == 0 {
		t.Fatal("the walk reached no route's project check")
	}
}

func foreignKeys[T any](issues []T, key func(T) string) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, key(issue))
	}
	return keys
}

func TestAnAcceptanceListsOnlyThePublicChild(t *testing.T) {
	t.Parallel()
	rig := newCascadeRig(t)
	privateOnly := rig.Issue(t, apitest.BrokerTestProject, "Retro with a private child", nil)
	secret := rig.Issue(t, apitest.PrivateTestProject, "Secret retro child", map[string]any{"parent": privateOnly})
	mixed := rig.Issue(t, apitest.BrokerTestProject, "Retro with mixed children", nil)
	publicChild := rig.Issue(t, "PUB", "Public retro child", map[string]any{"parent": mixed})
	secretChild := rig.Issue(t, apitest.PrivateTestProject, "Secret mixed child", map[string]any{"parent": mixed})
	rig.MakePrivate(t)

	body := map[string]any{"status": "retro", "refuse_open_foreign_children": true}
	only := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+privateOnly, body)
	answer := apitest.DecodeBody[core.ForeignChildOpenErrorForTest](t, only)
	if only.Code != http.StatusConflict || answer.Code != "FOREIGN_CHILD_OPEN" || len(answer.Issues) != 0 || strings.Contains(only.Body.String(), secret) {
		t.Errorf("over a private child alone: status=%d body=%s", only.Code, only.Body.String())
	}
	pair := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+mixed, body)
	answer = apitest.DecodeBody[core.ForeignChildOpenErrorForTest](t, pair)
	keys := foreignKeys(answer.Issues, func(child core.ForeignChildOpenForTest) string { return child.Key })
	if pair.Code != http.StatusConflict || answer.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(keys, []string{publicChild}) || strings.Contains(pair.Body.String(), secretChild) {
		t.Errorf("over a public and a private child: status=%d keys=%v body=%s", pair.Code, keys, pair.Body.String())
	}
}

func TestAParentStatusConflictListsOnlyThePublicChild(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject, "PUB"}})
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	mixed := rig.Issue(t, apitest.BrokerTestProject, "Closed with mixed children", nil)
	publicChild := rig.Issue(t, "PUB", "Public open child", map[string]any{"parent": mixed})
	secretChild := rig.Issue(t, apitest.PrivateTestProject, "Secret open child", map[string]any{"parent": mixed})
	rig.MakePrivate(t)

	type issueKey struct {
		Key string `json:"key"`
	}
	type conflict struct {
		Code   string     `json:"code"`
		Issues []issueKey `json:"issues"`
	}
	listed := func(c conflict) []string { return foreignKeys(c.Issues, func(i issueKey) string { return i.Key }) }
	closed := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+mixed+"/status-change", map[string]any{"status": "done"})
	answer := apitest.DecodeBody[conflict](t, closed)
	if closed.Code != http.StatusConflict || answer.Code != "PARENT_STATUS_CONFLICT" || !slices.Equal(listed(answer), []string{publicChild}) || strings.Contains(closed.Body.String(), secretChild) {
		t.Errorf("a close over a public and a private child: status=%d keys=%v body=%s", closed.Code, listed(answer), closed.Body.String())
	}
}
