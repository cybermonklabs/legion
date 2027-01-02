//go:build testhooks

package checks_test

import (
	"encoding/json"
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type treeWork struct {
	Parent           string
	PriorityFrom     string `json:"priority_from"`
	ResolvedPriority int    `json:"resolved_priority"`
}

type treeComponentOfWork struct {
	DependsOn []string `json:"depends_on"`
	Issues    []struct {
		Key string
		treeWork
		ExternalLinks []struct{ URL string } `json:"external_links"`
	}
}

type treeOfWork struct {
	Components []treeComponentOfWork
	Totals     struct {
		IssuesTotal int `json:"issues_total"`
	}
}

func (tree treeOfWork) work() map[string]treeWork {
	work := map[string]treeWork{}
	for _, component := range tree.Components {
		for _, issue := range component.Issues {
			work[issue.Key] = issue.treeWork
		}
	}
	return work
}

// TestTheArchitectureTreeAnswersTheSameInEachStateOfRowSecurity reads the trees of two projects whose issues stand below each
// other, beside a request pool: with row security off, with it off and a member limited, and with it on. An issue keeps the
// priority that it has from above a parent its reader doesn't see, and the tree names neither that parent nor a source that the
// reader doesn't see. Each answer is the one that the same route gives on the pool of the tables' owner, and the database role
// shows that the route's own statements ran as a request. At the end, rows are hidden from the role of requests one table after
// the other, and each leaves the tree: the route reads every one of those tables in that role.
func TestTheArchitectureTreeAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	for name, private := range map[string]bool{"while a project is private": true, "while every project is public": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testTheArchitectureTreeInEachStateOfRowSecurity(t, private)
		})
	}
}

func testTheArchitectureTreeInEachStateOfRowSecurity(t *testing.T, private bool) {
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon                  = "the second project's own daemon"
		first, second, missing     = apitest.BrokerTestProject, apitest.PrivateTestProject, "NOSUCH"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, app.MountForTest),
	})
	for index, project := range []string{first, second} {
		apitest.SeedExec(t, rig.Database, "an architecture source", `
			insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, $2, 'acme/' || lower($1), 'main', 7, '{"kind":"user","id":"alice"}')`, project, index+1)
		apitest.SeedExec(t, rig.Database, "its snapshot", `
			insert into architecture_snapshots (id, project_key, commit, files) values ($2, $1, 'c1', '{}')`, project, index+1)
		apitest.SeedExec(t, rig.Database, "its components", `
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			values ($1, 'delivery', 'Delivery', '', $2, $2), ($1, 'storage', 'Storage', '', $2, $2)`, project, index+1)
		apitest.SeedExec(t, rig.Database, "their dependency", `
			insert into component_depends (project_key, from_id, to_id) values ($1, 'delivery', 'storage')`, project)
	}

	type placed struct {
		parent, source string
		priority       int
	}
	issues := map[string]map[string]placed{first: {}, second: {}}
	issue := func(project, title, parent, source string, priority int, fields map[string]any) string {
		sent := map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"delivery"}}}
		maps.Copy(sent, fields)
		if parent != "" {
			sent["parent"] = parent
		}
		key := rig.Issue(t, project, title, sent)
		issues[project][key] = placed{parent, source, priority}
		return key
	}
	urgent := issue(second, "An urgent parent", "", "", 1, map[string]any{"priority": 1})
	issue(first, "Below the urgent parent", urgent, urgent, 1, nil)
	high := issue(second, "A high grandparent", "", "", 2, map[string]any{"priority": 2})
	between := issue(second, "Between, with no priority", high, high, 2, nil)
	issue(first, "Below the high grandparent", between, high, 2, nil)
	issue(first, "With its own priority below the high grandparent", between, "", 1, map[string]any{"priority": 1})
	plain := issue(first, "A parent in the first project", "", "", 3, map[string]any{"priority": 3})
	across := issue(second, "Below the first project", plain, plain, 3, nil)
	issue(first, "Below the first project through the second", across, plain, 3, nil)
	linked := issue(first, "With a link", "", "", 3, map[string]any{"priority": 3})
	apitest.RequireTaken(t, "link "+linked, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+linked, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/7", "kind": "github_pr"}},
	}), http.StatusOK)
	if private {
		rig.MakePrivate(t)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, second)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	versions := []string{"v1", "v2"}
	path := func(version, project string) string {
		return "/api/" + version + "/projects/" + project + "/architecture"
	}
	type caller struct {
		name string
		send func(handler http.Handler, path string) *httptest.ResponseRecorder
		sees []string
	}
	person := func(name, login string, sees ...string) caller {
		return caller{name, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		}, sees}
	}
	member := person("a member", apitest.BrokerTestPerson, first, second)
	elsewhere := person("a full member who isn't on the second project's list", outsider, first, second)
	if private {
		elsewhere.sees = []string{first}
	}
	full := []caller{member, elsewhere, {ownDaemon + ", whose person isn't on its list", func(handler http.Handler, path string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, rig.Caller.Presenting(t, http.MethodGet, path, ownDaemon, nil))
		return answer
	}, []string{first, second}}}
	limited := []caller{
		person("a limited member of the second project", listed, second),
		person("a limited member of the first project", unlisted, first),
	}

	onOwner := rig.Deps
	onOwner.Requests = nil
	var names []string
	ungated := http.NewServeMux()
	for _, version := range versions {
		names = append(names, http.MethodGet+" "+path(version, "{key}"))
	}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if name := route.Method + " " + route.Pattern; slices.Contains(names, name) {
			ungated.Handle(name, rig.HandlerWithNoGate(t, route))
		}
	}
	owners := testserver.RoutesUnderViewer(t, rig.Served, testserver.ComposedServer(onOwner), names...)

	treeOf := func(who string, answer *httptest.ResponseRecorder) treeOfWork {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		var tree treeOfWork
		if err := json.Unmarshal(answer.Body.Bytes(), &tree); err != nil {
			t.Fatalf("%s: %s: %v", who, answer.Body, err)
		}
		return tree
	}
	requireTree := func(who string, answer *httptest.ResponseRecorder, project string, sees []string) {
		t.Helper()
		shown := func(key string) string {
			if project, _, _ := strings.Cut(key, "-"); slices.Contains(sees, project) {
				return key
			}
			return ""
		}
		want := map[string]treeWork{}
		for key, at := range issues[project] {
			want[key] = treeWork{Parent: shown(at.parent), PriorityFrom: shown(at.source), ResolvedPriority: at.priority}
		}
		if got := treeOf(who, answer).work(); !maps.Equal(got, want) {
			t.Errorf("%s: the tree holds %+v, want %+v", who, got, want)
		}
		for other, keys := range issues {
			for key := range keys {
				if !slices.Contains(sees, other) && strings.Contains(answer.Body.String(), `"`+key+`"`) {
					t.Errorf("%s: the tree names %s, which the reader doesn't see: %s", who, key, answer.Body)
				}
			}
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", second)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", first)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		for _, version := range versions {
			state.RequireRole(t, "the tree in "+version, func() {
				for _, caller := range callers {
					who := "while " + state.Name + ", " + caller.name
					gone := caller.send(rig.Handler, path(version, missing))
					for _, project := range []string{first, second} {
						who := who + ", at " + path(version, project)
						answer := caller.send(rig.Handler, path(version, project))
						if slices.Contains(caller.sees, project) {
							requireTree(who, answer, project, caller.sees)
						} else if got := strings.ReplaceAll(answer.Body.String(), project, missing); answer.Code != http.StatusNotFound || answer.Code != gone.Code || got != gone.Body.String() {
							t.Errorf("%s: %d %s, want what a project that doesn't exist answers, %d %s", who, answer.Code, answer.Body, gone.Code, gone.Body)
						}
						if owner := caller.send(owners, path(version, project)); answer.Code != owner.Code || answer.Body.String() != owner.Body.String() {
							t.Errorf("%s: %d %s, and on the owner's pool %d %s, want one answer", who, answer.Code, answer.Body, owner.Code, owner.Body)
						}
					}
				}
			})

			if !private {
				continue
			}
			answer := elsewhere.send(ungated, path(version, second))
			if state.Policies {
				refusal := map[string]string{"v1": apicode.SourceNotFound.Name(), "v2": apicode.ProjectNotFound.Name()}[version]
				apitest.RequireRefused(t, answer, http.StatusNotFound, refusal)
			} else {
				treeOf("without the server's own check, while "+state.Name, answer)
			}
		}
	})

	inComponents := func(count func(treeComponentOfWork) int) func(treeOfWork) int {
		return func(tree treeOfWork) (held int) {
			for _, component := range tree.Components {
				held += count(component)
			}
			return held
		}
	}
	for _, hidden := range []struct {
		table, rows string
		held        func(treeOfWork) int
	}{
		{"issue_external_links", `issue_key = '` + linked + `'`, inComponents(func(component treeComponentOfWork) (links int) {
			for _, issue := range component.Issues {
				links += len(issue.ExternalLinks)
			}
			return links
		})},
		{"component_depends", `project_key = '` + first + `'`, inComponents(func(component treeComponentOfWork) int { return len(component.DependsOn) })},
		{"issue_component_members", `project_key = '` + first + `'`, func(tree treeOfWork) int { return len(tree.work()) }},
		{"components", `project_key = '` + first + `'`, func(tree treeOfWork) int { return len(tree.Components) }},
		{"issues", `project_key = '` + first + `'`, func(tree treeOfWork) int { return tree.Totals.IssuesTotal }},
	} {
		before := hidden.held(treeOf("before "+hidden.table+" is hidden", member.send(rig.Handler, path("v2", first))))
		storetest.HideFromRequests(t, rig.Database, hidden.table, hidden.rows)
		if after := hidden.held(treeOf("with "+hidden.table+" hidden", member.send(rig.Handler, path("v2", first)))); before == 0 || after != 0 {
			t.Errorf("with the rows of %s hidden from the role of requests, the tree holds %d of what it held %d of before, want none of some", hidden.table, after, before)
		}
	}
	storetest.HideFromRequests(t, rig.Database, "architecture_sources", `project_key = '`+first+`'`)
	apitest.RequireRefused(t, member.send(rig.Handler, path("v2", first)), http.StatusNotFound, apicode.SourceNotFound.Name())
}
