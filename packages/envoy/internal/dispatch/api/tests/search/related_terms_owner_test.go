//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	termsOwnerOutsider = "erin@example.com"
	termsOwnerLimited  = "carol@example.com"
	termsOwnerAuthor   = apitest.BrokerTestPerson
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

var termsOwnerEveryRouteRules = []store.OwnerRule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse}

func termsOwnerRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerLimited, "restricted", apitest.BrokerTestProject)
	return rig
}

func termsOwnerViewer(t *testing.T, rig *testserver.PrivateProjectRig, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), rig.Database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	return viewer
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

func termsOwnerFormat(picked core.RelatedTermsForTest) string {
	terms := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		terms[index] = fmt.Sprintf("%s/%s df=%d idf=%.12f score=%.12f", term.Lexeme, term.Surface, term.DF, term.IDF, term.Score)
	}
	return fmt.Sprintf("items=%d text_lexemes=%d no_lexemes=%t search_query=%q terms=%v",
		picked.Items, picked.TextLexemes, picked.NoLexemes, picked.TSQuery, terms)
}

func termsOwnerPick(t *testing.T, rig *testserver.PrivateProjectRig, viewer model.Viewer, who model.Actor, text, title string, drop bool) core.RelatedTermsForTest {
	t.Helper()
	picked, err := api.ServerPickRelatedTermsForTest(rig.Served, t.Context(), rig.Database.Pool, apitest.BrokerTestProject, text, title,
		core.RelatedExclusionForTest{}, who, viewer, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q as the owner: %v", title, err)
	}
	return picked
}

func termsOwnerCounts(t *testing.T, rig *testserver.PrivateProjectRig, viewer model.Viewer, who model.Actor, lexemes []string) (int, map[string]int) {
	t.Helper()
	items, df, err := core.ReadRelatedTermCountsForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, lexemes,
		core.RelatedExclusionForTest{}, who, viewer)
	if err != nil {
		t.Fatalf("count %v: %v", lexemes, err)
	}
	return items, df
}

func termsOwnerStoreViewer(viewer model.Viewer) store.Viewer {
	return store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open}
}

func termsOwnerOnRequests(ctx context.Context, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, text, title string, drop bool) (core.RelatedTermsForTest, error) {
	ctx = store.WithViewer(ctx, termsOwnerStoreViewer(viewer))
	var picked core.RelatedTermsForTest
	err := pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != "dispatch_app" {
			return fmt.Errorf("the request transaction runs as %s, not as dispatch_app", role)
		}
		var err error
		picked, err = api.ServerPickRelatedTermsForTest(rig.Served, ctx, tx, apitest.BrokerTestProject, text, title,
			core.RelatedExclusionForTest{}, model.Actor{}, viewer, drop)
		return err
	})
	return picked, err
}

func termsOwnerRoutesByName(t *testing.T, rig *testserver.PrivateProjectRig) map[string]core.ApiRoute {
	t.Helper()
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		routes[route.Method+" "+route.Pattern] = route
	}
	return routes
}

func termsOwnerCloseTables(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "close the word counts and the items to requests",
		`revoke all on search_word_counts, search_word_projects, search_items from dispatch_app`)
}

// TestTheTermsStepWeighsAsTheOwnerForEveryRouteThatPicks: the near-copy check and the related-item
// check weigh the words of their caller's text in tables that no request may read, as the owner,
// under the rule each route that reaches them declares. HOME holds a status comment that names an
// issue of PRIV on a line that alone holds one rare word and an issue of HOME on a line that alone
// holds another. While no project is private every open reader picks what the owner picks, byte for
// byte; the restricted reader of HOME, who reads the comment without its PRIV line, counts that
// line's word as none. Once PRIV is private, its reader still picks what the owner picks, and the
// readers who do not see PRIV count that word as none, on the kept counts and on the live count of a
// listed project alike. A document of PRIV holding the text's words changes no reader's pick; the
// control is the same document in HOME, which does. As dispatch_app with the tables closed, the pick
// under each route's rules answers what the owner's answers, and under the rules less this one the
// pick is refused.
func TestTheTermsStepWeighsAsTheOwnerForEveryRouteThatPicks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	for _, title := range []string{"Lantern wick rota", "Lantern glass rota", "Beacon keeper logbook", "Beacon keeper rota"} {
		rig.Issue(t, home, title, nil)
	}
	parent := rig.Issue(t, home, "Harbour parent", nil)
	visible := rig.Issue(t, home, "Harbour child", nil)
	hidden := rig.Issue(t, priv, "Quillfrond ledger", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `brindlemoss` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `tallowmere` to `done` (`include_children`)")
	const title = "Lantern beacon"
	const text = "Lantern beacon keeper brindlemoss tallowmere quillfrond logbook"
	lexemes := []string{"lantern", "beacon", "keeper", "brindlemoss", "tallowmer", "quillfrond", "logbook"}
	server := apitest.EveryProjectViewer

	readers := func() map[string]model.Viewer {
		return map[string]model.Viewer{
			termsOwnerAuthor:   termsOwnerViewer(t, rig, termsOwnerAuthor),
			termsOwnerOutsider: termsOwnerViewer(t, rig, termsOwnerOutsider),
			termsOwnerLimited:  termsOwnerViewer(t, rig, termsOwnerLimited),
		}
	}
	requireCounts := func(when, login string, viewer model.Viewer, items int, want map[string]int) {
		t.Helper()
		got, df := termsOwnerCounts(t, rig, viewer, model.Actor{}, lexemes)
		if got != items {
			t.Errorf("%s: %s counts %d items, want %d", when, login, got, items)
		}
		for lexeme, count := range want {
			if df[lexeme] != count {
				t.Errorf("%s: %s counts %q in %d items, want %d (all counts %v)", when, login, lexeme, df[lexeme], count, df)
			}
		}
	}

	termsOwnerSettle(t, rig, false)
	everyItems, everyDF := termsOwnerCounts(t, rig, server, model.Actor{}, lexemes)
	if everyDF["brindlemoss"] != 1 || everyDF["tallowmer"] != 1 || everyDF["quillfrond"] != 0 {
		t.Fatalf("the owner's counts of HOME = %v: the fixture does not hold each status line's word once and the PRIV word not at all", everyDF)
	}
	public := readers()
	owner := termsOwnerFormat(termsOwnerPick(t, rig, server, model.Actor{}, text, title, core.DropUnheldTermsForTest))
	for _, login := range []string{termsOwnerAuthor, termsOwnerOutsider} {
		if got := termsOwnerFormat(termsOwnerPick(t, rig, public[login], model.Actor{}, text, title, core.DropUnheldTermsForTest)); got != owner {
			t.Errorf("while nothing is private %s picks\n%s\nwant the owner's\n%s", login, got, owner)
		}
	}
	requireCounts("while nothing is private", termsOwnerLimited, public[termsOwnerLimited], everyItems,
		map[string]int{"brindlemoss": 0, "tallowmer": 1, "quillfrond": 0})

	rig.MakePrivate(t)
	for _, listed := range []bool{false, true} {
		termsOwnerSettle(t, rig, listed)
		when := fmt.Sprintf("with PRIV private and HOME listed %t", listed)
		private := readers()
		everyItems, _ = termsOwnerCounts(t, rig, server, model.Actor{}, lexemes)
		owner = termsOwnerFormat(termsOwnerPick(t, rig, server, model.Actor{}, text, title, core.DropUnheldTermsForTest))
		if got := termsOwnerFormat(termsOwnerPick(t, rig, private[termsOwnerAuthor], model.Actor{}, text, title, core.DropUnheldTermsForTest)); got != owner {
			t.Errorf("%s: the reader of every project picks\n%s\nwant the owner's\n%s", when, got, owner)
		}
		for _, login := range []string{termsOwnerOutsider, termsOwnerLimited} {
			requireCounts(when, login, private[login], everyItems, map[string]int{"brindlemoss": 0, "tallowmer": 1, "quillfrond": 0})
		}
	}

	termsOwnerSettle(t, rig, false)
	outsider := termsOwnerViewer(t, rig, termsOwnerOutsider)
	before := termsOwnerFormat(termsOwnerPick(t, rig, outsider, model.Actor{}, text, title, core.PriceUnheldTermsForTest))
	rig.Issue(t, priv, "Lantern beacon keeper logbook quillfrond", nil)
	termsOwnerSettle(t, rig, false)
	if got := termsOwnerFormat(termsOwnerPick(t, rig, outsider, model.Actor{}, text, title, core.PriceUnheldTermsForTest)); got != before {
		t.Errorf("an issue of PRIV changes the outsider's pick from\n%s\nto\n%s", before, got)
	}
	rig.Issue(t, home, "Lantern beacon keeper logbook quillfrond", nil)
	termsOwnerSettle(t, rig, false)
	if got := termsOwnerFormat(termsOwnerPick(t, rig, outsider, model.Actor{}, text, title, core.PriceUnheldTermsForTest)); got == before {
		t.Errorf("the same issue in HOME leaves the outsider's pick %s: this check cannot see a document change the pick", got)
	}

	final := readers()
	want := map[string]string{}
	for login, viewer := range final {
		want[login] = termsOwnerFormat(termsOwnerPick(t, rig, viewer, model.Actor{}, text, title, core.DropUnheldTermsForTest))
	}
	requests := storetest.Request(t, rig.Database)
	termsOwnerCloseTables(t, rig)
	routes := termsOwnerRoutesByName(t, rig)
	for _, name := range termsOwnerRoutes {
		route, ok := routes[name]
		if !ok {
			t.Errorf("the route table holds no %s", name)
			continue
		}
		routeCtx := store.WithOwnerRules(ctx, name, append(slices.Clone(termsOwnerEveryRouteRules), route.OwnerRules...))
		for _, login := range slices.Sorted(maps.Keys(final)) {
			picked, err := termsOwnerOnRequests(routeCtx, rig, requests, final[login], text, title, core.DropUnheldTermsForTest)
			if err != nil {
				t.Errorf("%s as dispatch_app for %s: %v", name, login, err)
				continue
			}
			if got := termsOwnerFormat(picked); got != want[login] {
				t.Errorf("%s as dispatch_app for %s picks\n%s\nwant the owner's\n%s", name, login, got, want[login])
			}
		}
	}

	var heard atomic.Int64
	refusedCtx := testserver.ExpectUndeclaredRules(store.WithOwnerRules(ctx, "POST /api/v1/issues", termsOwnerEveryRouteRules), &heard)
	if _, err := termsOwnerOnRequests(refusedCtx, rig, requests, final[termsOwnerOutsider], text, title, core.DropUnheldTermsForTest); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("a pick under rules that leave out %q answered %v, want %v", store.OwnerWeighsRelatedTerms, err, store.ErrOwnerRuleNotDeclared)
	}
	if heard.Load() == 0 {
		t.Error("the guard of the run heard no refused owner rule from the pick under rules that leave it out")
	}
	poolCtx := store.WithViewer(store.WithOwnerRules(ctx, "POST /api/v1/projects/{key}/related", append(slices.Clone(termsOwnerEveryRouteRules), routes["POST /api/v1/projects/{key}/related"].OwnerRules...)),
		termsOwnerStoreViewer(final[termsOwnerOutsider]))
	picked, err := api.ServerPickRelatedTermsForTest(rig.Served, poolCtx, requests.Pool, home, text, title, core.RelatedExclusionForTest{}, model.Actor{}, final[termsOwnerOutsider], core.DropUnheldTermsForTest)
	if err != nil {
		t.Fatalf("the pick on the request pool itself: %v", err)
	}
	if got := termsOwnerFormat(picked); got != want[termsOwnerOutsider] {
		t.Errorf("the pick on the request pool itself answers\n%s\nwant the owner's\n%s", got, want[termsOwnerOutsider])
	}
}

// TestTheNearCopyCheckGetsPastItsTermsStepAsDispatchApp: the near-copy check of a create, on a server
// whose store is the request role's with the word counts and the items closed, weighs its words and
// goes on to its next step. Its later steps belong to duplicates.go; this test holds only that the
// terms step is not where the check stops.
func TestTheNearCopyCheckGetsPastItsTermsStepAsDispatchApp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook"} {
		rig.Issue(t, home, title, nil)
	}
	termsOwnerSettle(t, rig, false)
	viewer := termsOwnerViewer(t, rig, termsOwnerOutsider)
	deps := rig.Served.Deps
	deps.Store = storetest.Request(t, rig.Database)
	storetest.RequireRoleOf(t, deps.Store, "before the near-copy check", "dispatch_app")
	served := testserver.DirectServer(deps)
	termsOwnerCloseTables(t, rig)
	route := termsOwnerRoutesByName(t, rig)["POST /api/v1/issues"]
	gateCtx := store.WithOwnerRules(ctx, "POST /api/v1/issues", append(slices.Clone(termsOwnerEveryRouteRules), route.OwnerRules...))
	gateCtx = store.WithViewer(core.WithHeldViewerForTest(gateCtx, viewer), termsOwnerStoreViewer(viewer))
	gate := core.ServerDuplicateGateForTest(served.Server, gateCtx, model.Actor{Kind: "user", ID: termsOwnerOutsider}, home,
		"Lantern beacon keeper", "The lantern and the beacon keeper logbook.", nil)
	if gate.ReadStage == core.NearCopyStageTerms {
		t.Errorf("the near-copy check stopped at its terms step (not made %q): it cannot weigh its words as dispatch_app", gate.NotMade)
	}
}

// TestAWordOfAnAuthorOnlyItemCountsForAnotherReaderAsAWordThatStandsNowhere: two readers of HOME, one
// of them the author of an author-only comment that alone holds a word. For the other reader that
// word counts as one that stands nowhere: the related-item check's pick leaves it out of its terms and
// its search_query, as it leaves out a word that stands nowhere, and the near-copy check of a create
// weighs and scores it as that word. The control is the kept counts without the subtraction, from
// which the other reader's pick takes the word. The author's own pick takes it.
func TestAWordOfAnAuthorOnlyItemCountsForAnotherReaderAsAWordThatStandsNowhere(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern beacon rota", "Lantern beacon logbook", "Keeper lantern logbook", "Keeper beacon rota"} {
		rig.Issue(t, home, title, nil)
	}
	parent := rig.Issue(t, home, "Harbour ledger parent", nil)
	author := model.Actor{Kind: "user", ID: termsOwnerAuthor}
	testserver.SeedAuthorOnlyComment(t, rig.Database, parent, author, "A note on vexmarrow kept apart.")
	const held, nowhere, title = "vexmarrow", "zentharpel", "Lantern beacon"
	textOf := func(word string) string { return "Lantern beacon keeper rota " + word }
	other := model.Actor{Kind: "user", ID: termsOwnerOutsider}

	for _, phase := range []string{"while nothing is private", "with PRIV private"} {
		if phase != "while nothing is private" {
			rig.MakePrivate(t)
		}
		for _, listed := range []bool{false, true} {
			termsOwnerSettle(t, rig, listed)
			when := fmt.Sprintf("%s, HOME listed %t", phase, listed)
			reader := termsOwnerViewer(t, rig, termsOwnerOutsider)
			check := termsOwnerPick(t, rig, reader, model.Actor{}, textOf(held), title, core.DropUnheldTermsForTest)
			if slices.Contains(termLexemes(check), held) || strings.Contains(check.TSQuery, held) {
				t.Errorf("%s: the other reader's check picks %s with search_query %q: it shows that %q is held", when, termsOwnerFormat(check), check.TSQuery, held)
			}
			if absent := termsOwnerPick(t, rig, reader, model.Actor{}, textOf(nowhere), title, core.DropUnheldTermsForTest); absent.TSQuery != check.TSQuery {
				t.Errorf("%s: the other reader's search_query is %q with the held word and %q with a word that stands nowhere", when, check.TSQuery, absent.TSQuery)
			}
			gateHeld := strings.ReplaceAll(termsOwnerFormat(termsOwnerPick(t, rig, reader, other, textOf(held), title, core.PriceUnheldTermsForTest)), held, "WORD")
			gateNowhere := strings.ReplaceAll(termsOwnerFormat(termsOwnerPick(t, rig, reader, other, textOf(nowhere), title, core.PriceUnheldTermsForTest)), nowhere, "WORD")
			if gateHeld != gateNowhere {
				t.Errorf("%s: the other reader's near-copy terms weigh the held word as\n%s\nand a word that stands nowhere as\n%s", when, gateHeld, gateNowhere)
			}
			mine := termsOwnerPick(t, rig, termsOwnerViewer(t, rig, termsOwnerAuthor), author, textOf(held), title, core.DropUnheldTermsForTest)
			if !slices.Contains(termLexemes(mine), held) {
				t.Errorf("%s: the author's pick %s leaves out the word of their own comment", when, termsOwnerFormat(mine))
			}
		}
	}

	termsOwnerSettle(t, rig, false)
	reader := termsOwnerViewer(t, rig, termsOwnerOutsider)
	gate := func(word string) string {
		result := core.ServerDuplicateGateForTest(rig.Served.Server, core.WithHeldViewerForTest(ctx, reader), other, home,
			"Lantern beacon keeper "+word, "The keeper rota of the lantern and the beacon, "+word+".", nil)
		candidates := make([]string, len(result.Candidates))
		for index, candidate := range result.Candidates {
			candidates[index] = fmt.Sprintf("%s %.9f", candidate.Key, candidate.Score)
		}
		return fmt.Sprintf("not_made=%q stage=%q candidates=%v", result.NotMade, result.ReadStage, candidates)
	}
	if heldGate, nowhereGate := gate(held), gate(nowhere); heldGate != nowhereGate || strings.Contains(heldGate, "not_made=\"failed\"") {
		t.Errorf("the other reader's near-copy check answers %s with the held word and %s with a word that stands nowhere", heldGate, nowhereGate)
	}

	lexemes := []string{"lantern", "beacon", "keeper", "rota", held}
	tf := map[string]int{}
	for _, lexeme := range lexemes {
		tf[lexeme] = 1
	}
	items, df := termsOwnerCounts(t, rig, reader, model.Actor{}, lexemes)
	if picked := chooseAmong(items, tf, df); strings.Contains(picked.TSQuery, held) {
		t.Fatalf("the other reader's counts %v pick %q", df, picked.TSQuery)
	}
	rows, err := rig.Database.Pool.Query(ctx, core.RelatedTermSetSQLForTest, lexemes, home, "", nil)
	if err != nil {
		t.Fatalf("count without the subtraction: %v", err)
	}
	unsubtracted := map[string]int{}
	whole := 0
	for rows.Next() {
		var lexeme *string
		var count *int
		if err := rows.Scan(&lexeme, &count); err != nil {
			t.Fatal(err)
		}
		switch {
		case lexeme == nil && count != nil:
			whole = *count
		case lexeme != nil:
			unsubtracted[*lexeme] = *count
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if picked := chooseAmong(whole, tf, unsubtracted); unsubtracted[held] != 1 || !strings.Contains(picked.TSQuery, held) {
		t.Errorf("without the subtraction the counts are %v and the pick's search_query %q, want %q counted once and picked: the control cannot see the word", unsubtracted, picked.TSQuery, held)
	}
}

type termsOwnerFunction struct {
	signature, name string
	types           []string
}

var termsOwnerFunctionName = regexp.MustCompile(`count|term|word|lexeme|stat|search`)

func termsOwnerValues(typ, word, viewer string) []string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	switch typ {
	case "text", "character varying", "name":
		return []string{quote(word) + "::" + typ, quote(apitest.BrokerTestProject) + "::" + typ, quote(apitest.PrivateTestProject) + "::" + typ}
	case "text[]", "character varying[]":
		return []string{"array[" + quote(word) + "]::" + typ}
	case "tsquery":
		return []string{"to_tsquery('simple', " + quote(word) + ")"}
	case "tsvector":
		return []string{"to_tsvector('english', " + quote(word) + ")"}
	case "jsonb", "json":
		return []string{quote(viewer) + "::" + typ}
	case "integer", "bigint", "smallint", "numeric", "real", "double precision":
		return []string{"100::" + typ}
	case "boolean":
		return []string{"true", "false"}
	case "timestamp with time zone":
		return []string{"now()"}
	}
	return []string{"null::" + typ}
}

func termsOwnerCalls(function termsOwnerFunction, word, viewer string) []string {
	calls := []string{""}
	for index, typ := range function.types {
		var next []string
		for _, call := range calls {
			for _, value := range termsOwnerValues(typ, word, viewer) {
				if index > 0 {
					next = append(next, call+", "+value)
				} else {
					next = append(next, value)
				}
			}
		}
		calls = next
		if len(calls) > 81 {
			calls = calls[:81]
		}
	}
	for index, call := range calls {
		calls[index] = `select coalesce(string_agg(r::text, '|' order by r::text), '<none>') from public.` +
			pgx.Identifier{function.name}.Sanitize() + `(` + call + `) as r`
	}
	return calls
}

func termsOwnerAnswer(ctx context.Context, tx pgx.Tx, call, word string) string {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return "no savepoint: " + err.Error()
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	var answer string
	if err := savepoint.QueryRow(ctx, call).Scan(&answer); err != nil {
		var failure *pgconn.PgError
		if errors.As(err, &failure) {
			return "error " + failure.Code
		}
		return "error"
	}
	return strings.ReplaceAll(answer, word, "WORD")
}

// TestNoFunctionARequestMayCallTellsWhetherAWordOfAHiddenTextIsHeld: dispatch_app may execute no
// function, of those whose names speak of counts, terms, words, lexemes, statistics or search, that
// answers otherwise for a word that stands only in a text its caller may not read than for a word
// that stands nowhere. The functions come from the catalogue, so a function added later is called
// too; an immutable one reads no table and is left out. Each is called with every argument this test
// can make for its types, twice for each word, and a function whose answer differs between two calls
// with one word is named and not judged. The hidden words stand in an author-only comment of HOME,
// which the caller reads, and in an issue of PRIV, which the caller does not. The control is a word
// of an issue of HOME: some function answers for it otherwise than for a word that stands nowhere, so
// the calls reach what is stored.
func TestNoFunctionARequestMayCallTellsWhetherAWordOfAHiddenTextIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	parent := rig.Issue(t, home, "Harbour ledger parent", nil)
	rig.Issue(t, home, "Quillfrond survey", nil)
	rig.Issue(t, priv, "Marrowfen survey", nil)
	testserver.SeedAuthorOnlyComment(t, rig.Database, parent, model.Actor{Kind: "user", ID: termsOwnerAuthor}, "A note on vexmarrow kept apart.")
	rig.MakePrivate(t)
	termsOwnerSettle(t, rig, false)
	testserver.RefreshTermStatsPass(t, rig.Database, home)
	testserver.RefreshTermStatsPass(t, rig.Database, priv)
	for word, project := range map[string]string{"vexmarrow": home, "marrowfen": priv, "quillfrond": home} {
		var stored int
		if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from search_items where project_key = $1 and search @@ to_tsquery('simple', $2)`,
			project, word).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("%s holds %q in %d items (%v), want 1: the fixture does not hold the word", project, word, stored, err)
		}
	}

	viewer := termsOwnerViewer(t, rig, termsOwnerOutsider)
	argument := string(access.VisibilityArgument(viewer))
	requests := storetest.Request(t, rig.Database)
	readCtx := store.WithViewer(ctx, termsOwnerStoreViewer(viewer))
	tx, err := requests.Pool.BeginTx(readCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var role string
	if err := tx.QueryRow(readCtx, `select current_user::text`).Scan(&role); err != nil || role != "dispatch_app" {
		t.Fatalf("the caller's transaction runs as %q (%v), want dispatch_app", role, err)
	}
	if _, err := tx.Exec(readCtx, `set local statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(readCtx, `
		select p.oid::regprocedure::text, p.proname::text, array(select format_type(a, null) from unnest(p.proargtypes) a)::text[]
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public' and p.prokind = 'f' and p.pronargs > 0
		   and p.prorettype not in ('trigger'::regtype, 'event_trigger'::regtype, 'internal'::regtype)
		   and not exists (select from unnest(p.proargtypes) a where a in ('internal'::regtype, 'anyelement'::regtype, 'anyarray'::regtype))
		   and p.provolatile <> 'i' and has_function_privilege(p.oid, 'execute')
		   and p.proname ~ $1
		 order by 1`, termsOwnerFunctionName.String())
	if err != nil {
		t.Fatalf("list the functions the caller may execute: %v", err)
	}
	var functions []termsOwnerFunction
	for rows.Next() {
		var function termsOwnerFunction
		if err := rows.Scan(&function.signature, &function.name, &function.types); err != nil {
			t.Fatal(err)
		}
		functions = append(functions, function)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(functions) == 0 {
		t.Fatal("UNKNOWN: the catalogue lists no function the caller may execute whose name speaks of counts, terms or words")
	}

	const nowhere = "zentharpel"
	tells := func(function termsOwnerFunction, word string) (bool, bool) {
		heldCalls, nowhereCalls := termsOwnerCalls(function, word, argument), termsOwnerCalls(function, nowhere, argument)
		differs := false
		for index := range heldCalls {
			first, second := termsOwnerAnswer(readCtx, tx, heldCalls[index], word), termsOwnerAnswer(readCtx, tx, nowhereCalls[index], nowhere)
			again, secondAgain := termsOwnerAnswer(readCtx, tx, heldCalls[index], word), termsOwnerAnswer(readCtx, tx, nowhereCalls[index], nowhere)
			if first != again || second != secondAgain {
				return false, true
			}
			if first != second {
				differs = true
			}
		}
		return differs, false
	}
	var reached []string
	for _, function := range functions {
		if differs, unstable := tells(function, "quillfrond"); unstable {
			t.Logf("%s answers two calls with one word differently; it is not judged", function.signature)
			continue
		} else if differs {
			reached = append(reached, function.signature)
		}
		for word, where := range map[string]string{"vexmarrow": "an author-only comment of HOME", "marrowfen": "an issue of PRIV"} {
			if differs, _ := tells(function, word); differs {
				t.Errorf("dispatch_app may execute %s, and it answers for a word that stands only in %s otherwise than for a word that stands nowhere", function.signature, where)
			}
		}
	}
	t.Logf("called %d functions; the visible word reached %v", len(functions), reached)
	if len(reached) == 0 {
		t.Error("no function answers for the word of an issue of HOME otherwise than for a word that stands nowhere: the calls do not reach what is stored, so this test cannot see a hidden word either")
	}
}

// TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule: each route whose handler reaches the terms
// step declares the rule it runs under, and no other route does.
func TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	declared := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(served) {
		if slices.Contains(route.OwnerRules, store.OwnerWeighsRelatedTerms) {
			declared[route.Method+" "+route.Pattern] = true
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

// TestTheTermsStepCostsAsManyHiddenItemsAsItSubtracts measures the kept-count read of a reader of HOME
// beside 0, 1,000 and 10,000 author-only comments of another author, for that reader, for the author,
// who sees them all, and for the server's own viewer, whose read holds no subtraction. It logs each
// plan and the fastest of five runs, and holds every read of search_items to an index.
func TestTheTermsStepCostsAsManyHiddenItemsAsItSubtracts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	parent := rig.Issue(t, home, "Harbour ledger parent", nil)
	for _, title := range []string{"Lantern beacon rota", "Lantern beacon logbook", "Keeper lantern logbook"} {
		rig.Issue(t, home, title, nil)
	}
	rig.MakePrivate(t)
	lexemes := []string{"lantern", "beacon", "keeper", "rota", "logbook", "vexmarrow"}
	readers := map[string]func() (model.Viewer, model.Actor){
		"the other reader": func() (model.Viewer, model.Actor) {
			return termsOwnerViewer(t, rig, termsOwnerOutsider), model.Actor{Kind: "user", ID: termsOwnerOutsider}
		},
		"the author": func() (model.Viewer, model.Actor) {
			return termsOwnerViewer(t, rig, termsOwnerAuthor), model.Actor{Kind: "user", ID: termsOwnerAuthor}
		},
		"the server": func() (model.Viewer, model.Actor) { return apitest.EveryProjectViewer, model.Actor{} },
	}
	seeded := 0
	for _, size := range []int{0, 1000, 10000} {
		if size > seeded {
			apitest.SeedExec(t, rig.Database, "seed author-only comments", `
				with made as (
					insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
					select g.id, $1, jsonb_build_object('kind', 'user', 'id', $2::text), 'A note on vexmarrow number ' || g.n, 'comment', g.id::text, now()
					  from (select gen_random_uuid() as id, n from generate_series($3::int + 1, $4::int) n) g
					returning id
				)
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				select 'comment', m.id::text, 'comment', 'author', 'live', '{}'::jsonb, now(), jsonb_build_object('kind', 'user', 'id', $2::text), $6::bigint, $5
				  from made m`, parent, termsOwnerAuthor, seeded, size, home, graphstore.NoEvent)
			seeded = size
		}
		termsOwnerSettle(t, rig, false)
		apitest.SeedExec(t, rig.Database, "analyze the seeded tables", `analyze comments, graph_nodes, search_items`)
		for _, name := range slices.Sorted(maps.Keys(readers)) {
			viewer, who := readers[name]()
			var fastest time.Duration
			for range 5 {
				start := time.Now()
				termsOwnerCounts(t, rig, viewer, who, lexemes)
				if took := time.Since(start); fastest == 0 || took < fastest {
					fastest = took
				}
			}
			var mu sync.Mutex
			var plans []string
			explained := apitest.ExplainedStore(t, ctx, rig.Database, func(_ *pgconn.PgConn, notice *pgconn.Notice) {
				if strings.HasPrefix(notice.Message, "duration: ") && strings.Contains(notice.Message, "changed (lexeme, delta)") {
					mu.Lock()
					plans = append(plans, notice.Message)
					mu.Unlock()
				}
			}, "set auto_explain.log_format = text", "set auto_explain.log_buffers = on", "set auto_explain.log_timing = on")
			if _, _, err := core.ReadRelatedTermCountsForTest(ctx, explained.Pool, home, lexemes, core.RelatedExclusionForTest{}, who, viewer); err != nil {
				t.Fatalf("count beside %d hidden items as %s on the explained connection: %v", size, name, err)
			}
			mu.Lock()
			reported := slices.Clone(plans)
			mu.Unlock()
			if len(reported) != 1 {
				t.Fatalf("beside %d hidden items the read of %s reported %d plans of the kept-count statement, want 1", size, name, len(reported))
			}
			lines := strings.Split(reported[0], "\n")
			kept := []string{lines[0]}
			for index, line := range lines {
				if strings.Contains(line, "(cost=") || strings.Contains(line, "(actual ") {
					kept = append(kept, lines[index:]...)
					break
				}
			}
			plan := strings.Join(kept, "\n")
			t.Logf("%d hidden items, %s: fastest of five reads %s\n%s", size, name, fastest, plan)
			if strings.Contains(plan, "Seq Scan on search_items") {
				t.Errorf("beside %d hidden items the read of %s scans search_items whole:\n%s", size, name, plan)
			}
		}
	}
}
