package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func pathWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	file := func(project string, titles ...string) {
		createInteractionIssue(t, handler, project, titles[0], "Routine upkeep of the "+strings.ToLower(titles[0])+".")
		for _, title := range titles[1:] {
			createProjectIssue(t, handler, project, title, "Routine upkeep of the "+strings.ToLower(title)+".")
		}
	}
	file("BIG", "Sextant calibration", "Orrery gears", "Chronometer winding", "Theodolite tripod", "Barometer seal",
		"Gyroscope bearing", "Planimeter wheel", "Hygrometer hair", "Pantograph arm", "Anemometer cups", "Quadrant arc",
		"Odometer cable", "Plumb bob line")
	file("MID", "Astrolabe rete", "Armillary ring", "Telescope mount", "Micrometer screw")
	file("SMALL", "Abacus frame")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, context.Background(), database)
	return database
}

func pathSearch(project string, projects ...string) searchroutes.SearchParameters {
	return searchroutes.SearchParameters{Text: "sextant", Project: project, Projects: projects, Viewer: model.Viewer{All: true}}
}

func projectShares(t *testing.T, database *store.Store) map[string]float64 {
	t.Helper()
	shares := map[string]float64{}
	for _, project := range []string{"BIG", "MID", "SMALL"} {
		var share float64
		if err := database.Pool.QueryRow(context.Background(), searchBM25ProjectShares, []string{project}).Scan(&share); err != nil {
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
	if shares["BIG"] < searchBM25WideShare || shares["MID"] < searchBM25WideShare || shares["SMALL"] <= 0 || shares["SMALL"] >= searchBM25WideShare {
		t.Fatalf("the fixture's shares are %v, want BIG and MID at %v or more and SMALL under it", shares, searchBM25WideShare)
	}
	for _, row := range []struct {
		name       string
		parameters searchroutes.SearchParameters
		want       searchroutes.SearchBM25Path
	}{
		{"every project", pathSearch(""), searchroutes.SearchBM25Wide},
		{"BIG", pathSearch("BIG"), searchroutes.SearchBM25Wide},
		{"MID", pathSearch("MID"), searchroutes.SearchBM25Wide},
		{"SMALL", pathSearch("SMALL"), searchroutes.SearchBM25Narrow},
		{"SMALL and BIG", pathSearch("", "SMALL", "BIG"), searchroutes.SearchBM25Wide},
		{"SMALL and a project with no items", pathSearch("", "SMALL", "NONE"), searchroutes.SearchBM25Narrow},
	} {
		if got := searchPathOf(t, database, row.parameters); got != row.want {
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
	if got := searchPathOf(t, database, pathSearch("BIG")); got != searchroutes.SearchBM25Narrow {
		t.Errorf("with no statistics a search of BIG reads on path %d, want narrow (%d)", got, searchroutes.SearchBM25Narrow)
	}
	if got := searchPathOf(t, database, pathSearch("")); got != searchroutes.SearchBM25Wide {
		t.Errorf("with no statistics a search of every project reads on path %d, want wide (%d)", got, searchroutes.SearchBM25Wide)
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
	if shares["BIG"] < searchBM25WideShare {
		t.Fatalf("the fixture's shares are %v, want BIG at %v or more, so only a narrowing past the share reads it narrow", shares, searchBM25WideShare)
	}
	since, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	full := model.Viewer{Person: "alice@example.com", Open: true, Sees: []string{"BIG", "MID", "SMALL"}}
	restricted := model.Viewer{Person: "bob@example.com", Restricted: true, Sees: []string{"SMALL"}}
	seesBig := model.Viewer{Person: "bob@example.com", Restricted: true, Sees: []string{"BIG"}}
	issues, _ := parseSearchKinds([]string{"issue"})
	with := func(parameters searchroutes.SearchParameters, change func(*searchroutes.SearchParameters)) searchroutes.SearchParameters {
		change(&parameters)
		return parameters
	}
	for _, row := range []struct {
		name       string
		parameters searchroutes.SearchParameters
		want       searchroutes.SearchBM25Path
	}{
		{"every project", pathSearch(""), searchroutes.SearchBM25Wide},
		{"every project, for a full member", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Viewer = full }), searchroutes.SearchBM25Wide},
		{"every project, of issues alone", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Kinds = issues }), searchroutes.SearchBM25Wide},
		{"BIG", pathSearch("BIG"), searchroutes.SearchBM25Wide},
		{"BIG, for a restricted member who sees it", with(pathSearch("BIG"), func(p *searchroutes.SearchParameters) { p.Viewer = seesBig }), searchroutes.SearchBM25Wide},
		{"every project, by an author", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Author = "alice" }), searchroutes.SearchBM25Narrow},
		{"every project, of an issue status", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Status = "triage" }), searchroutes.SearchBM25Narrow},
		{"every project, since a time", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Since = &since }), searchroutes.SearchBM25Narrow},
		{"every project, until a time", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Until = &until }), searchroutes.SearchBM25Narrow},
		{"every project, a query with a condition", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Text = "sextant -orrery" }), searchroutes.SearchBM25Narrow},
		{"every project, for a restricted member", with(pathSearch(""), func(p *searchroutes.SearchParameters) { p.Viewer = restricted }), searchroutes.SearchBM25Narrow},
		{"BIG, by an author", with(pathSearch("BIG"), func(p *searchroutes.SearchParameters) { p.Author = "alice" }), searchroutes.SearchBM25Narrow},
		{"BIG, a query with a condition", with(pathSearch("BIG"), func(p *searchroutes.SearchParameters) { p.Text = `"sextant calibration"` }), searchroutes.SearchBM25Narrow},
		{"BIG, for a restricted member who sees only SMALL", with(pathSearch("BIG"), func(p *searchroutes.SearchParameters) { p.Viewer = restricted }), searchroutes.SearchBM25Narrow},
		{"BIG and MID, for a restricted member who sees only SMALL", with(pathSearch("", "BIG", "MID"), func(p *searchroutes.SearchParameters) { p.Viewer = restricted }), searchroutes.SearchBM25Narrow},
		{"BIG and SMALL, for a restricted member who sees only BIG", with(pathSearch("", "BIG", "SMALL"), func(p *searchroutes.SearchParameters) { p.Viewer = seesBig }), searchroutes.SearchBM25Wide},
	} {
		if got := searchPathOf(t, database, row.parameters); got != row.want {
			t.Errorf("a search of %s reads on path %d, want %d (shares %v)", row.name, got, row.want, shares)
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
			parameters.Viewer = viewer
			readable := parameters.ReadableProjects()
			for _, project := range readable {
				if !access.ViewerReads(viewer, project) || !slices.Contains(named, project) {
					t.Errorf("%s searching %v: readableProjects holds %q, which it may not read or did not name", viewerName, named, project)
				}
			}
			if len(named) > 1 {
				want := readable
				if len(want) == 0 {
					want = named
				}
				if bound := parameters.ProjectArgument().([]string); !slices.Equal(bound, want) {
					t.Errorf("%s searching %v: the read binds %v, want %v (its readable projects %v)", viewerName, named, bound, want, readable)
				}
			}
			share, want := 0.0, searchroutes.SearchBM25Narrow
			for _, project := range readable {
				share += shares[project]
			}
			if share >= searchBM25WideShare {
				want = searchroutes.SearchBM25Wide
			}
			if got := searchPathOf(t, database, parameters); got != want {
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
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchroutes.SearchBM25Index })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", searchroutes.SearchBM25Index)
	}
	for _, parameters := range []searchroutes.SearchParameters{pathSearch(""), pathSearch("BIG")} {
		if got := searchPathOf(t, database, parameters); got != searchroutes.SearchBM25Wide {
			t.Fatalf("control: with %s built a search of %q reads on path %d, want wide (%d)", searchroutes.SearchBM25Index, parameters.Project, got, searchroutes.SearchBM25Wide)
		}
		parameters.MissingIndexes = store.SearchIndexSet(1) << at
		if got := searchPathOf(t, database, parameters); got != searchroutes.SearchBM25Narrow {
			t.Errorf("with %s missing a search of %q reads on path %d, want narrow (%d)", searchroutes.SearchBM25Index, parameters.Project, got, searchroutes.SearchBM25Narrow)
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
	path, err := searchBM25PathFor(ctx, tx, pathSearch("BIG"), searchroutes.SearchEngine{Ranked: "sextant"})
	if err != nil {
		t.Fatal(err)
	}
	if path != searchroutes.SearchBM25Wide {
		t.Errorf("with path_shadow first on search_path a search of BIG reads on path %d, want wide (%d): its share was read in another schema", path, searchroutes.SearchBM25Wide)
	}
}

func TestTheWideReadAnswersAKindWhoseOwnIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "WIDEMISS")
	dropSearchIndex(t, w.database, searchroutes.SearchBM25KindIndex("comment"))
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	comments, _ := parseSearchKinds([]string{"comment"})
	parameters := searchroutes.SearchParameters{Text: "orrery", Kinds: comments, Limit: searchroutes.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer, MissingIndexes: missing}
	drainSearchItems(t, ctx, w.database)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatalf("the read of comments with %s missing: %v", searchroutes.SearchBM25KindIndex("comment"), err)
	}
	if body, _ := bm25ReadLists(read, w.comment); !body {
		t.Errorf("the read of comments with %s missing answered %v %v, want the comment %s in its body list",
			searchroutes.SearchBM25KindIndex("comment"), read.lists, read.ids, w.comment)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWideReadTestsEachRowsKindFirst(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "KINDFIRST")
	ctx := context.Background()
	parameters := searchroutes.SearchParameters{Text: "orrery", Limit: searchroutes.SearchDefaultLimit, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}
	plan := explainBM25Read(t, ctx, w.database, "explain (format json) ", bm25ReadOn(parameters, searchroutes.SearchBM25Wide), searchroutes.SearchBM25Wide, parameters)
	var first []string
	for _, read := range searchItemsReads(sqltest.NewSearchPlanTree(t, plan)) {
		if read.Type != "Index Scan" || read.Index != searchroutes.SearchBM25Index || !strings.Contains(read.OrderBy, "<@>") {
			continue
		}
		kind, rest, ok := strings.Cut(strings.TrimLeft(read.Filter, "("), "'::text) IS TRUE)")
		kind, named := strings.CutPrefix(strings.TrimPrefix(kind, "s."), "kind = '")
		if !ok || !named || strings.Contains(kind, "'") || !strings.HasPrefix(rest, " AND ") {
			t.Errorf("a scan of %s is filtered by %q, want its kind's test, (s.kind = '...') IS TRUE, first", searchroutes.SearchBM25Index, read.Filter)
			continue
		}
		first = append(first, kind)
	}
	slices.Sort(first)
	if want := slices.Sorted(slices.Values(searchroutes.SearchIndexedKinds[:])); !slices.Equal(first, want) {
		t.Errorf("the wide read's scans of %s test the kinds %v first, want one scan of each of %v:\n%s",
			searchroutes.SearchBM25Index, first, want, explaintest.Outline(t, plan))
	}
}
