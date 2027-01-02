//go:build testhooks

package search_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var meaningOwnerRoutes = append(slices.Clone(termsOwnerRoutes),
	"GET /api/v1/search", "GET /api/v1/search/results", "GET /api/v2/search-results", "POST /api/v2/going-requests")

const (
	meaningOwnerFull    = "bob"
	meaningOwnerLimited = apitest.AccessRestricted
	meaningOwnerProbe   = "quoinwhistle"
)

// TestEveryRouteThatRunsTheMeaningQueueDeclaresItsRule: each route whose handler runs a meaning search, or the related
// check that reads the meaning copies, declares the rule that the queue's statements run under, and no other route does.
func TestEveryRouteThatRunsTheMeaningQueueDeclaresItsRule(t *testing.T) {
	t.Parallel()
	declared := map[string]bool{}
	for _, route := range apptest.Table(false) {
		if slices.Contains(route.OwnerRules, store.OwnerWalksMeaningVectors) {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range meaningOwnerRoutes {
		if !declared[name] {
			t.Errorf("%s runs the meaning queue and does not declare %q", name, store.OwnerWalksMeaningVectors)
		}
		delete(declared, name)
	}
	if len(declared) > 0 {
		t.Errorf("routes that do not run the meaning queue declare %q: %v", store.OwnerWalksMeaningVectors, slices.Sorted(maps.Keys(declared)))
	}
}

type meaningOwnerWorld struct {
	f       testserver.ProjectAccessFixture
	viewers map[string]model.Viewer
}

type meaningOwnerAnswer struct {
	names    []string
	response displaymodel.SearchResponse
	projects [][]string
}

// newMeaningOwnerWorld is the world of SeedProjectAccess on a server with a request pool, where VAULT is private to alice,
// bob is a full member and carol is a restricted member of OPEN. So every request runs as the request role.
func newMeaningOwnerWorld(t *testing.T) *meaningOwnerWorld {
	t.Helper()
	f := testserver.SeedProjectAccessBesideRequests(t, true)
	testserver.SeedMember(t, f.Database, f.Served.Deps, meaningOwnerLimited, "restricted", "OPEN")
	w := &meaningOwnerWorld{f: f, viewers: map[string]model.Viewer{}}
	for _, login := range []string{meaningOwnerFull, meaningOwnerLimited} {
		viewer, err := access.Resolve(t.Context(), f.Database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s may read: %v", login, err)
		}
		w.viewers[login] = viewer
	}
	return w
}

// search runs the meaning search of a word that no item holds, so that the meaning arms alone answer, as login: on the
// tables' owner's pool, or on the request pool, where the transaction has to run as the request role. everything takes
// the server's own check out.
func (w *meaningOwnerWorld) search(t *testing.T, login string, onRequests, everything bool) meaningOwnerAnswer {
	t.Helper()
	viewer := w.viewers[login]
	if everything {
		viewer.All, viewer.Restricted, viewer.Open = true, false, true
	}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: meaningOwnerProbe, Limit: searchkit.SearchDefaultLimit, Viewer: viewer, Who: model.BrowserActor(login),
	})
	var answer meaningOwnerAnswer
	var mu sync.Mutex
	w.f.Served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
		mu.Lock()
		defer mu.Unlock()
		answer.projects = append(answer.projects, slices.Clone(core.MeaningItemSeenProjectsForTest(&item)))
		return nil
	}
	defer func() { w.f.Served.Hooks.BeforeMeaningItem = nil }()
	run := func(ctx context.Context) {
		page, err := api.ServerRunMeaningSearchForTest(w.f.Served, core.WithHeldViewer(ctx, viewer), parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
		if err != nil {
			t.Errorf("the meaning search as %s: %v", login, err)
			return
		}
		answer.response = page.SearchResponse
		for _, result := range page.SearchResponse.Results {
			answer.names = append(answer.names, result.Kind+" "+result.ID)
		}
	}
	if !onRequests {
		run(t.Context())
		return answer
	}
	w.asRequest(t, login, run)
	return answer
}

// asRequest runs fn in a request of login on the request pool, after it has checked that the request's transactions run
// as the request role.
func (w *meaningOwnerWorld) asRequest(t *testing.T, login string, fn func(ctx context.Context)) {
	t.Helper()
	handler := w.f.Served.OnRequestPool(func(rw http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var role string
		if err := pgx.BeginFunc(ctx, w.f.Served.StoreOf(ctx).Pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
		}); err != nil || role != store.RequestRole {
			t.Errorf("the request of %s runs as %q, %v; want %s", login, role, err, store.RequestRole)
		}
		fn(ctx)
		rw.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, testserver.WithAdmittedCaller(t, w.f.Served, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search", nil, login)))
	apitest.WantStatus(t, "the request of "+login+" on the request pool", recorder, http.StatusNoContent)
}

// TestTheMeaningQueueKeepsToWhatALimitedCallerSeesWithTheServersCheckTakenOut: the queue's statements run as the tables'
// owner, and on the request pool they keep to the projects that the caller's role read in the search's snapshot. With the
// server's own check taken out, the owner's search answers items of VAULT; carol's search on the request pool answers none,
// and no statement of her queue reads a project but OPEN. bob's search answers the same hits in the same order on the
// request pool and on the owner's pool.
func TestTheMeaningQueueKeepsToWhatALimitedCallerSeesWithTheServersCheckTakenOut(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	owned, requested := w.search(t, meaningOwnerFull, false, false), w.search(t, meaningOwnerFull, true, false)
	if len(owned.names) == 0 || !slices.Equal(requested.names, owned.names) || requested.response.Degraded != owned.response.Degraded {
		t.Errorf("bob on the request pool answers %v (degraded %q), on the owner's pool %v (degraded %q); want the same, and some",
			requested.names, requested.response.Degraded, owned.names, owned.response.Degraded)
	}

	owner := w.search(t, meaningOwnerLimited, false, true)
	if !slices.Contains(owner.names, w.f.Items["VAULT"][0]) {
		t.Fatalf("control: with the server's check taken out, the owner's search answers %v, without %s", owner.names, w.f.Items["VAULT"][0])
	}
	limited := w.search(t, meaningOwnerLimited, true, true)
	for _, name := range w.f.Items["VAULT"] {
		if slices.Contains(limited.names, name) {
			t.Errorf("with the server's check taken out, carol's search on the request pool answers %s: %v", name, limited.names)
		}
	}
	if !slices.Contains(limited.names, w.f.Items["OPEN"][0]) {
		t.Errorf("carol's search on the request pool answers %v, want %s among them", limited.names, w.f.Items["OPEN"][0])
	}
	if len(limited.projects) == 0 {
		t.Error("control: carol's meaning queue ran no statement")
	}
	for _, projects := range limited.projects {
		if slices.ContainsFunc(projects, func(project string) bool { return project != "OPEN" }) {
			t.Errorf("a statement of carol's meaning queue reads the projects %v, want OPEN alone", projects)
		}
	}
}

// TestAMeaningHitIsReadByTheLimitedCallerBeforeItIsShown: with the list of seen projects and the server's own check both
// taken out, the owner's queue chooses the items of VAULT; carol's role reads each hit before the page is cut, so her
// search on the request pool answers none of them, and each other hit of the owner's page stays on hers.
func TestAMeaningHitIsReadByTheLimitedCallerBeforeItIsShown(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	w.f.Served.Hooks.SearchSeenUnlimited = true
	owner := w.search(t, meaningOwnerLimited, false, true)
	if !slices.ContainsFunc(w.f.Items["VAULT"], func(name string) bool { return slices.Contains(owner.names, name) }) {
		t.Fatalf("control: with the server's check taken out, the owner's search answers %v, no item of VAULT", owner.names)
	}
	limited := w.search(t, meaningOwnerLimited, true, true)
	for _, name := range w.f.Items["VAULT"] {
		if slices.Contains(limited.names, name) {
			t.Errorf("carol's search on the request pool answers %s of VAULT: %v", name, limited.names)
		}
	}
	if !slices.Contains(limited.names, w.f.Items["OPEN"][0]) || limited.response.Degraded != owner.response.Degraded {
		t.Errorf("carol's search on the request pool answers %v (degraded %q), want %s among them (degraded %q)",
			limited.names, limited.response.Degraded, w.f.Items["OPEN"][0], owner.response.Degraded)
	}
	for _, name := range owner.names {
		if !slices.Contains(w.f.Items["VAULT"], name) && !slices.Contains(limited.names, name) {
			t.Errorf("a hit of VAULT pushed %s off carol's page: %v, the owner's %v", name, limited.names, owner.names)
		}
	}
}
