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

func (a meaningOwnerAnswer) queueRead(project string) bool {
	return slices.ContainsFunc(a.projects, func(read []string) bool { return slices.Contains(read, project) })
}

func newMeaningOwnerWorld(t *testing.T) *meaningOwnerWorld {
	t.Helper()
	f := testserver.SeedProjectAccessBesideRequests(t, true)
	apitest.FillMeaningVectors(t, t.Context(), f.Database)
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

func (w *meaningOwnerWorld) search(t *testing.T, login string, onRequests, everything bool, limit int) meaningOwnerAnswer {
	t.Helper()
	viewer := w.viewers[login]
	if everything {
		viewer.All, viewer.Restricted, viewer.Open = true, false, true
	}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: meaningOwnerProbe, Limit: limit, Viewer: viewer, Who: model.BrowserActor(login),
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
// owner, and on the request pool they keep to the projects that the caller's role reads where the queue opens. With the
// server's own check taken out, the owner's search answers items of VAULT; carol's search on the request pool answers none,
// and no statement of her queue reads a project but OPEN. bob's search answers the same hits in the same order on the
// request pool and on the owner's pool.
func TestTheMeaningQueueKeepsToWhatALimitedCallerSeesWithTheServersCheckTakenOut(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	owned := w.search(t, meaningOwnerFull, false, false, searchkit.SearchDefaultLimit)
	requested := w.search(t, meaningOwnerFull, true, false, searchkit.SearchDefaultLimit)
	if !owned.queueRead("OPEN") || !requested.queueRead("OPEN") {
		t.Fatalf("control: bob's meaning queue read %v on the owner's pool and %v on the request pool, want OPEN on both", owned.projects, requested.projects)
	}
	if len(owned.names) == 0 || !slices.Equal(requested.names, owned.names) || requested.response.Degraded != owned.response.Degraded {
		t.Errorf("bob on the request pool answers %v (degraded %q), on the owner's pool %v (degraded %q); want the same, and some",
			requested.names, requested.response.Degraded, owned.names, owned.response.Degraded)
	}

	owner := w.search(t, meaningOwnerLimited, false, true, searchkit.SearchDefaultLimit)
	if !owner.queueRead("VAULT") || !slices.Contains(owner.names, w.f.Items["VAULT"][0]) {
		t.Fatalf("control: with the server's check taken out, the owner's queue read %v and the search answers %v, without %s",
			owner.projects, owner.names, w.f.Items["VAULT"][0])
	}
	limited := w.search(t, meaningOwnerLimited, true, true, searchkit.SearchDefaultLimit)
	for _, name := range w.f.Items["VAULT"] {
		if slices.Contains(limited.names, name) {
			t.Errorf("with the server's check taken out, carol's search on the request pool answers %s: %v", name, limited.names)
		}
	}
	if !slices.Contains(limited.names, w.f.Items["OPEN"][0]) {
		t.Errorf("carol's search on the request pool answers %v, want %s among them", limited.names, w.f.Items["OPEN"][0])
	}
	if !limited.queueRead("OPEN") {
		t.Errorf("control: carol's meaning queue read %v, never OPEN", limited.projects)
	}
	for _, projects := range limited.projects {
		if slices.ContainsFunc(projects, func(project string) bool { return project != "OPEN" }) {
			t.Errorf("a statement of carol's meaning queue reads the projects %v, want OPEN alone", projects)
		}
	}
}

// TestAMeaningHitIsReadByTheLimitedCallerBeforeItIsShown: with the list of seen projects and the server's own check both
// taken out, carol's queue reads VAULT and picks its items; carol's role reads each hit before the page is cut, so her
// search on the request pool answers none of them, and each other hit of the owner's page stays on hers.
func TestAMeaningHitIsReadByTheLimitedCallerBeforeItIsShown(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	w.f.Served.Hooks.SearchSeenUnlimited = true
	owner := w.search(t, meaningOwnerLimited, false, true, searchkit.SearchDefaultLimit)
	if !slices.ContainsFunc(w.f.Items["VAULT"], func(name string) bool { return slices.Contains(owner.names, name) }) {
		t.Fatalf("control: with the server's check taken out, the owner's search answers %v, no item of VAULT", owner.names)
	}
	limited := w.search(t, meaningOwnerLimited, true, true, searchkit.SearchDefaultLimit)
	if !limited.queueRead("VAULT") {
		t.Fatalf("control: with the list taken out, carol's meaning queue read %v, never VAULT", limited.projects)
	}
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

// TestAFullPageOfTheLimitedCallerHoldsTheNextHitSheSees: with the list and the server's own check taken out, the owner's
// page is full and holds a hit of VAULT above its last hit of OPEN. carol's page of the same size holds the hit of OPEN that
// comes next, because her role reads the hits of VAULT out before the page is cut.
func TestAFullPageOfTheLimitedCallerHoldsTheNextHitSheSees(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	w.f.Served.Hooks.SearchSeenUnlimited = true
	vault := func(name string) bool { return slices.Contains(w.f.Items["VAULT"], name) }
	ranked := w.search(t, meaningOwnerLimited, false, true, 100).names
	hidden := slices.IndexFunc(ranked, vault)
	var after []int
	for at := hidden + 1; hidden >= 0 && at < len(ranked) && len(after) < 2; at++ {
		if !vault(ranked[at]) {
			after = append(after, at)
		}
	}
	if len(after) < 2 {
		t.Fatalf("control: the owner's search ranks %v, without a hit of VAULT above two other hits", ranked)
	}
	limit, next := after[0]+1, ranked[after[1]]
	owner := w.search(t, meaningOwnerLimited, false, true, limit)
	if len(owner.names) != limit || !slices.Equal(owner.names, ranked[:limit]) {
		t.Fatalf("control: the owner's page of %d is %v, want the first %d of %v, with a hit of VAULT above its last", limit, owner.names, limit, ranked)
	}
	limited := w.search(t, meaningOwnerLimited, true, true, limit)
	if !limited.queueRead("VAULT") {
		t.Fatalf("control: with the list taken out, carol's meaning queue read %v, never VAULT", limited.projects)
	}
	if slices.ContainsFunc(limited.names, vault) || !slices.Contains(limited.names, next) {
		t.Errorf("carol's page of %d on the request pool is %v, want no hit of VAULT and %s, the next hit that she sees", limit, limited.names, next)
	}
}

// TestTheMeaningQueueCutsItsProjectsOnlyForACallerWhoDoesNotSeeEveryProject: while VAULT is private, the queue that bob's
// request opens over every project reads the list of the projects he sees; once nothing is private, it reads every project,
// as on the owner's pool.
func TestTheMeaningQueueCutsItsProjectsOnlyForACallerWhoDoesNotSeeEveryProject(t *testing.T) {
	t.Parallel()
	w := newMeaningOwnerWorld(t)
	opened := func() (projects []string) {
		w.asRequest(t, meaningOwnerFull, func(ctx context.Context) {
			tx, err := api.ServerBeginMeaningScanForTest(w.f.Served, ctx)
			if err != nil {
				t.Fatalf("begin bob's meaning scan: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if projects, err = searchkit.ServerOpenMeaningQueueProjectsForTest(w.f.Served.Server, ctx, tx, nil); err != nil {
				t.Fatalf("open bob's meaning queue: %v", err)
			}
		})
		return projects
	}
	if got := opened(); !slices.Contains(got, "OPEN") || slices.Contains(got, "VAULT") {
		t.Errorf("while VAULT is private, bob's meaning queue reads %q, want the list of the projects he sees", got)
	}
	apitest.AccessWrite(t, w.f.Database, "open VAULT", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.f.Served.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	if got := opened(); got != nil {
		t.Errorf("once nothing is private, bob's meaning queue reads %q, want every project (nil), as on the owner's pool", got)
	}
}
