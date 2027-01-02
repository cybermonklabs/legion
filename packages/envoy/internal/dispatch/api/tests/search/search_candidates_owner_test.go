//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var candidatesOwnerRoutes = slices.Concat([]string{
	"GET /api/v1/search",
	"GET /api/v1/search/results",
	"GET /api/v2/search-results",
	"POST /api/v2/going-requests",
}, termsOwnerRoutes)

const (
	candidatesOwnerWord   = "quillfrond"
	candidatesOwnerClosed = "search_items, search_items_bm25_terms, search_items_unwritten, search_word_projects"
)

// TestEveryRouteThatPicksSearchCandidatesDeclaresTheirRule: each route whose handler reaches the keyword candidates of
// a search, their count or the match of the related-item check declares the rule that reads them, and no other route
// does. A route that checks related items reaches the match after the terms step.
func TestEveryRouteThatPicksSearchCandidatesDeclaresTheirRule(t *testing.T) {
	t.Parallel()
	declared := map[string]bool{}
	for _, route := range apptest.Table(false) {
		if slices.Contains(route.OwnerRules, store.OwnerPicksSearchCandidates) {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range candidatesOwnerRoutes {
		if !declared[name] {
			t.Errorf("%s reaches the candidates of a search and does not declare %q", name, store.OwnerPicksSearchCandidates)
		}
		delete(declared, name)
	}
	if len(declared) > 0 {
		t.Errorf("routes that do not reach the candidates of a search declare %q: %v", store.OwnerPicksSearchCandidates, slices.Sorted(maps.Keys(declared)))
	}
}

func candidatesPicked(ctx context.Context, tx pgx.Tx, how store.SearchRead, scope candidatesScope, login string, viewer model.Viewer) (string, error) {
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: candidatesOwnerWord, Lists: scope.lists,
		Projects: scope.projects, Limit: searchkit.SearchDefaultLimit, Who: model.Actor{Kind: "user", ID: login}, Viewer: viewer, MissingIndexes: how.Missing})
	*searchkit.SearchParametersBuiltinForTest(&parameters) = how.Builtin
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBoundForAPI)
	if err != nil {
		return "", fmt.Errorf("read the candidates: %w", err)
	}
	if read, err = searchkit.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
		return "", fmt.Errorf("count the matches: %w", err)
	}
	picked := []string{}
	for index, id := range searchkit.SearchBM25ReadIdsForTest(&read) {
		picked = append(picked, searchkit.SearchBM25ReadKindsForTest(&read)[index]+" "+id)
	}
	slices.Sort(picked)
	counted := "none"
	if matched := *searchkit.SearchBM25ReadMatchedForTest(&read); matched != nil {
		counted = strconv.FormatInt(*matched, 10)
	}
	terms := searchkit.RelatedTerms{TSQuery: "'" + candidatesOwnerWord + "'", Terms: []searchkit.RelatedTermForTest{{Lexeme: candidatesOwnerWord, IDF: 1}}}
	related := []string{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		matches, err := searchkit.RelatedMatchKeywordsForTest(ctx, tx, project, viewer, terms)
		if err != nil {
			return "", fmt.Errorf("match the related items of %s: %w", project, err)
		}
		for index, id := range *searchkit.RelatedMatchesIdsForTest(&matches) {
			related = append(related, project+": "+(*searchkit.RelatedMatchesKindsForTest(&matches))[index]+" "+id)
		}
	}
	slices.Sort(related)
	return fmt.Sprintf("candidates %v, count %s, related %v", picked, counted, related), nil
}

func candidatesOnRequests(ctx context.Context, requests *store.Store, how store.SearchRead, scope candidatesScope, login string, viewer model.Viewer) (string, error) {
	var picked string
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
		picked, err = candidatesPicked(ctx, tx, how, scope, login, viewer)
		return err
	})
	return picked, err
}

type candidatesScope struct {
	name     string
	lists    searchkit.SearchKeywordLists
	projects []string
}

// TestTheSearchCandidatesArePickedAsTheOwnerInEachKindOfList: with search_items and the tables that only its writes keep
// closed to requests, a read under the rules of GET /api/v1/search on a request store gives what the owner's own read
// gives: the same candidates, the same count and the same related matches. It holds with the lists of each kind and with
// the one keyword list, over every project and over BRK and PRIV named, where the one list reads search_word_projects and
// search_items_unwritten; and for alice, who reads every project, erin, a full member, and carol, a restricted member of
// BRK. erin and carol get no candidate of PRIV, where alice gets one. Under the route's rules without this one the read is
// refused.
func TestTheSearchCandidatesArePickedAsTheOwnerInEachKindOfList(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerLimited, "restricted", apitest.BrokerTestProject)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	for _, title := range []string{"Quillfrond lantern rota", "Quillfrond glass rota"} {
		rig.Issue(t, home, title, nil)
	}
	hidden := rig.Issue(t, priv, "Quillfrond ledger", nil)
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, ctx, rig.Database)
	how, err := rig.Database.SearchRead(ctx, rig.Database.Pool)
	if err != nil {
		t.Fatalf("read how the database finds candidates: %v", err)
	}
	if how.Builtin {
		t.Fatal("control: the database ranks with the built-in search, where no search reads the one keyword list")
	}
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
	search, ok := routes["GET /api/v1/search"]
	if !ok {
		t.Fatal("the route table holds no GET /api/v1/search")
	}
	requests := storetest.Request(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "close the tables of a search's candidates to requests",
		`revoke all on `+candidatesOwnerClosed+` from `+store.RequestRole)
	unjudged, _ := storetest.WithOwnRequestStatements(store.WithViewer(ctx, store.Viewer{Person: termsOwnerOutsider, Sees: []string{home}, Open: true}))
	closed := pgx.BeginFunc(unjudged, requests.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(unjudged, `select from search_items limit 1`)
		return err
	})
	if !store.ReadSQLState(closed).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("control: a request's own read of search_items answered %v, want it refused", closed)
	}

	named := []string{home, priv}
	scopes := []candidatesScope{
		{"the lists of each kind over every project", searchkit.SearchKindLists, nil},
		{"the lists of each kind over BRK and PRIV", searchkit.SearchKindLists, named},
		{"the one keyword list over every project", searchkit.SearchOneKeywordList, nil},
		{"the one keyword list over BRK and PRIV", searchkit.SearchOneKeywordList, named},
	}
	for _, scope := range scopes {
		for login, viewer := range readers {
			var owned string
			err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
				var err error
				owned, err = candidatesPicked(ctx, tx, how, scope, login, viewer)
				return err
			})
			if err != nil {
				t.Fatalf("%s, pick the candidates as the owner for %s: %v", scope.name, login, err)
			}
			switch seen := strings.Contains(owned, "issue "+hidden); {
			case login != apitest.BrokerTestPerson && seen:
				t.Errorf("%s, %s, who does not read PRIV, gets its issue %s: %s", scope.name, login, hidden, owned)
			case login == apitest.BrokerTestPerson && !seen:
				t.Errorf("control: %s, alice, who reads PRIV, does not get its issue %s: %s", scope.name, hidden, owned)
			}
			picked, err := candidatesOnRequests(requestkit.RouteOwnerRulesForTest(search)(ctx), requests, how, scope, login, viewer)
			if err != nil {
				t.Errorf("%s, GET /api/v1/search as %s for %s: %v", scope.name, store.RequestRole, login, err)
				continue
			}
			if picked != owned {
				t.Errorf("%s, GET /api/v1/search as %s for %s picks\n%s\nwant the owner's\n%s", scope.name, store.RequestRole, login, picked, owned)
			}
		}
	}

	var heard atomic.Int64
	without := search
	without.OwnerRules = slices.DeleteFunc(slices.Clone(without.OwnerRules), func(rule store.OwnerRule) bool { return rule == store.OwnerPicksSearchCandidates })
	refusedCtx := testserver.ExpectUndeclaredRules(requestkit.RouteOwnerRulesForTest(without)(ctx), &heard)
	if _, err := candidatesOnRequests(refusedCtx, requests, how, scopes[3], termsOwnerOutsider, readers[termsOwnerOutsider]); !errors.Is(err, store.ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), string(store.OwnerPicksSearchCandidates)) {
		t.Errorf("a read under the rules of GET /api/v1/search without %q answered %v, want %v", store.OwnerPicksSearchCandidates, err, store.ErrOwnerRuleNotDeclared)
	}
	if heard.Load() == 0 {
		t.Error("the guard heard no refused owner rule from the read under rules that leave it out")
	}
}
