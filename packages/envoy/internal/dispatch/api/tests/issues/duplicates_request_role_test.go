//go:build testhooks

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var nearCopyClosedTables = []string{"search_items", "search_items_queue", "search_word_counts", "search_word_projects"}

var nearCopyCreateRoutes = []string{"POST /api/v1/issues", "POST /api/v2/issues"}

func closeNearCopyTablesToRequests(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range nearCopyClosedTables {
		for _, statement := range []string{
			`alter table public.` + table + ` enable row level security`,
			`create policy closed_in_a_test on public.` + table + ` to ` + store.RequestRole + ` using (false) with check (false)`,
			`revoke all on public.` + table + ` from ` + store.RequestRole,
		} {
			apitest.SeedExec(t, database, "close "+table+" to requests", statement)
		}
	}
}

func nearCopyAnswer(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	note := ""
	if response.Code == http.StatusCreated {
		note = testserver.CreatedSuggestions(t, response).NearCopyCheck
	}
	return fmt.Sprintf("status=%d near_copy_check=%q body=%s", response.Code, note, response.Body.String())
}

func nearCopyKeys(candidates []model.DuplicateCandidate) []string {
	keys := make([]string, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.Key
	}
	slices.Sort(keys)
	return keys
}

// TestEveryRouteThatRunsTheNearCopyCheckDeclaresItsRule: each route that creates an issue, and so runs the near-copy
// check, declares the rule that the check reads its candidates under, and no other route does.
func TestEveryRouteThatRunsTheNearCopyCheckDeclaresItsRule(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, route := range apptest.Table(false) {
		if slices.Contains(route.OwnerRules, store.OwnerReadsNearCopies) {
			declared = append(declared, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(declared)
	declared = slices.Compact(declared)
	if !slices.Equal(declared, nearCopyCreateRoutes) {
		t.Errorf("the routes that declare %q are %v, want the routes that run the near-copy check, %v",
			store.OwnerReadsNearCopies, declared, nearCopyCreateRoutes)
	}
}

// TestTheNearCopyCheckReadsTheClosedSearchTablesOnTheRequestRole: with search_items, search_items_queue,
// search_word_counts and search_word_projects closed to requests (row security on, a policy that is false for the
// role of requests, and its rights taken back), each route that creates an issue, mounted on the request role,
// still runs the near-copy check. alice's copy is refused 409 naming both of her near copies, the one that she keeps
// to herself among them, which shows that the check finds it. bob's copy is refused naming only the one that he
// reads. bob's read of the near copies on the request role under the rules of each create route names that one, and
// once alice keeps it to herself too, the read is made and names none. The control is the same read under those
// rules with the rule of the terms step alone: it stops at the score step, and the check answers that it was not made.
func TestTheNearCopyCheckReadsTheClosedSearchTablesOnTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	options := testserver.NearCopyVerdictOptions(t)
	options.SearchItemsWorkerRuns = true
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	const project = "NEAR"
	apitest.CreateDuplicateTestProject(t, handler, project)
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	body := apitest.DuplicateCopyBody(project)
	shown := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
	forced := maps.Clone(body)
	forced["force"] = true
	kept := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, forced))
	apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, kept.Key)
	apitest.DrainSearchItems(t, ctx, database)

	requests := testserver.RoutesOnRequests(t, database, served, nearCopyCreateRoutes...)
	requestStore := storetest.Request(t, database)
	onRequestsDeps := served.Deps
	onRequestsDeps.Store, onRequestsDeps.Requests = requestStore, requestStore
	onRequests := testserver.DirectServer(onRequestsDeps)
	closeNearCopyTablesToRequests(t, database)
	unjudged, _ := storetest.WithOwnRequestStatements(store.WithViewer(ctx, store.Viewer{Person: "bob", Open: true}))
	for _, table := range nearCopyClosedTables {
		closed := pgx.BeginFunc(unjudged, requestStore.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(unjudged, `select from public.`+table+` limit 1`)
			return err
		})
		if !store.ReadSQLState(closed).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("control: a request's own read of %s answered %v, want it refused", table, closed)
		}
	}

	for _, route := range nearCopyCreateRoutes {
		path := strings.TrimPrefix(route, http.MethodPost+" ")
		for _, row := range []struct {
			login string
			want  []string
		}{
			{"alice", []string{shown.Key, kept.Key}},
			{"bob", []string{shown.Key}},
		} {
			slices.Sort(row.want)
			response := apitest.DispatchRequest(t, requests, http.MethodPost, path, body, row.login)
			if response.Code != http.StatusConflict {
				t.Fatalf("%s's copy at %s on the request role with the search tables closed: %s, want 409 naming %v",
					row.login, route, nearCopyAnswer(t, response), row.want)
			}
			if got := nearCopyKeys(apitest.RequireDuplicateRefusal(t, response).Candidates); !slices.Equal(got, row.want) {
				t.Errorf("%s's copy at %s on the request role is refused naming %v, want %v", row.login, route, got, row.want)
			}
		}
	}

	bob := model.BrowserActor("bob")
	viewer, err := access.Resolve(ctx, database.Pool, bob)
	if err != nil {
		t.Fatalf("resolve what bob reads: %v", err)
	}
	gateCtx := store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), core.StoreViewerOf(viewer))
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(served) {
		routes[route.Method+" "+route.Pattern] = route
	}
	gate := func(route core.ApiRoute) string {
		answer := graphkit.ServerDuplicateGateForTest(onRequests.Server, requestkit.RouteOwnerRulesForTest(route)(gateCtx),
			bob, project, body["title"].(string), body["spec"].(string), nil)
		return fmt.Sprintf("not_made=%q stage=%q candidates=%v", answer.NotMade, answer.ReadStage,
			nearCopyKeys(graphkit.DuplicateGateResultRefusalsForTest(answer)))
	}
	reads := func(when string, named []string) {
		t.Helper()
		for _, name := range nearCopyCreateRoutes {
			route, ok := routes[name]
			if !ok {
				t.Fatalf("the route table holds no %s", name)
			}
			if got, want := gate(route), fmt.Sprintf("not_made=%q stage=%q candidates=%v", "", graphkit.NearCopyStageScore, named); got != want {
				t.Errorf("%s, bob's read of the near copies on the request role under the rules of %s answers %s, want %s", when, name, got, want)
			}
			route.OwnerRules = []store.OwnerRule{store.OwnerWeighsRelatedTerms}
			if got, want := gate(route), fmt.Sprintf("not_made=%q stage=%q candidates=[]", graphkit.NearCopyNotMadeFailed, graphkit.NearCopyStageScore); got != want {
				t.Errorf("control, %s: bob's read of the near copies on the request role under the rules of %s with the rule of its terms step alone answers %s, want %s",
					when, name, got, want)
			}
		}
	}
	reads("while bob reads "+shown.Key, []string{shown.Key})
	apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, shown.Key)
	reads("once alice keeps both near copies to herself", []string{})
}
