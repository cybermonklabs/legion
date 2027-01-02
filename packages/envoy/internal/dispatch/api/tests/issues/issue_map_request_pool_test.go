//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheIssueMapAnswersTheSameInEachStateOfRowSecurity reads the maps of two issues, each with children in both of two
// projects, beside a request pool: with row security off, with it off and a member limited, and with it on. A card keeps the
// priority that it has from above a parent its reader doesn't see, and the map names neither that parent, nor what stands
// below it, nor an issue that the reader doesn't see and a card or its plan waits on. Each answer is the one that the same
// route gives on the pool of the tables' owner, and the database role shows that the route's own statements ran as a request.
// At the end, rows are hidden from the role of requests one table after the other, and each leaves the map: the route reads
// every one of those tables in that role.
func TestTheIssueMapAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	for name, private := range map[string]bool{"while a project is private": true, "while every project is public": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testTheIssueMapInEachStateOfRowSecurity(t, private)
		})
	}
}

func mapCardLine(key string, priority int, source string) string {
	return fmt.Sprintf("card %s P%d from %q", key, priority, source)
}

func mapArrowLine(from, to, kind string) string { return fmt.Sprintf("arrow %s>%s %q", from, to, kind) }

func mapOutsideLine(key string, waiting, planning []string) string {
	waiting, planning = slices.Sorted(slices.Values(waiting)), slices.Sorted(slices.Values(planning))
	return fmt.Sprintf("outside %s waited on by %q, needed by the plans of %q", key, waiting, planning)
}

func mapLines(answer nodes.IssueMapResponseForTest) []string {
	var lines []string
	for key, card := range issueMapCards(answer) {
		priority, source := -1, ""
		if card.ResolvedPriority != nil {
			priority = *card.ResolvedPriority
		}
		if card.PriorityFrom != nil {
			source = *card.PriorityFrom
		}
		lines = append(lines, mapCardLine(key, priority, source))
	}
	for _, arrow := range answer.Arrows {
		lines = append(lines, mapArrowLine(arrow.From, arrow.To, arrow.Kind))
	}
	for _, outside := range answer.Outside {
		lines = append(lines, mapOutsideLine(outside.Key, outside.WaitedOnBy, outside.PlanNeededBy))
	}
	return slices.Sorted(slices.Values(lines))
}

func testTheIssueMapInEachStateOfRowSecurity(t *testing.T, private bool) {
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon                  = "the second project's own daemon"
		first, second, missing     = apitest.BrokerTestProject, apitest.PrivateTestProject, "NOSUCH-1"
		planNeeds                  = "plan_needs"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	var keys []string
	issue := func(project, title, parent string, fields map[string]any) string {
		sent := map[string]any{}
		for name, value := range fields {
			sent[name] = value
		}
		if parent != "" {
			sent["parent"] = parent
		}
		key := rig.Issue(t, project, title, sent)
		keys = append(keys, key)
		return key
	}
	urgent := issue(second, "An urgent issue", "", map[string]any{"priority": 1})
	root := issue(first, "Below the urgent issue", urgent, nil)
	lane := issue(first, "A child with children", root, nil)
	waits := issue(first, "A grandchild that waits", lane, nil)
	planned := issue(first, "A grandchild whose plan waits", lane, map[string]any{"priority": 3})
	alone := issue(first, "A child alone", root, map[string]any{"priority": 3})
	between := issue(second, "A child in the second project", root, map[string]any{"priority": 2})
	below := issue(first, "Below the child in the second project", between, nil)
	apart := issue(second, "Another child of the urgent issue", urgent, nil)
	beyond := issue(second, "Outside, in the second project", "", nil)
	plain := issue(first, "Outside, in the first project", "", nil)
	for _, link := range [][2]string{{waits, alone}, {waits, beyond}, {planned, plain}, {apart, beyond}} {
		apitest.SeedExec(t, rig.Database, "a blocker", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, link[0], link[1])
	}
	plan := func(waiter string, needed ...string) string {
		id := uuid.NewString()
		needs := make([]map[string]string, 0, len(needed))
		for _, key := range needed {
			needs = append(needs, map[string]string{"issue": key, "reference": "dispatch://" + key})
		}
		apitest.SeedExec(t, rig.Database, "a plan", `
			insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ($1, $2, $1, $3, $4, $5, now(), '{}', $6)`, workflowstore.KindPlan, id, workflowstore.VisibilityProject, workflowstore.StateLive,
			map[string]any{"issue": waiter, "tasks": []map[string]any{{"id": "work", "qualified_needs": needs}}}, workflowstore.NoEvent)
		apitest.SeedExec(t, rig.Database, "the issue of a plan", `
			insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, $3, $4, $5, now(), '{}', $6)`, workflowstore.KindPlan, id, workflowstore.RelationPartOf, workflowstore.KindIssue, waiter, workflowstore.NoEvent)
		return id
	}
	plannedPlan, belowPlan := plan(planned, alone, beyond), plan(below, alone)

	if private {
		rig.MakePrivate(t)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, second)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	both, firstAlone, secondAlone := []string{first, second}, []string{first}, []string{second}
	maps := []struct {
		project, key string
		want         map[string][]string
	}{
		{first, root, map[string][]string{
			strings.Join(both, " "): {
				mapCardLine(lane, 1, urgent), mapCardLine(waits, 1, urgent), mapCardLine(planned, 3, ""), mapCardLine(alone, 3, ""),
				mapCardLine(between, 2, ""), mapCardLine(below, 2, between),
				mapArrowLine(alone, waits, ""), mapArrowLine(alone, planned, planNeeds), mapArrowLine(alone, below, planNeeds),
				mapOutsideLine(beyond, []string{waits}, []string{planned}), mapOutsideLine(plain, []string{planned}, nil),
			},
			strings.Join(firstAlone, " "): {
				mapCardLine(lane, 1, ""), mapCardLine(waits, 1, ""), mapCardLine(planned, 3, ""), mapCardLine(alone, 3, ""),
				mapArrowLine(alone, waits, ""), mapArrowLine(alone, planned, planNeeds), mapOutsideLine(plain, []string{planned}, nil),
			},
		}},
		{second, urgent, map[string][]string{
			strings.Join(both, " "): {
				mapCardLine(root, 1, urgent), mapCardLine(apart, 1, urgent), mapCardLine(lane, 1, urgent), mapCardLine(alone, 3, ""), mapCardLine(between, 2, ""),
				mapArrowLine(alone, lane, ""), mapArrowLine(alone, lane, planNeeds), mapArrowLine(alone, between, planNeeds),
				mapOutsideLine(beyond, []string{apart, lane}, []string{lane}), mapOutsideLine(plain, []string{lane}, nil),
			},
			strings.Join(secondAlone, " "): {mapCardLine(apart, 1, urgent), mapOutsideLine(beyond, []string{apart}, nil)},
		}},
	}

	versions := []string{"v1", "v2"}
	path := func(version, key string) string { return "/api/" + version + "/issues/" + key + "/map" }
	type caller struct {
		name string
		send func(handler http.Handler, path string) *httptest.ResponseRecorder
		sees []string
	}
	person := func(name, login string, sees []string) caller {
		return caller{name, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		}, sees}
	}
	member := person("a member", apitest.BrokerTestPerson, both)
	elsewhere := person("a full member who isn't on the second project's list", outsider, both)
	if private {
		elsewhere.sees = firstAlone
	}
	full := []caller{member, elsewhere, {ownDaemon + ", whose person isn't on its list", func(handler http.Handler, path string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, rig.Caller.Presenting(t, http.MethodGet, path, ownDaemon, nil))
		return answer
	}, both}}
	limited := []caller{
		person("a limited member of the second project", listed, secondAlone),
		person("a limited member of the first project", unlisted, firstAlone),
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
	direct := testserver.DirectServer(onOwner)
	*api.ServerIssueMapWalkLimitForTest(direct) = *api.ServerIssueMapWalkLimitForTest(rig.Served)
	owners := testserver.RoutesUnderViewer(t, rig.Served, direct, names...)

	linesOf := func(who string, answer *httptest.ResponseRecorder) []string {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		return mapLines(apitest.DecodeBody[nodes.IssueMapResponseForTest](t, answer))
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
			state.RequireRole(t, "the map in "+version, func() {
				for _, caller := range callers {
					gone := caller.send(rig.Handler, path(version, missing))
					for _, drawn := range maps {
						who := "while " + state.Name + ", " + caller.name + ", at " + path(version, drawn.key)
						answer := caller.send(rig.Handler, path(version, drawn.key))
						if slices.Contains(caller.sees, drawn.project) {
							want := slices.Sorted(slices.Values(drawn.want[strings.Join(caller.sees, " ")]))
							if got := linesOf(who, answer); !slices.Equal(got, want) {
								t.Errorf("%s: the map holds\n%s\nwant\n%s", who, strings.Join(got, "\n"), strings.Join(want, "\n"))
							}
							for _, key := range keys {
								if project, _, _ := strings.Cut(key, "-"); !slices.Contains(caller.sees, project) && strings.Contains(answer.Body.String(), `"`+key+`"`) {
									t.Errorf("%s: the map names %s, which the reader doesn't see: %s", who, key, answer.Body)
								}
							}
						} else if got := strings.ReplaceAll(answer.Body.String(), drawn.key, missing); answer.Code != http.StatusNotFound || answer.Code != gone.Code || got != gone.Body.String() {
							t.Errorf("%s: %d %s, want what an issue that doesn't exist answers, %d %s", who, answer.Code, answer.Body, gone.Code, gone.Body)
						}
						if owner := caller.send(owners, path(version, drawn.key)); answer.Code != owner.Code || answer.Body.String() != owner.Body.String() {
							t.Errorf("%s: %d %s, and on the owner's pool %d %s, want one answer", who, answer.Code, answer.Body, owner.Code, owner.Body)
						}
					}
				}
			})

			if !private {
				continue
			}
			answer := elsewhere.send(ungated, path(version, urgent))
			if state.Policies {
				apitest.RequireRefused(t, answer, http.StatusNotFound, apicode.IssueNotFound.Name())
			} else {
				linesOf("without the server's own check, while "+state.Name, answer)
			}
		}
	})

	for _, hidden := range []struct{ table, rows, line string }{
		{"workflow_nodes", `id = '` + belowPlan + `'`, mapArrowLine(alone, below, planNeeds)},
		{"workflow_tuples", `from_id = '` + plannedPlan + `'`, mapArrowLine(alone, planned, planNeeds)},
		{"issue_links", `issue_key = '` + waits + `'`, mapArrowLine(alone, waits, "")},
		{"issues", `key = '` + alone + `'`, mapCardLine(alone, 3, "")},
	} {
		before := linesOf("before "+hidden.table+" is hidden", member.send(rig.Handler, path("v2", root)))
		storetest.HideFromRequests(t, rig.Database, hidden.table, hidden.rows)
		after := linesOf("with "+hidden.table+" hidden", member.send(rig.Handler, path("v2", root)))
		if !slices.Contains(before, hidden.line) || slices.Contains(after, hidden.line) {
			t.Errorf("with a row of %s hidden from the role of requests, the map holds\n%s\nand before\n%s\nwant %s before and not after",
				hidden.table, strings.Join(after, "\n"), strings.Join(before, "\n"), hidden.line)
		}
	}
}

// TestTheMapsWalkKeepsTheParentIndexInTheRoleOfRequests plans the walk of a map in the role of requests with row security on,
// for a member who sees every project and for a limited one, whose walk has the access clause too. The row policy is one more
// condition on each issue, and the walk still finds the children of an issue through the index on its parent.
func TestTheMapsWalkKeepsTheParentIndexInTheRoleOfRequests(t *testing.T) {
	t.Parallel()
	const root, children, person = "R", 3, "bob"
	f := seedIssueMap(t)
	requests := storetest.Request(t, f.Database).Pool
	project, _, _ := strings.Cut(f.Keys[root], "-")
	sees := []string{project}
	const everyIssue = 10001
	for name, walk := range map[string]struct {
		viewer    store.Viewer
		statement string
		arguments []any
	}{
		"a member who sees every project": {store.Viewer{Person: person, Sees: sees, Open: true}, nodes.IssueMapWalkStatementForTest, nil},
		"a limited member": {store.Viewer{Person: person, Sees: sees}, nodes.IssueMapWalkStatementLimitedForTest,
			[]any{string(access.VisibilityArgument(model.Viewer{Person: person, Sees: sees}))}},
	} {
		ctx := store.WithViewer(t.Context(), walk.viewer)
		var role string
		if err := requests.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
			t.Fatalf("%s: the walk runs as %q: %v, want %s", name, role, err, store.RequestRole)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, requests, walk.statement, issueMapWalkPlanSettings,
			append([]any{f.Keys[root], everyIssue}, walk.arguments...)...)
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "issues"); len(unkeyed) > 0 {
			t.Errorf("%s: the walk reads issues without an index condition: %v\n%s", name, unkeyed, plan)
		}
		if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool { return scan.Index == "issues_parent_key" }) {
			t.Errorf("%s: the walk never reads issues_parent_key:\n%s", name, plan)
		}
		if found := explaintest.Nodes(t, plan)[0].Rows; found <= children {
			t.Errorf("%s: the walk finds %v issues, want the children of %s and what is below them", name, found, root)
		}
	}
}
