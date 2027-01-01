//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func pathWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	file := func(project string, titles ...string) {
		apitest.CreateInteractionIssue(t, handler, project, titles[0], "Routine upkeep of the "+strings.ToLower(titles[0])+".")
		for _, title := range titles[1:] {
			testserver.CreateProjectIssue(t, handler, project, title, "Routine upkeep of the "+strings.ToLower(title)+".")
		}
	}
	file("BIG", "Sextant calibration", "Orrery gears", "Chronometer winding", "Theodolite tripod", "Barometer seal",
		"Gyroscope bearing", "Planimeter wheel", "Hygrometer hair", "Pantograph arm", "Anemometer cups", "Quadrant arc",
		"Odometer cable", "Plumb bob line")
	file("MID", "Astrolabe rete", "Armillary ring", "Telescope mount", "Micrometer screw")
	file("SMALL", "Abacus frame")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, context.Background(), database)
	return database
}

func pathSearch(project string, projects ...string) searchkit.SearchParametersForTest {
	return *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "sextant", Project: project, Projects: projects, Viewer: model.Viewer{All: true}})
}

func projectShares(t *testing.T, database *store.Store) map[string]float64 {
	t.Helper()
	shares := map[string]float64{}
	for _, project := range []string{"BIG", "MID", "SMALL"} {
		var share float64
		if err := database.Pool.QueryRow(context.Background(), searchkit.SearchBM25ProjectSharesForTest, []string{project}).Scan(&share); err != nil {
			t.Fatal(err)
		}
		shares[project] = share
	}
	return shares
}

// If this test fails because it is brittle, delete it.
func TestASearchReadsWideOverProjectsOfTheWideShareAndNarrowOverSmallerOnes(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	shares := projectShares(t, database)
	if shares["BIG"] < searchkit.SearchBM25WideShareForTest || shares["MID"] < searchkit.SearchBM25WideShareForTest || shares["SMALL"] <= 0 || shares["SMALL"] >= searchkit.SearchBM25WideShareForTest {
		t.Fatalf("the fixture's shares are %v, want BIG and MID at %v or more and SMALL under it", shares, searchkit.SearchBM25WideShareForTest)
	}
	for _, row := range []struct {
		name       string
		parameters searchkit.SearchParametersForTest
		want       searchkit.SearchBM25PathForTest
	}{
		{"every project", pathSearch(""), searchkit.SearchBM25WideForTest},
		{"BIG", pathSearch("BIG"), searchkit.SearchBM25WideForTest},
		{"MID", pathSearch("MID"), searchkit.SearchBM25WideForTest},
		{"SMALL", pathSearch("SMALL"), searchkit.SearchBM25NarrowForTest},
		{"SMALL and BIG", pathSearch("", "SMALL", "BIG"), searchkit.SearchBM25WideForTest},
		{"SMALL and a project with no items", pathSearch("", "SMALL", "NONE"), searchkit.SearchBM25NarrowForTest},
	} {
		if got := testserver.SearchPathOf(t, database, row.parameters); got != row.want {
			t.Errorf("a search of %s reads on path %s, want %s (shares %v)", row.name, got, row.want, shares)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchOfAProjectReadsNarrowWhileSearchItemsHasNoStatistics(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if shares := projectShares(t, database); shares["BIG"] != 0 {
		t.Fatalf("the fixture's shares are %v before any ANALYZE, want none: autovacuum analyzed search_items", shares)
	}
	if got := testserver.SearchPathOf(t, database, pathSearch("BIG")); got != searchkit.SearchBM25NarrowForTest {
		t.Errorf("with no statistics a search of BIG reads on path %d, want narrow (%d)", got, searchkit.SearchBM25NarrowForTest)
	}
	if got := testserver.SearchPathOf(t, database, pathSearch("")); got != searchkit.SearchBM25WideForTest {
		t.Errorf("with no statistics a search of every project reads on path %d, want wide (%d)", got, searchkit.SearchBM25WideForTest)
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchNarrowedByMoreThanItsProjectsReadsNarrow(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	shares := projectShares(t, database)
	if shares["BIG"] < searchkit.SearchBM25WideShareForTest {
		t.Fatalf("the fixture's shares are %v, want BIG at %v or more, so only a narrowing past the share reads it narrow", shares, searchkit.SearchBM25WideShareForTest)
	}
	since, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	full := model.Viewer{Person: "alice@example.com", Open: true, Sees: []string{"BIG", "MID", "SMALL"}}
	restricted := model.Viewer{Person: "bob@example.com", Restricted: true, Sees: []string{"SMALL"}}
	seesBig := model.Viewer{Person: "bob@example.com", Restricted: true, Sees: []string{"BIG"}}
	issues, _ := search.ParseSearchKindsForTest([]string{"issue"})
	with := func(parameters searchkit.SearchParametersForTest, change func(*searchkit.SearchParametersForTest)) searchkit.SearchParametersForTest {
		change(&parameters)
		return parameters
	}
	for _, row := range []struct {
		name       string
		parameters searchkit.SearchParametersForTest
		want       searchkit.SearchBM25PathForTest
	}{
		{"every project", pathSearch(""), searchkit.SearchBM25WideForTest},
		{"every project, for a full member", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = full }), searchkit.SearchBM25WideForTest},
		{"every project, of issues alone", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersKindsForTest(p)) = issues }), searchkit.SearchBM25WideForTest},
		{"BIG", pathSearch("BIG"), searchkit.SearchBM25WideForTest},
		{"BIG, for a restricted member who sees it", with(pathSearch("BIG"), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = seesBig }), searchkit.SearchBM25WideForTest},
		{"every project, by an author", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersAuthorForTest(p)) = "alice" }), searchkit.SearchBM25AuthorForTest},
		{"every project, of an issue status", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersStatusForTest(p)) = "triage" }), searchkit.SearchBM25NarrowForTest},
		{"every project, since a time", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersSinceForTest(p)) = &since }), searchkit.SearchBM25NarrowForTest},
		{"every project, until a time", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersUntilForTest(p)) = &until }), searchkit.SearchBM25NarrowForTest},
		{"every project, a query with a condition", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) {
			(*searchkit.SearchParametersTextForTest(p)) = "sextant -orrery"
		}), searchkit.SearchBM25NarrowForTest},
		{"every project, for a restricted member", with(pathSearch(""), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = restricted }), searchkit.SearchBM25NarrowForTest},
		{"BIG, by an author", with(pathSearch("BIG"), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersAuthorForTest(p)) = "alice" }), searchkit.SearchBM25AuthorForTest},
		{"BIG, a query with a condition", with(pathSearch("BIG"), func(p *searchkit.SearchParametersForTest) {
			(*searchkit.SearchParametersTextForTest(p)) = `"sextant calibration"`
		}), searchkit.SearchBM25NarrowForTest},
		{"BIG, for a restricted member who sees only SMALL", with(pathSearch("BIG"), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = restricted }), searchkit.SearchBM25NarrowForTest},
		{"BIG and MID, for a restricted member who sees only SMALL", with(pathSearch("", "BIG", "MID"), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = restricted }), searchkit.SearchBM25NarrowForTest},
		{"BIG and SMALL, for a restricted member who sees only BIG", with(pathSearch("", "BIG", "SMALL"), func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersViewerForTest(p)) = seesBig }), searchkit.SearchBM25WideForTest},
	} {
		for _, lists := range []core.SearchKeywordListsForTest{kindLists, oneList} {
			parameters := row.parameters
			*searchkit.SearchParametersListsForTest(&parameters), *searchkit.SearchParametersWideRowsForTest(&parameters) = lists, 1
			if got := testserver.SearchPathOf(t, database, parameters); got != row.want {
				t.Errorf("a search of %s, on one list: %t, reads on path %d, want %d (shares %v)", row.name, lists == oneList, got, row.want, shares)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBM25ReadAndItsPathReadTheSameReadableProjects(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	shares := projectShares(t, database)
	viewers := map[string]model.Viewer{
		"the server":                         {All: true},
		"a full member":                      {Person: "alice@example.com", Open: true, Sees: []string{"BIG", "MID", "SMALL"}},
		"a restricted member who sees SMALL": {Person: "bob@example.com", Restricted: true, Sees: []string{"SMALL"}},
		"a restricted member who sees BIG":   {Person: "bob@example.com", Restricted: true, Sees: []string{"BIG"}},
		"a restricted member who sees none":  {Person: "bob@example.com", Restricted: true},
	}
	for viewerName, viewer := range viewers {
		for _, named := range [][]string{{"BIG"}, {"BIG", "MID"}, {"BIG", "SMALL"}, {"MID", "SMALL"}} {
			parameters := pathSearch(named[0])
			if len(named) > 1 {
				parameters = pathSearch("", named...)
			}
			(*searchkit.SearchParametersViewerForTest(&parameters)) = viewer
			readable := searchkit.SearchParametersReadableProjectsForTest(parameters)
			for _, project := range readable {
				if !viewer.Reads(project) || !slices.Contains(named, project) {
					t.Errorf("%s searching %v: readableProjects holds %q, which it may not read or did not name", viewerName, named, project)
				}
			}
			if len(named) > 1 {
				want := readable
				if len(want) == 0 {
					want = named
				}
				if bound := searchkit.SearchParametersProjectArgumentForTest(parameters).([]string); !slices.Equal(bound, want) {
					t.Errorf("%s searching %v: the read binds %v, want %v (its readable projects %v)", viewerName, named, bound, want, readable)
				}
			}
			share, want := 0.0, searchkit.SearchBM25NarrowForTest
			for _, project := range readable {
				share += shares[project]
			}
			if share >= searchkit.SearchBM25WideShareForTest {
				want = searchkit.SearchBM25WideForTest
			}
			if got := testserver.SearchPathOf(t, database, parameters); got != want {
				t.Errorf("%s searching %v, of which it reads %v (share %v), reads on path %s, want %s", viewerName, named, readable, share, got, want)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchReadsNarrowWhileTheIndexOverEveryKindIsMissing(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(store.PresentSearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchkit.SearchBM25IndexForTest })
	if at < 0 {
		t.Fatalf("store.PresentSearchIndexes holds no %s", searchkit.SearchBM25IndexForTest)
	}
	for _, parameters := range []searchkit.SearchParametersForTest{pathSearch(""), pathSearch("BIG")} {
		if got := testserver.SearchPathOf(t, database, parameters); got != searchkit.SearchBM25WideForTest {
			t.Fatalf("control: with %s built a search of %q reads on path %d, want wide (%d)", searchkit.SearchBM25IndexForTest, (*searchkit.SearchParametersProjectForTest(&parameters)), got, searchkit.SearchBM25WideForTest)
		}
		(*searchkit.SearchParametersMissingIndexesForTest(&parameters)) = store.SearchIndexSet(1) << at
		if got := testserver.SearchPathOf(t, database, parameters); got != searchkit.SearchBM25NarrowForTest {
			t.Errorf("with %s missing a search of %q reads on path %d, want narrow (%d)", searchkit.SearchBM25IndexForTest, (*searchkit.SearchParametersProjectForTest(&parameters)), got, searchkit.SearchBM25NarrowForTest)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProjectShareIsReadForTheSearchItemsTheReadNames(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var schema string
	if err := tx.QueryRow(ctx, `select n.nspname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.oid = 'search_items'::regclass`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "create schema path_shadow; set local search_path = path_shadow, "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	var current string
	if err := tx.QueryRow(ctx, "select current_schema()").Scan(&current); err != nil || current != "path_shadow" {
		t.Fatalf("current_schema() is %q (%v), want path_shadow, which holds no search_items", current, err)
	}
	path, err := searchkit.SearchBM25PathForForTest(ctx, tx, pathSearch("BIG"), *searchkit.NewSearchEngineForTest(core.SearchEngineFieldsForTest{Ranked: "sextant"}), nil, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if path != searchkit.SearchBM25WideForTest {
		t.Errorf("with path_shadow first on search_path a search of BIG reads on path %d, want wide (%d): its share was read in another schema", path, searchkit.SearchBM25WideForTest)
	}
}

func TestTheWideReadAnswersAKindWhoseOwnIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "WIDEMISS")
	dropSearchIndex(t, w.database, searchkit.SearchBM25KindIndexForTest("comment"))
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Kinds: comments, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	apitest.DrainSearchItems(t, ctx, w.database)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBoundForTest)
	if err != nil {
		t.Fatalf("the read of comments with %s missing: %v", searchkit.SearchBM25KindIndexForTest("comment"), err)
	}
	if body, _ := bm25ReadLists(read, w.comment); !body {
		t.Errorf("the read of comments with %s missing answered %v %v, want the comment %s in its body list",
			searchkit.SearchBM25KindIndexForTest("comment"), searchkit.SearchBM25ReadListsForTest(&read), searchkit.SearchBM25ReadIdsForTest(&read), w.comment)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWideReadTestsEachRowsKindFirst(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "KINDFIRST")
	ctx := context.Background()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (format json) ", testserver.Bm25ReadOn(parameters, searchkit.SearchBM25WideForTest), searchkit.SearchBM25WideForTest, parameters)
	var first []string
	for _, read := range apitest.SearchItemsReads(apitest.NewSearchPlanTree(t, plan)) {
		if read.Type != "Index Scan" || read.Index != searchkit.SearchBM25IndexForTest || !strings.Contains(read.OrderBy, "<@>") {
			continue
		}
		kind, rest, ok := strings.Cut(strings.TrimLeft(read.Filter, "("), "'::text) IS TRUE)")
		kind, named := strings.CutPrefix(strings.TrimPrefix(kind, "s."), "kind = '")
		if !ok || !named || strings.Contains(kind, "'") || !strings.HasPrefix(rest, " AND ") {
			t.Errorf("a scan of %s is filtered by %q, want its kind's test, (s.kind = '...') IS TRUE, first", searchkit.SearchBM25IndexForTest, read.Filter)
			continue
		}
		first = append(first, kind)
	}
	slices.Sort(first)
	if want := slices.Sorted(slices.Values(searchkit.SearchIndexedKindsForTest[:])); !slices.Equal(first, want) {
		t.Errorf("the wide read's scans of %s test the kinds %v first, want one scan of each of %v:\n%s",
			searchkit.SearchBM25IndexForTest, first, want, explaintest.Outline(t, plan))
	}
}
