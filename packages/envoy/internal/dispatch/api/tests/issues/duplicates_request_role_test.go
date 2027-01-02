//go:build testhooks

package issues_test

import (
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/app"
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

func nearCopyCreatesOnRequests(served *api.ServerForTest, instead func(route string) http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(nearCopyCreateRoutes, name) {
			continue
		}
		route.OnRequestPool = true
		if instead != nil {
			route = testserver.RunningInstead(route, instead(name))
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
	}
	return mux
}

func nearCopyReadsOnRequests(t *testing.T, served *api.ServerForTest, login string, body map[string]any) map[string]string {
	t.Helper()
	project, _ := body["project"].(string)
	title, _ := body["title"].(string)
	spec, _ := body["spec"].(string)
	reads := nearCopyCreatesOnRequests(served, func(route string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var roles storetest.RequestRoles
			answer := graphkit.ServerDuplicateGateForTest(served.Server, roles.Watch(r.Context(), route), model.BrowserActor(login), project, title, spec, nil)
			roles.Require(t, login+"'s read of the near copies under "+route, store.RequestRole)
			nudge := ""
			if candidate := graphkit.DuplicateGateResultNudgeForTest(answer); candidate != nil {
				nudge = candidate.Key
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(fmt.Sprintf("not_made=%q stage=%q refusals=%v nudge=%q", answer.NotMade, answer.ReadStage,
				nearCopyKeys(graphkit.DuplicateGateResultRefusalsForTest(answer)), nudge)); err != nil {
				t.Errorf("answer %s's read of the near copies under %s: %v", login, route, err)
			}
		}
	})
	answers := map[string]string{}
	for _, route := range nearCopyCreateRoutes {
		response := apitest.DispatchRequest(t, reads, http.MethodPost, strings.TrimPrefix(route, http.MethodPost+" "), body, login)
		apitest.RequireTaken(t, login+"'s read of the near copies under "+route, response, http.StatusOK)
		answers[route] = apitest.DecodeBody[string](t, response)
	}
	return answers
}

func nearCopyReadMade(refusals []string, nudge string) string {
	slices.Sort(refusals)
	return fmt.Sprintf("not_made=%q stage=%q refusals=%v nudge=%q", "", graphkit.NearCopyStageScore, refusals, nudge)
}

func requireNearCopyReads(t *testing.T, served *api.ServerForTest, when, login string, body map[string]any, want string) {
	t.Helper()
	for route, got := range nearCopyReadsOnRequests(t, served, login, body) {
		if got != want {
			t.Errorf("%s, %s's read of the near copies on the request pool under %s answers %s, want %s", when, login, route, got, want)
		}
	}
}

func requireRequestsCannotRead(t *testing.T, served *api.ServerForTest, tables []string) {
	t.Helper()
	unjudged, _ := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Open: true}))
	for _, table := range tables {
		closed := pgx.BeginFunc(unjudged, served.Deps.Requests.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(unjudged, `select from public.`+table+` limit 1`)
			return err
		})
		if !store.ReadSQLState(closed).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("control: a request's own read of %s answered %v, want it refused", table, closed)
		}
	}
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
// role of requests, and its rights taken back), each route that creates an issue, moved to the request pool
// (OnRequestPool), still runs the near-copy check there. alice's copy is refused 409 naming both of her near copies, the
// one that she keeps to herself among them, which shows that the check finds it. bob's copy is refused naming only the
// one that he reads. bob's read of the near copies under each create route runs on the request pool and names that one
// for a long text, and a short title without a spec finds its equal title; once alice keeps the long one to herself
// too, the read is made and names none. The control is that read with the rule of the terms step alone, which the
// candidates' owner step refuses as undeclared.
func TestTheNearCopyCheckReadsTheClosedSearchTablesOnTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var roles storetest.RequestRoles
	options := testserver.NearCopyVerdictOptions(t)
	options.SearchItemsWorkerRuns = true
	options.Register = testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, app.MountForTest)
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
	short := map[string]any{"project": project, "title": "Quokka marimba"}
	brief := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, short))
	apitest.DrainSearchItems(t, ctx, database)
	closeNearCopyTablesToRequests(t, database)
	requireRequestsCannotRead(t, served, nearCopyClosedTables)

	creates := nearCopyCreatesOnRequests(served, nil)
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
			response := apitest.DispatchRequest(t, creates, http.MethodPost, path, body, row.login)
			if response.Code != http.StatusConflict {
				t.Fatalf("%s's copy at %s on the request pool with the search tables closed: %s, want 409 naming %v",
					row.login, route, nearCopyAnswer(t, response), row.want)
			}
			if got := nearCopyKeys(apitest.RequireDuplicateRefusal(t, response).Candidates); !slices.Equal(got, row.want) {
				t.Errorf("%s's copy at %s on the request pool is refused naming %v, want %v", row.login, route, got, row.want)
			}
		}
	}

	requireNearCopyReads(t, served, "with a long text while bob reads "+shown.Key, "bob", body, nearCopyReadMade([]string{shown.Key}, ""))
	requireNearCopyReads(t, served, "with a short title and no spec", "bob", short, nearCopyReadMade([]string{brief.Key}, ""))
	apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, shown.Key)
	requireNearCopyReads(t, served, "with a long text once alice keeps both near copies to herself", "bob", body, nearCopyReadMade([]string{}, ""))

	bob := model.BrowserActor("bob")
	viewer, err := access.Resolve(ctx, database.Pool, bob)
	if err != nil {
		t.Fatalf("resolve what bob reads: %v", err)
	}
	at := slices.IndexFunc(api.ServerRoutesForTest(served), func(route core.ApiRoute) bool {
		return route.Method+" "+route.Pattern == nearCopyCreateRoutes[0]
	})
	if at < 0 {
		t.Fatalf("the route table holds no %s", nearCopyCreateRoutes[0])
	}
	undeclared := api.ServerRoutesForTest(served)[at]
	undeclared.OwnerRules = []store.OwnerRule{store.OwnerWeighsRelatedTerms}
	gateCtx := requestkit.RouteOwnerRulesForTest(undeclared)(store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), core.StoreViewerOf(viewer)))
	if _, err := graphkit.ServerReadDuplicateCandidatesForTest(served.Server, gateCtx, bob, project, body["title"].(string), body["spec"].(string), nil,
		apitest.NearCopyVerdictBound(t), graphkit.DuplicateRefuseScoreForTest); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("control: bob's read of the near copies under %s with the rule of its terms step alone answered %v, want %v",
			nearCopyCreateRoutes[0], err, store.ErrOwnerRuleNotDeclared)
	}
}

// TestTheNearCopyCheckOfACutCountReadsTheClosedSearchTablesOnTheRequestRole: with the search tables closed to
// requests and the live count of the project cut at its bound, bob's read of the near copies under each create route,
// on the request pool, still refuses a copy of the same title and text by their equal words, and names a copy with a
// sentence more by the score that its own bound holds, without a refusal.
func TestTheNearCopyCheckOfACutCountReadsTheClosedSearchTablesOnTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var roles storetest.RequestRoles
	options := testserver.NearCopyVerdictOptions(t)
	options.Store = apitest.ReopenForCutCounts(t, storetest.Open(t))
	options.SearchItemsWorkerRuns = true
	options.Register = testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, app.MountForTest)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	const project = "CUT"
	apitest.CreateDuplicateTestProject(t, handler, project)
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	body := apitest.DuplicateCopyBody(project)
	original := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
	apitest.DrainSearchItems(t, ctx, database)
	if err := database.RecountSearchWordCounts(ctx, project); err != nil {
		t.Fatalf("put %s on the counts' list: %v", project, err)
	}
	closeNearCopyTablesToRequests(t, database)
	requireRequestsCannotRead(t, served, nearCopyClosedTables)
	apitest.CutListedCounts(t, database, "")

	near := maps.Clone(body)
	near["spec"] = apitest.DuplicateSpecAstrolabe + "\n\nZebras graze."
	requireNearCopyReads(t, served, "with a cut count, a copy of the same title and text", "bob", body, nearCopyReadMade([]string{original.Key}, ""))
	requireNearCopyReads(t, served, "with a cut count, a copy with a sentence more", "bob", near, nearCopyReadMade([]string{}, original.Key))
}
