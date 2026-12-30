//go:build testhooks

package issues_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueInheritanceKeepsValuesAndProjectBoundaries(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": "boundary-goal", "title": "Boundary goal", "description": "Inherited work."}, apitest.BrokerTestPerson)
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, "example/default")
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden boundary ancestor", map[string]any{
		"priority": 1, "repo": "example/hidden", "advances": []string{"boundary-goal"},
		"components": map[string]any{"mode": "none", "reason": "Hidden component reason"},
	})
	cross := rig.Issue(t, apitest.BrokerTestProject, "Cross-project inheritance", map[string]any{"parent": hidden, "advances": []string{"boundary-goal"}})
	local := rig.Issue(t, apitest.BrokerTestProject, "Same-project ancestor", map[string]any{
		"priority": 2, "repo": "example/local-before", "components": map[string]any{"mode": "none", "reason": "Local component reason before"},
	})
	child := rig.Issue(t, apitest.BrokerTestProject, "Same-project inheritance", map[string]any{"parent": local})
	top := rig.Issue(t, apitest.BrokerTestProject, "Ancestor past another project", map[string]any{
		"priority": 1, "repo": "example/top", "components": map[string]any{"mode": "none", "reason": "Top component reason"},
	})
	between := rig.Issue(t, apitest.PrivateTestProject, "Hidden link between", map[string]any{"parent": top})
	below := rig.Issue(t, apitest.BrokerTestProject, "Inheritance past another project", map[string]any{"parent": between})
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.RequireTaken(t, "change the priority past another project", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+top,
		map[string]any{"priority": 2}), http.StatusOK)
	apitest.RequireTaken(t, "change local inherited values", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+local, map[string]any{
		"priority": 3, "repo": "example/local-after", "components": map[string]any{"mode": "none", "reason": "Local component reason after"},
	}), http.StatusOK)
	apitest.RequireTaken(t, "change hidden inherited priority", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden,
		map[string]any{"priority": 3}), http.StatusOK)
	rig.MakePrivate(t)

	for _, historical := range []bool{false, true} {
		for _, authorized := range []bool{false, true} {
			read := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				if historical {
					path = testserver.WithAsOf(t, path, cut)
				}
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.AsPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
				}
				apitest.RequireTaken(t, "read inherited boundary values", response, http.StatusOK)
				if !authorized {
					for _, value := range []string{hidden, "Hidden boundary ancestor", "example/hidden", "Hidden component reason", between, "Hidden link between"} {
						if strings.Contains(response.Body.String(), value) {
							t.Errorf("hidden inheritance exposed %q: %s", value, response.Body)
						}
					}
				}
				return response
			}
			check := func(issue model.Issue) {
				t.Helper()
				key := issue.Key
				if key == below {
					wantPriority := 2
					if historical {
						wantPriority = 1
					}
					if issue.ResolvedPriority == nil || *issue.ResolvedPriority != wantPriority || issue.PriorityFrom == nil || *issue.PriorityFrom != top {
						t.Errorf("history=%t authorized=%t: %s below %s lacks P%d of %s: %+v", historical, authorized, below, between, wantPriority, top, issue)
					}
					if issue.ResolvedRepo == nil || *issue.ResolvedRepo != "example/default" || issue.Components.Mode != "inherit" ||
						issue.Components.InheritedFrom != nil || issue.Components.Reason != nil || len(issue.Components.IDs) != 0 {
						t.Errorf("history=%t authorized=%t: %s takes a repository or components from past %s: %+v", historical, authorized, below, between, issue)
					}
					if authorized && (issue.Parent == nil || *issue.Parent != between) || !authorized && issue.Parent != nil {
						t.Errorf("history=%t authorized=%t: the parent of %s is %v", historical, authorized, below, issue.Parent)
					}
					return
				}
				wantPriority, wantRepo, wantReason := 3, "example/local-after", "Local component reason after"
				if historical {
					wantPriority, wantRepo, wantReason = 2, "example/local-before", "Local component reason before"
				}
				wantSource := local
				if key == cross {
					wantPriority, wantRepo, wantSource = 3, "example/default", hidden
					if historical {
						wantPriority = 1
					}
					if issue.Components.Mode != "inherit" || issue.Components.InheritedFrom != nil || issue.Components.Reason != nil || len(issue.Components.IDs) != 0 {
						t.Errorf("cross-project components changed: %+v", issue.Components)
					}
					if !slices.Equal(issue.Advances, []model.IssueAdvance{{ID: "boundary-goal", Inherited: false}}) {
						t.Errorf("cross-project advances changed: %+v", issue.Advances)
					}
				} else if issue.Components.Mode != "none" || issue.Components.Reason == nil || *issue.Components.Reason != wantReason ||
					issue.Components.InheritedFrom == nil || *issue.Components.InheritedFrom != local {
					t.Errorf("same-project components changed: %+v", issue.Components)
				}
				if issue.ResolvedPriority == nil || *issue.ResolvedPriority != wantPriority || issue.ResolvedRepo == nil || *issue.ResolvedRepo != wantRepo {
					t.Errorf("history=%t authorized=%t issue=%s priority/repo=%+v", historical, authorized, key, issue)
				}
				if key == cross && !authorized {
					if issue.PriorityFrom != nil || issue.Parent != nil {
						t.Errorf("hidden source remains: %+v", issue)
					}
				} else if issue.PriorityFrom == nil || *issue.PriorityFrom != wantSource || issue.Parent == nil || *issue.Parent != wantSource {
					t.Errorf("visible source missing: %+v", issue)
				}
			}
			for _, version := range []string{"v1", "v2"} {
				if historical && version == "v2" {
					continue
				}
				for _, key := range []string{cross, child, below} {
					check(apitest.DecodeBody[model.Issue](t, read("/api/"+version+"/issues/"+key)))
				}
				response := read("/api/" + version + "/issues?project=" + apitest.BrokerTestProject + "&limit=20")
				var rows []displaymodel.IssueSummary
				var total int
				if version == "v1" {
					answer := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
					rows, total = answer.Issues, answer.Total
				} else {
					answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
					rows, total = answer.Items, answer.Total
				}
				var checked []string
				for _, row := range rows {
					if row.Key == cross || row.Key == child || row.Key == below {
						check(model.Issue{Key: row.Key, Parent: row.Parent, PriorityFrom: row.PriorityFrom, ResolvedPriority: row.ResolvedPriority,
							ResolvedRepo: row.ResolvedRepo, Components: row.Components, Advances: row.Advances})
						checked = append(checked, row.Key)
					}
				}
				if total != 5 || len(rows) != 5 || len(checked) != 3 {
					t.Errorf("list omitted inherited rows or totals: %s", response.Body)
				}
			}
			for _, path := range []string{
				"/api/v1/issues?project=" + apitest.BrokerTestProject + "&advances=boundary-goal&own=true&limit=20",
				"/api/v2/issues?project=" + apitest.BrokerTestProject + "&advances=boundary-goal&own=true&limit=20",
			} {
				if historical && strings.HasPrefix(path, "/api/v2/") {
					continue
				}
				response := read(path)
				var count, total int
				if strings.HasPrefix(path, "/api/v1/") {
					answer := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
					count, total = len(answer.Issues), answer.Total
				} else {
					answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
					count, total = len(answer.Items), answer.Total
				}
				want := 0
				if !authorized && strings.HasPrefix(path, "/api/v2/") {
					want = 1
				}
				if count != want || total != want {
					t.Errorf("%s lists %d origins of %d, want %d: %s", path, count, total, want, response.Body)
				}
			}
		}
	}
}

func TestIssueInheritanceReadRequiresDeclaredOwnerRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "reader@example.com", Open: true})
	undeclared := store.WithOwnerRules(viewer, "GET /no-inheritance-authority", nil)
	declared := store.WithOwnerRules(viewer, "GET /inherited-values", []store.OwnerRule{store.OwnerReadsIssueInheritance})
	const inherited, ordinary = `select issue_key from dispatch_issue_inherited_values(array['NONE-1'], null)`, `select key from issues where key = 'NONE-1'`
	run := func(ctx context.Context, statement, how string) error {
		var found string
		switch how {
		case "alone":
			return request.Pool.QueryRow(ctx, statement).Scan(&found)
		case "by Exec":
			_, err := request.Pool.Exec(ctx, statement)
			return err
		case "in a batch":
			batch := &pgx.Batch{}
			batch.Queue(statement)
			return request.Pool.SendBatch(ctx, batch).Close()
		}
		return pgx.BeginFunc(ctx, request.Pool, func(tx pgx.Tx) error { return tx.QueryRow(ctx, statement).Scan(&found) })
	}
	for _, how := range []string{"alone", "by Exec", "in a batch", "in a transaction"} {
		if err := run(undeclared, inherited, how); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("an undeclared inheritance read sent %s returned %v", how, err)
		}
		for what, err := range map[string]error{"a declared inheritance read": run(declared, inherited, how), "an ordinary read": run(undeclared, ordinary, how)} {
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s sent %s returned %v", what, how, err)
			}
		}
	}
}
