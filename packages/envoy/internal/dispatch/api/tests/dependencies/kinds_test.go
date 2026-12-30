//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type sentAs struct{}

const bootRepairPath = "/boot-repair/"

type dependencyRig struct {
	*testserver.RouteTour
	cross   *apitest.CrossRankRig
	daemons map[string]testserver.TourCaller
}

func newDependencyRig(t *testing.T) *dependencyRig {
	t.Helper()
	apitest.UseQualifiedPlanWriter(t)
	var registry pgx.ConnConfig
	advisorystore.TraceConn(&registry)
	tour := testserver.NewRouteTourTracing(t, multitracer.New(registry.Tracer, parkingTracer{}))
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	routes := tour.Handler
	tour.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project, repairs := strings.CutPrefix(r.URL.Path, bootRepairPath)
		if !repairs {
			routes.ServeHTTP(w, r)
			return
		}
		deps := *api.ServerDepsForTest(tour.Served)
		deps.ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{project}})
		if _, err := api.RunParentStatusRepairAtBootForTest(r.Context(), deps); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return &dependencyRig{RouteTour: tour, daemons: map[string]testserver.TourCaller{}, cross: &apitest.CrossRankRig{
		T: t, H: tour.Handler, Db: tour.Database, Projects: map[string]bool{},
	}}
}

func (rig *dependencyRig) graph(t *testing.T) string {
	t.Helper()
	var graph string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select string_agg(line, E'\n' order by line) from (
			select concat_ws(' ', key, 'under', parent_key, 'priority', priority, 'open', status <> 'done') as line from issues
			union all select concat_ws(' ', issue_key, kind, target_key) from issue_links
			union all select concat_ws(' ', id, attributes->>'issue', attributes->>'tasks') from workflow_nodes where kind = 'plan'
		) lines`).Scan(&graph); err != nil {
		t.Fatalf("read the wait graph: %v", err)
	}
	return graph
}

type dependencyRoles struct {
	t       *testing.T
	rig     *dependencyRig
	project string
	issues  map[string]string
	facts   map[string]string
}

func (roles dependencyRoles) daemon() testserver.TourCaller {
	roles.t.Helper()
	caller, known := roles.rig.daemons[roles.project]
	if !known {
		caller = testserver.OutageByItsDaemon(roles.t, roles.rig.RouteTour, roles.project, nil).As
		roles.rig.daemons[roles.project] = caller
	}
	return caller
}

func (roles dependencyRoles) inProjectOf(role string) dependencyRoles {
	roles.t.Helper()
	roles.project, _, _ = strings.Cut(roles.key(role), "-")
	return roles
}

func (roles dependencyRoles) key(role string) string {
	roles.t.Helper()
	key, planted := roles.issues[role]
	if !planted {
		roles.t.Fatalf("the fixture has no issue for the role %q", role)
	}
	return key
}

func (roles dependencyRoles) sequence(role string) int {
	roles.t.Helper()
	return apitest.IssueLastSeq(roles.t, roles.rig.Database, roles.key(role))
}

func (roles dependencyRoles) asPerson(method, path string, body any) *http.Request {
	roles.t.Helper()
	return apitest.NewDispatchRequest(roles.t, method, path, body, "alice")
}

func (roles dependencyRoles) as(caller testserver.TourCaller, method, path string, body any) *http.Request {
	roles.t.Helper()
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}})
	request := roles.rig.Request(roles.t, *route, testserver.TourRequest{As: caller, Body: body}, "")
	return request.WithContext(context.WithValue(request.Context(), sentAs{}, caller))
}

func (roles dependencyRoles) architect() testserver.TourCaller {
	roles.t.Helper()
	rig := testserver.TaskWorkflowRig{RouteTour: roles.rig.RouteTour, Issue: apitest.TourIssue{Key: roles.key("issue")}}
	return rig.Worker(roles.t, "session-architect-"+roles.project)
}

func (roles dependencyRoles) send(what string, request *http.Request) *httptest.ResponseRecorder {
	roles.t.Helper()
	response := roles.rig.Serve(request)
	if response.Code/100 != 2 {
		roles.t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
	}
	return response
}

func (roles dependencyRoles) plant(role, parent string) {
	roles.t.Helper()
	var above any
	if parent != "" {
		above = roles.key(parent)
	}
	number := len(roles.issues) + 1
	key := fmt.Sprintf("%s-%d", roles.project, number)
	apitest.SeedExec(roles.t, roles.rig.Database, "the "+role, `
		with counted as (update projects set next_number = $3::int + 1 where key = $2)
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		values ($1, $2, $3, $4, 'todo', '{"kind":"user","id":"alice"}', 'Z' || (1000 + $3::int), $5)`,
		key, roles.project, number, "The "+role, above)
	roles.issues[role] = key
}

func (roles dependencyRoles) waits(waiter, blocker string) {
	roles.t.Helper()
	apitest.SeedExec(roles.t, roles.rig.Database, waiter+" waits on "+blocker,
		`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, roles.key(waiter), roles.key(blocker))
}

func (roles dependencyRoles) set(role, assignments string) {
	roles.t.Helper()
	apitest.SeedExec(roles.t, roles.rig.Database, "the "+role, `update issues set `+assignments+` where key = $1`, roles.key(role))
}

func (roles dependencyRoles) planRequest(role string, generation int, tasks ...map[string]any) *http.Request {
	roles.t.Helper()
	return roles.as(roles.inProjectOf(role).daemon(), http.MethodPut, "/api/v2/issues/"+roles.key(role)+"/plans/"+uuid.NewString(),
		map[string]any{"source": "default", "generation": generation, "tasks": tasks})
}

func (roles dependencyRoles) selects(role string, tasks ...map[string]any) {
	roles.t.Helper()
	roles.send("select the plan of the "+role, roles.planRequest(role, 1, tasks...))
}

func (roles dependencyRoles) documentPlanRequest(version int, tasks ...map[string]any) *http.Request {
	roles.t.Helper()
	return roles.as(roles.daemon(), http.MethodPut, "/api/v2/issues/"+roles.key("issue")+"/plans/"+roles.facts["plan"], map[string]any{
		"source": "owner", "artifact_id": roles.facts["document"], "version": version, "generation": 1, "tasks": tasks,
	})
}

func (roles dependencyRoles) importRequest(role string, tasks ...map[string]any) *http.Request {
	roles.t.Helper()
	return roles.as(roles.inProjectOf(role).daemon(), http.MethodPut, "/api/v2/issues/"+roles.key(role)+"/workflow/import", map[string]any{
		"import_id": uuid.NewString(), "attempts": []any{},
		"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1, "tasks": tasks},
	})
}

type dependencySeed func(t *testing.T, rig *dependencyRig, project string) dependencyRoles

func (seed dependencySeed) then(more func(roles dependencyRoles)) dependencySeed {
	return func(t *testing.T, rig *dependencyRig, project string) dependencyRoles {
		t.Helper()
		roles := seed(t, rig, project)
		more(roles)
		return roles
	}
}

func planting(trees ...string) dependencySeed {
	return func(t *testing.T, rig *dependencyRig, project string) dependencyRoles {
		t.Helper()
		apitest.CreateTestProject(t, rig.Handler, project)
		roles := dependencyRoles{
			t: t, rig: rig, project: project, issues: map[string]string{}, facts: map[string]string{},
		}
		for _, role := range trees {
			roles.plant(role+" root", "")
			roles.plant(role, role+" root")
		}
		return roles
	}
}

func patching(version, role string, body map[string]any) func(dependencyRoles) *http.Request {
	return requesting(http.MethodPatch, version, role, "", func(dependencyRoles) map[string]any { return body })
}

func putting(role string, state map[string]any) func(dependencyRoles) *http.Request {
	return requesting(http.MethodPut, "v2", role, "/state", func(dependencyRoles) map[string]any { return state })
}

func requesting(method, version, role, path string, body func(dependencyRoles) map[string]any) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request {
		roles.t.Helper()
		return roles.asPerson(method, "/api/"+version+"/issues/"+roles.key(role)+path, body(roles))
	}
}

func creating(version string, body func(dependencyRoles) map[string]any) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request {
		roles.t.Helper()
		created := map[string]any{"project": roles.project, "title": "A new issue of " + roles.project, "force": true}
		maps.Copy(created, body(roles))
		return roles.asPerson(http.MethodPost, "/api/"+version+"/issues", created)
	}
}

func issueNeed(roles dependencyRoles, role string) string { return "dispatch://" + roles.key(role) }

func taskNeed(roles dependencyRoles, role, task string) string {
	return issueNeed(roles, role) + "/tasks/default/" + task
}

func delegated(roles dependencyRoles) map[string]any {
	return map[string]any{"id": "work", "role": "implementer", "child_issue": roles.key("child")}
}

const legionRun = `status = 'in_progress', labels = '{legion}'`

func (roles dependencyRoles) managed() {
	roles.t.Helper()
	roles.set("issue root", legionRun)
	roles.set("issue", `status = 'testing'`)
	roles.send("publish the architect of the parent", roles.as(roles.daemon(), http.MethodPut, "/api/v2/issues/"+roles.key("issue root")+"/role-holder-session-set",
		map[string]any{"holders": []any{map[string]any{"role": "architect", "session": "session-architect-" + roles.project}}}))
}

func admitting(beside map[string]any) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request {
		body := map[string]any{"expected_sequence": roles.sequence("issue"), "check_admission": true, "status": "in_progress"}
		maps.Copy(body, beside)
		return roles.as(roles.daemon(), http.MethodPatch, "/api/v1/issues/"+roles.key("issue"), body)
	}
}

type dependencyKind struct {
	name                       string
	seed                       dependencySeed
	request                    func(dependencyRoles) *http.Request
	exclusive, shared, ownKeys []string
	noDeploymentLock           bool
	keepsGraph                 bool
}

func dependencyKinds() []dependencyKind {
	const closed = `status = 'done', closed_at = now()`
	noComponents := map[string]any{"mode": "none", "reason": "It changes no component."}
	issue := []string{"issue"}
	parent := []string{"parent"}
	blockers := []string{"blocker", "far"}
	swap := planting("issue", "kept", "added", "far", "removed", "beyond").then(func(roles dependencyRoles) {
		roles.waits("issue", "kept")
		roles.waits("issue", "removed")
		roles.waits("added root", "far")
		roles.waits("removed root", "beyond")
	})
	admissible := planting("issue", "blocker").then(func(roles dependencyRoles) {
		roles.waits("issue", "blocker")
		roles.set("blocker", closed)
		roles.set("issue", `labels = '{legion}'`)
	})
	move := planting("issue", "parent", "blocker", "distant").then(func(roles dependencyRoles) {
		roles.waits("issue", "blocker")
		roles.waits("issue root", "blocker")
		roles.waits("parent root", "distant")
	})
	create := planting("parent", "blocker", "far").then(func(roles dependencyRoles) { roles.waits("blocker root", "far") })
	waited := planting("issue", "waiter").then(func(roles dependencyRoles) { roles.waits("waiter", "issue") })
	reopened := waited.then(func(roles dependencyRoles) { roles.set("issue", closed) })
	running := planting("issue").then(func(roles dependencyRoles) { roles.set("issue", legionRun) })
	managed := waited.then(dependencyRoles.managed)
	sourced := planting("issue", "source", "far").then(func(roles dependencyRoles) { roles.waits("source root", "far") })
	planned := sourced.then(func(roles dependencyRoles) {
		roles.selects("source", apitest.GraphTask("made"))
		roles.selects("issue", apitest.GraphTask("work"))
	})
	delegating := planting("issue", "far").then(func(roles dependencyRoles) {
		roles.plant("child", "issue")
		roles.waits("child", "far")
	})
	advancing := planting("issue").then(func(roles dependencyRoles) {
		apitest.CreateTestPriority(roles.t, roles.rig.Handler, map[string]any{"id": advanced(roles), "title": "A priority"}, "alice")
	})

	return []dependencyKind{
		{
			name: "blocked_by", seed: swap, exclusive: issue, shared: []string{"kept", "added", "far", "removed"},
			request: requesting(http.MethodPatch, "v1", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"blocked_by": []string{roles.key("kept"), roles.key("added")}}
			}),
		},
		{
			name: "needs", seed: swap, exclusive: issue, shared: []string{"kept", "added", "far", "removed"},
			request: requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"needs": []string{roles.key("kept"), roles.key("added")}}
			}),
		},
		{
			name: "needs_add", seed: swap, exclusive: issue, shared: []string{"added", "far"},
			request: requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"needs_add": []string{roles.key("added")}}
			}),
		},
		{
			name: "needs_remove", seed: swap, exclusive: issue, shared: []string{"removed"},
			request: requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"needs_remove": []string{roles.key("removed")}}
			}),
		},
		{
			name: "a reparent", seed: move, exclusive: []string{"issue", "parent"}, shared: []string{"blocker", "distant"},
			request: requesting(http.MethodPatch, "v1", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"parent": roles.key("parent")}
			}),
		},
		{
			name: "a reparent of a root", seed: move, exclusive: []string{"issue root", "parent"}, shared: []string{"blocker", "distant"},
			request: requesting(http.MethodPatch, "v2", "issue root", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"parent": roles.key("parent")}
			}),
		},
		{
			name: "an unlink", seed: planting("issue"), exclusive: issue, ownKeys: issue,
			request: patching("v2", "issue", map[string]any{"parent": nil}),
		},
		{
			name: "an unlink that adds a need", seed: swap, exclusive: issue, shared: []string{"added", "far"}, ownKeys: issue,
			request: requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"parent": nil, "needs_add": []string{roles.key("added")}}
			}),
		},
		{
			name: "an unlink by the close of the parent", seed: planting("issue"), exclusive: issue, ownKeys: issue,
			request: requesting(http.MethodPost, "v1", "issue root", "/status-change", func(dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "unlink_children": true}
			}),
		},
		{
			name: "an unlink of two children by a state write", exclusive: []string{"issue root"}, ownKeys: []string{"issue", "sibling"},
			seed:    planting("issue").then(func(roles dependencyRoles) { roles.plant("sibling", "issue root") }),
			request: putting("issue root", map[string]any{"state": "done", "unlink_children": true}),
		},
		{
			name: "an unlink of a child beside one that the caller may not see", exclusive: []string{"issue root"}, ownKeys: issue,
			seed: planting("issue").then(func(roles dependencyRoles) {
				hidden := planting("hidden")(roles.t, roles.rig, roles.project+"H")
				apitest.SeedExec(roles.t, roles.rig.Database, "the private child", `update issues set parent_key = $2 where key = $1`, hidden.key("hidden"), roles.key("issue root"))
				apitest.SeedExec(roles.t, roles.rig.Database, "its private project", `update projects set owner = 'carol', visibility = 'private' where key = $1`, hidden.project)
			}),
			request: putting("issue root", map[string]any{"state": "done", "unlink_children": true}),
		},
		{
			name: "a create under a parent with blockers", seed: create, exclusive: parent, shared: blockers,
			request: creating("v1", func(roles dependencyRoles) map[string]any {
				return map[string]any{"parent": roles.key("parent"), "blocked_by": []string{roles.key("blocker")}}
			}),
		},
		{
			name: "a create under a parent with needs", seed: create, exclusive: parent, shared: blockers,
			request: creating("v2", func(roles dependencyRoles) map[string]any {
				return map[string]any{"parent": roles.key("parent"), "needs": []string{roles.key("blocker")}}
			}),
		},
		{
			name: "a create under a parent", seed: create, shared: parent,
			request: creating("v2", func(roles dependencyRoles) map[string]any { return map[string]any{"parent": roles.key("parent")} }),
		},
		{
			name: "a create with blockers", seed: create, shared: blockers,
			request: creating("v2", func(roles dependencyRoles) map[string]any {
				return map[string]any{"needs": []string{roles.key("blocker")}}
			}),
		},
		{
			name: "a GitHub import under a parent with blockers", seed: create, exclusive: parent, shared: blockers,
			request: creating("v1", func(roles dependencyRoles) map[string]any {
				return map[string]any{"external": githubIssue(roles), "parent": roles.key("parent"), "blocked_by": []string{roles.key("blocker")}}
			}),
		},
		{
			name: "a GitHub import under a parent", seed: create, shared: parent,
			request: creating("v2", func(roles dependencyRoles) map[string]any {
				return map[string]any{"external": githubIssue(roles), "parent": roles.key("parent")}
			}),
		},
		{
			name: "a GitHub import with blockers", seed: create, shared: blockers,
			request: creating("v2", func(roles dependencyRoles) map[string]any {
				return map[string]any{"external": githubIssue(roles), "needs": []string{roles.key("blocker")}}
			}),
		},
		{
			name: "an own priority set", seed: planting("issue"), exclusive: issue,
			request: patching("v1", "issue", map[string]any{"priority": 2}),
		},
		{
			name: "an own priority cleared", exclusive: issue,
			seed:    planting("issue").then(func(roles dependencyRoles) { roles.set("issue", `priority = 2`) }),
			request: patching("v2", "issue", map[string]any{"priority": nil}),
		},
		{
			name: "refuse_open_foreign_children", seed: running, exclusive: issue, keepsGraph: true,
			request: patching("v2", "issue", map[string]any{"status": "retro", "refuse_open_foreign_children": true}),
		},
		{name: "a close", seed: waited, exclusive: issue, request: patching("v2", "issue", map[string]any{"status": "done"})},
		{
			name: "a close by a marked status write", seed: waited, exclusive: issue,
			request: requesting(http.MethodPost, "v2", "issue", "/status-writes", func(roles dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "expected_sequence": roles.sequence("issue"), "write_id": uuid.NewString()}
			}),
		},
		{
			name: "a close by a status change", seed: waited, exclusive: issue,
			request: requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any { return map[string]any{"status": "done"} }),
		},
		{
			name: "a close by a state write", seed: waited, exclusive: issue,
			request: putting("issue", map[string]any{"state": "done", "reason": "The work is done."}),
		},
		{
			name: "a verified close", exclusive: issue,
			seed: waited.then(func(roles dependencyRoles) {
				apitest.SeedExec(roles.t, roles.rig.Database, "the default branch of "+apitest.TourCloseRepo,
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.TourCloseRepo)
				number := 1000 + int(roles.rig.Keys.Add(1))
				apitest.WriteKnownMergeOnBase(roles.t, roles.rig.Database, apitest.TourCloseRepo, number,
					apitest.HeadCommit, roles.key("issue"), "main", apitest.MergeCommit)
				apitest.VerifyFixturePullRepository(roles.t, roles.rig.Database, apitest.TourCloseRepo, number)
			}),
			request: requesting(http.MethodPost, "v2", "issue", "/close", func(roles dependencyRoles) map[string]any {
				return map[string]any{"request_id": uuid.NewString(), "expected_revision": roles.sequence("issue")}
			}),
		},
		{
			name: "a cancelling close", seed: managed, exclusive: issue,
			request: func(roles dependencyRoles) *http.Request {
				return roles.as(roles.architect(), http.MethodPost, "/api/v2/issues/"+roles.key("issue")+"/close", map[string]any{
					"request_id": uuid.NewString(), "expected_revision": roles.sequence("issue"), "reason": "The parent no longer wants this work.",
				})
			},
		},
		{
			name: "a fold", exclusive: issue,
			seed: managed.then(func(roles dependencyRoles) {
				roles.plant("carrier", "")
				roles.send("title the issue", patching("v2", "issue", map[string]any{"title": "Fold this issue"})(roles))
			}),
			request: func(roles dependencyRoles) *http.Request {
				return roles.as(roles.architect(), http.MethodPatch, "/api/v2/issues/"+roles.key("issue"), map[string]any{
					"status": "done", "folded_into": roles.key("carrier"), "fold_reason": "The carrier holds this work now.",
					"expected_sequence": roles.sequence("issue"),
				})
			},
		},
		{
			name: "the end of an outage", exclusive: issue,
			seed: planting("waiter").then(func(roles dependencyRoles) {
				joined := roles.send("join the outage", outage(roles, map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step", "subject": roles.project + "-9/a/1/tester/1", "episode": 1,
				}))
				roles.issues["issue"] = apitest.DecodeBody[core.LegionOutageRecord](roles.t, joined).Issue
				roles.waits("waiter", "issue")
			}),
			request: func(roles dependencyRoles) *http.Request {
				return outage(roles, map[string]any{"action": "end", "item": 1, "effect": 2})
			},
		},
		{name: "a reopen", seed: reopened, exclusive: issue, request: patching("v2", "issue", map[string]any{"status": "todo"})},
		{
			name: "a reopen by a status change", seed: reopened, exclusive: issue,
			request: requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any { return map[string]any{"status": "todo"} }),
		},
		{
			name: "a reopen by a state write", seed: reopened, exclusive: issue,
			request: putting("issue", map[string]any{"state": "todo"}),
		},
		{
			name: "a reopen that the parent-status rule repeats above", exclusive: issue,
			seed: reopened.then(func(roles dependencyRoles) {
				roles.set("issue root", closed)
				rule := &api.ServerDepsForTest(roles.rig.Served).ParentStatusRule
				held := append(slices.Clone(rule.Projects), roles.project)
				slices.Sort(held)
				*rule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: held})
			}),
			request: patching("v2", "issue", map[string]any{"status": "todo"}),
		},
		{
			name: "a reopen by the boot repair", exclusive: []string{"issue root"},
			seed: planting("issue").then(func(roles dependencyRoles) { roles.set("issue root", closed) }),
			request: func(roles dependencyRoles) *http.Request {
				return roles.asPerson(http.MethodPost, bootRepairPath+roles.project, nil)
			},
		},
		{
			name: "a stop by a move to backlog", seed: running, exclusive: issue, keepsGraph: true,
			request: patching("v2", "issue", map[string]any{"status": "backlog"}),
		},
		{
			name: "a stop by a state write", seed: running, exclusive: issue, keepsGraph: true,
			request: putting("issue", map[string]any{"state": "backlog"}),
		},
		{
			name: "a stop by the removal of the legion label", seed: running, exclusive: issue, keepsGraph: true,
			request: patching("v2", "issue", map[string]any{"labels": []string{}}),
		},
		{
			name: "check_admission", seed: admissible, shared: issue, keepsGraph: true,
			request: admitting(nil),
		},
		{
			name: "check_admission beside components", seed: admissible, exclusive: issue, keepsGraph: true,
			request: admitting(map[string]any{"components": noComponents}),
		},
		{
			name: "check_admission beside a repo", seed: admissible, exclusive: issue, keepsGraph: true,
			request: admitting(map[string]any{"repo": "acme/widgets"}),
		},
		{
			name: "a first plan", seed: planting("issue"), exclusive: issue,
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 1, apitest.GraphTask("work"))
			},
		},
		{
			name: "a plan that needs an issue", seed: planned, exclusive: issue, shared: []string{"source", "far"},
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 2, apitest.GraphTask("work", issueNeed(roles, "source")))
			},
		},
		{
			name: "a plan that needs a task", seed: planned, exclusive: issue, shared: []string{"source", "far"},
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 2, apitest.GraphTask("work", taskNeed(roles, "source", "made")))
			},
		},
		{
			name: "a new version of a plan that needs an issue", exclusive: issue, shared: []string{"source", "far"},
			seed: planting("source", "far").then(func(roles dependencyRoles) {
				roles.waits("source root", "far")
				roles.plant("issue root", "")
				created := apitest.DecodeBody[apitest.TourIssue](roles.t, roles.send("create the issue", roles.asPerson(http.MethodPost, "/api/v2/issues", map[string]any{
					"project": roles.project, "title": "The issue", "parent": roles.key("issue root"), "force": true,
					"spec": ":::plan_task{#work}\nCarry out work.\n:::\n",
				})))
				testserver.AwaitSettled(roles.t, roles.rig.Database, created.Document)
				roles.issues["issue"], roles.facts["document"], roles.facts["plan"] = created.Key, created.Document, uuid.NewString()
				roles.send("select the first version", roles.documentPlanRequest(1, apitest.GraphTask("work")))
				apitest.EditToVersion(roles.t, roles.rig.Handler, created.Document, 2, map[string]any{
					"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
				})
			}),
			request: func(roles dependencyRoles) *http.Request {
				return roles.documentPlanRequest(2, apitest.GraphTask("work", issueNeed(roles, "source")))
			},
		},
		{
			name: "a plan that drops a need", exclusive: issue, shared: []string{"source"},
			seed: sourced.then(func(roles dependencyRoles) {
				roles.selects("issue", apitest.GraphTask("work", issueNeed(roles, "source")))
			}),
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 2, apitest.GraphTask("work"))
			},
		},
		{
			name: "a plan that drops a task another plan needs", exclusive: issue,
			seed: planting("issue", "waiter").then(func(roles dependencyRoles) {
				roles.selects("issue", apitest.GraphTask("work"), apitest.GraphTask("rest"))
				roles.selects("waiter", apitest.GraphTask("next", taskNeed(roles, "issue", "work")))
			}),
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 2, apitest.GraphTask("rest"))
			},
		},
		{
			name: "a plan that delegates to a child", seed: delegating, exclusive: issue, shared: []string{"far"},
			request: func(roles dependencyRoles) *http.Request { return roles.planRequest("issue", 1, delegated(roles)) },
		},
		{
			name: "an import of a plan", seed: planting("issue"), exclusive: issue,
			request: func(roles dependencyRoles) *http.Request {
				return roles.importRequest("issue", apitest.GraphTask("work"))
			},
		},
		{
			name: "an import of a plan that delegates to a child", seed: delegating, exclusive: issue, shared: []string{"far"},
			request: func(roles dependencyRoles) *http.Request { return roles.importRequest("issue", delegated(roles)) },
		},
		{
			name: "an import of a plan that needs an issue", seed: sourced, exclusive: issue, shared: []string{"source", "far"},
			request: func(roles dependencyRoles) *http.Request {
				work := apitest.GraphTask("work", issueNeed(roles, "source"))
				work["qualified_needs"] = []any{map[string]any{"reference": issueNeed(roles, "source"), "issue": roles.key("source")}}
				return roles.importRequest("issue", work)
			},
		},
		{
			name: "advances set", seed: advancing, exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			request: requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
				return map[string]any{"advances": []string{advanced(roles)}}
			}),
		},
		{
			name: "advances cleared", exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			seed: advancing.then(func(roles dependencyRoles) {
				roles.send("advance the priority", patching("v2", "issue", map[string]any{"advances": []string{advanced(roles)}})(roles))
			}),
			request: patching("v2", "issue", map[string]any{"advances": []string{}}),
		},
		{
			name: "repo set", seed: planting("issue"), exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			request: patching("v2", "issue", map[string]any{"repo": "acme/widgets"}),
		},
		{
			name: "repo cleared", exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			seed:    planting("issue").then(func(roles dependencyRoles) { roles.set("issue", `repo = 'acme/widgets'`) }),
			request: patching("v2", "issue", map[string]any{"repo": nil}),
		},
		{
			name: "components set", seed: planting("issue"), exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			request: patching("v2", "issue", map[string]any{"components": noComponents}),
		},
		{
			name: "components cleared", exclusive: issue, noDeploymentLock: true, keepsGraph: true,
			seed: planting("issue").then(func(roles dependencyRoles) {
				apitest.SeedExec(roles.t, roles.rig.Database, "the components", `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'None.')`, roles.key("issue"))
			}),
			request: patching("v2", "issue", map[string]any{"components": map[string]any{"mode": "inherit"}}),
		},
	}
}

func advanced(roles dependencyRoles) string {
	return "advanced-by-" + strings.ToLower(roles.project)
}

func githubIssue(roles dependencyRoles) string {
	return "acme/" + strings.ToLower(roles.project) + "#1"
}

func outage(roles dependencyRoles, body map[string]any) *http.Request {
	roles.t.Helper()
	return roles.as(roles.daemon(), http.MethodPost, "/api/v2/projects/"+roles.project+"/legion-outages", body)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestEachDependencyWriteHoldsTheDependencyLock(t *testing.T) {
	rig := newDependencyRig(t)
	for i, kind := range dependencyKinds() {
		t.Run(kind.name, func(t *testing.T) {
			roles := kind.seed(t, rig, fmt.Sprintf("DEP%d", i+1))
			for _, role := range slices.Concat(kind.exclusive, kind.shared, kind.ownKeys) {
				roles.key(role)
			}
			before := rig.graph(t)
			var answer *httptest.ResponseRecorder
			t.Run("witnessed", func(t *testing.T) {
				if !kind.noDeploymentLock {
					apitest.InstallDependencyWitness(t, rig.Database, apitest.WitnessTrees)
				}
				answer = rig.Serve(kind.request(roles))
			})
			if answer.Code/100 != 2 {
				t.Fatalf("%s answered %d %s", kind.name, answer.Code, answer.Body.String())
			}
			if changed := rig.graph(t) != before; changed == kind.keepsGraph {
				t.Errorf("%s changed the wait graph: %t, want %t", kind.name, changed, !kind.keepsGraph)
			}
		})
	}
}
