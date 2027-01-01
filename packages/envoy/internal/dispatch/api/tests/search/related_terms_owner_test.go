//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var termsOwnerRoutes = []string{
	"POST /api/v1/issues",
	"POST /api/v2/issues",
	"GET /api/v1/projects/{key}/related",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v2/projects/{key}/related-searches",
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v1/artifacts/{id}/asks",
	"POST /api/v2/issues/{key}/asks",
	"POST /api/v2/artifacts/{id}/asks",
	"POST /api/v1/artifacts/{id}/edits",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits",
	"POST /api/v2/artifacts/{id}/edits",
}

const (
	termsOwnerOutsider = "erin@example.com"
	termsOwnerLimited  = "carol@example.com"
	termsOwnerTitle    = "Lantern beacon"
	termsOwnerText     = "Lantern beacon keeper quillfrond logbook"
)

// TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule: each route whose handler reaches the terms
// step declares the rule that it weighs the words under, and no other route does.
func TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	declared := map[string]bool{}
	for _, route := range core.RoutesAndEntries(api.ServerRoutesForTest(served)) {
		if slices.Contains(route.OwnerRules, store.OwnerWeighsRelatedTerms) {
			declared[route.TableName()] = true
		}
	}
	for _, name := range termsOwnerRoutes {
		if !declared[name] {
			t.Errorf("%s reaches the terms step and does not declare %q", name, store.OwnerWeighsRelatedTerms)
		}
		delete(declared, name)
	}
	if len(declared) > 0 {
		t.Errorf("routes that do not reach the terms step declare %q: %v", store.OwnerWeighsRelatedTerms, slices.Sorted(maps.Keys(declared)))
	}
}

func termsOwnerSettle(t *testing.T, rig *testserver.PrivateProjectRig, listed bool) {
	t.Helper()
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, rig.Database)
	if _, err := rig.Database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("fill the kept word counts: %v", err)
	}
	if listed {
		if err := rig.Database.RecountSearchWordCounts(ctx, apitest.BrokerTestProject); err != nil {
			t.Fatalf("list %s for a recount: %v", apitest.BrokerTestProject, err)
		}
	}
	if got := apitest.SearchWordsListed(t, rig.Database, apitest.BrokerTestProject); got != listed {
		t.Fatalf("%s listed for a recount = %t, want %t", apitest.BrokerTestProject, got, listed)
	}
}

func termsOwnerOnRequests(ctx context.Context, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, project string) (searchkit.RelatedTermsForTest, error) {
	var picked searchkit.RelatedTermsForTest
	ctx = store.WithViewer(ctx, store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open})
	err := pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != store.RequestRole {
			return fmt.Errorf("the request transaction runs as %s, want %s", role, store.RequestRole)
		}
		var err error
		picked, err = api.ServerPickRelatedTermsForTest(rig.Served, ctx, tx, project, termsOwnerText, termsOwnerTitle,
			searchkit.RelatedExclusionForTest{}, viewer, searchkit.PriceUnheldTermsForTest)
		return err
	})
	return picked, err
}

// TestTheTermsStepWeighsAsTheOwnerUnderEachRouteThatPicks: with the word counts and the items closed to
// requests, each route that reaches the terms step picks on a request store what the owner's own read
// picks, for alice, who reads every project, erin, a full member, and carol, a restricted member of BRK,
// on the kept counts and on the live count. An issue of PRIV, private to alice, that holds the text's
// words changes no pick in BRK under any route; the same issue in BRK, the control, changes erin's pick
// under each. erin, who does not read PRIV, gets no count of PRIV, where alice gets one. Under a route's
// rules without this one the pick is refused.
func TestTheTermsStepWeighsAsTheOwnerUnderEachRouteThatPicks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerLimited, "restricted", apitest.BrokerTestProject)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	for _, title := range []string{"Lantern wick rota", "Lantern glass rota", "Beacon keeper logbook", "Beacon keeper rota"} {
		rig.Issue(t, home, title, nil)
	}
	rig.Issue(t, priv, "Quillfrond ledger", nil)
	rig.MakePrivate(t)
	readers := map[string]model.Viewer{}
	for _, login := range []string{apitest.BrokerTestPerson, termsOwnerOutsider, termsOwnerLimited} {
		viewer, err := access.Resolve(ctx, rig.Database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s may read: %v", login, err)
		}
		readers[login] = viewer
	}
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		routes[route.Method+" "+route.Pattern] = route
	}
	requests := storetest.Request(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "close the word counts and the items to requests",
		`revoke all on search_word_counts, search_word_projects, search_items from `+store.RequestRole)
	unjudged, _ := storetest.WithOwnRequestStatements(store.WithViewer(ctx, store.Viewer{Person: termsOwnerOutsider, Sees: []string{home}, Open: true}))
	closed := pgx.BeginFunc(unjudged, requests.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(unjudged, `select from search_word_counts limit 1`)
		return err
	})
	if !store.ReadSQLState(closed).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("control: a request's own read of search_word_counts answered %v, want it refused", closed)
	}

	picks := func(when string, listed bool) map[string]string {
		t.Helper()
		termsOwnerSettle(t, rig, listed)
		got := map[string]string{}
		for login, viewer := range readers {
			owned, err := api.ServerPickRelatedTermsForTest(rig.Served, ctx, rig.Database.Pool, home, termsOwnerText, termsOwnerTitle,
				searchkit.RelatedExclusionForTest{}, viewer, searchkit.PriceUnheldTermsForTest)
			if err != nil {
				t.Fatalf("%s: pick the terms as the owner for %s: %v", when, login, err)
			}
			for _, name := range termsOwnerRoutes {
				route, ok := routes[name]
				if !ok {
					t.Fatalf("the route table holds no %s", name)
				}
				picked, err := termsOwnerOnRequests(requestkit.RouteOwnerRulesForTest(route)(ctx), rig, requests, viewer, home)
				if err != nil {
					t.Errorf("%s: %s as %s for %s: %v", when, name, store.RequestRole, login, err)
					continue
				}
				if relatedTermsExact(picked) != relatedTermsExact(owned) {
					t.Errorf("%s: %s as %s for %s picks\n%s\nwant the owner's\n%s", when, name, store.RequestRole, login, relatedTermsExact(picked), relatedTermsExact(owned))
				}
				got[name+" for "+login] = relatedTermsExact(picked)
			}
		}
		return got
	}
	paths := []struct {
		name   string
		listed bool
	}{{"the kept counts", false}, {"the live count", true}}
	before := map[string]map[string]string{}
	for _, path := range paths {
		before[path.name] = picks(path.name, path.listed)
	}
	rig.Issue(t, priv, "Lantern beacon keeper logbook quillfrond", nil)
	for _, path := range paths {
		for key, got := range picks("with an issue of PRIV that holds the words, "+path.name, path.listed) {
			if got != before[path.name][key] {
				t.Errorf("an issue of PRIV that holds the words, %s: %s picks\n%s\nwant what it picked before the issue\n%s", path.name, key, got, before[path.name][key])
			}
		}
	}
	rig.Issue(t, home, "Lantern beacon keeper logbook quillfrond", nil)
	for _, path := range paths {
		after := picks("control, with the same issue in BRK, "+path.name, path.listed)
		for _, name := range termsOwnerRoutes {
			key := name + " for " + termsOwnerOutsider
			if after[key] == before[path.name][key] {
				t.Errorf("control, the same issue in BRK, %s: %s still picks %s, so this check cannot see an issue change a pick", path.name, key, after[key])
			}
		}
	}

	for _, name := range termsOwnerRoutes {
		routeCtx := requestkit.RouteOwnerRulesForTest(routes[name])(ctx)
		outside, err := termsOwnerOnRequests(routeCtx, rig, requests, readers[termsOwnerOutsider], priv)
		if err != nil || outside.Items != 0 || slices.ContainsFunc(outside.Terms, func(term searchkit.RelatedTermForTest) bool { return term.DF != 1 }) {
			t.Errorf("%s: erin, who does not read PRIV, gets %s, %v for PRIV, want no count: no items, and each word at 1, where the pick puts a word that nothing counted", name, relatedTermsExact(outside), err)
		}
		inside, err := termsOwnerOnRequests(routeCtx, rig, requests, readers[apitest.BrokerTestPerson], priv)
		if err != nil || inside.Items == 0 {
			t.Errorf("control: %s: alice, who reads PRIV, gets %s, %v for PRIV, want its items counted", name, relatedTermsExact(inside), err)
		}
	}

	var heard atomic.Int64
	without := routes["POST /api/v1/issues"]
	without.OwnerRules = slices.DeleteFunc(slices.Clone(without.OwnerRules), func(rule store.OwnerRule) bool { return rule == store.OwnerWeighsRelatedTerms })
	refusedCtx := testserver.ExpectUndeclaredRules(requestkit.RouteOwnerRulesForTest(without)(ctx), &heard)
	if _, err := termsOwnerOnRequests(refusedCtx, rig, requests, readers[termsOwnerOutsider], home); !errors.Is(err, store.ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), string(store.OwnerWeighsRelatedTerms)) {
		t.Errorf("a pick under the rules of POST /api/v1/issues without %q answered %v, want %v", store.OwnerWeighsRelatedTerms, err, store.ErrOwnerRuleNotDeclared)
	}
	if heard.Load() == 0 {
		t.Error("the guard heard no refused owner rule from the pick under rules that leave it out")
	}
}
