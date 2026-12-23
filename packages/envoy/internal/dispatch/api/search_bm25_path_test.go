package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// pathWorld is a fixture of three projects whose shares of search_items differ: BIG holds most of
// them, MID about a fifth, and SMALL one issue, about a twentieth.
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

// pathSearch is a search of sextant of project, or of projects where it names them.
func pathSearch(project string, projects ...string) searchParameters {
	return searchParameters{text: "sextant", project: project, projects: projects, viewer: model.Viewer{All: true}}
}

// projectShares is each project's share of search_items as the statistics hold it
// (searchBM25ProjectShares), which a failure prints.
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

// A search's bm25 read takes the wide path for every project and for projects that hold
// searchBM25WideShare of search_items or more, and the narrow path for smaller projects, by the
// share of search_items.project_key Postgres's statistics give each project (searchBM25PathFor):
// BIG holds most of the fixture's items, MID about a fifth and SMALL about a twentieth, MID over
// the share and SMALL under it.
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
		parameters searchParameters
		want       searchBM25Path
	}{
		{"every project", pathSearch(""), searchBM25Wide},
		{"BIG", pathSearch("BIG"), searchBM25Wide},
		{"MID", pathSearch("MID"), searchBM25Wide},
		{"SMALL", pathSearch("SMALL"), searchBM25Narrow},
		{"SMALL and BIG", pathSearch("", "SMALL", "BIG"), searchBM25Wide},
		{"SMALL and a project with no items", pathSearch("", "SMALL", "NONE"), searchBM25Narrow},
	} {
		if got := searchPathOf(t, database, row.parameters); got != row.want {
			t.Errorf("a search of %s reads on path %s, want %s (shares %v)", row.name, got, row.want, shares)
		}
	}
}

// Where search_items has no statistics yet, as before its first ANALYZE, a project reads as no
// share and its search reads narrow, whose rows are the read's before the wide path; a search of
// every project still reads wide. The control is the same fixture once analyzed, where BIG's search
// reads wide (TestASearchReadsWideOverProjectsOfTheWideShareAndNarrowOverSmallerOnes).
// If this test fails because it is brittle, delete it.
func TestASearchOfAProjectReadsNarrowWhileSearchItemsHasNoStatistics(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if shares := projectShares(t, database); shares["BIG"] != 0 {
		t.Fatalf("the fixture's shares are %v before any ANALYZE, want none: autovacuum analyzed search_items", shares)
	}
	if got := searchPathOf(t, database, pathSearch("BIG")); got != searchBM25Narrow {
		t.Errorf("with no statistics a search of BIG reads on path %d, want narrow (%d)", got, searchBM25Narrow)
	}
	if got := searchPathOf(t, database, pathSearch("")); got != searchBM25Wide {
		t.Errorf("with no statistics a search of every project reads on path %d, want wide (%d)", got, searchBM25Wide)
	}
}

// A search that narrows by more than its projects reads narrow, whatever share of search_items its
// projects hold (searchBM25PathFor): the wide path's scan of a kind walks every kind's postings of
// the query's words, and pg_textsearch 1.5.1 tests each narrowing on the rows the scan hands back,
// so a narrowing that keeps few of them drives the scan deep. The share is the only narrowing the
// path reads, so a search takes the wide path only where its projects are its one strong narrowing:
// it names no author, issue status, date window or condition (an operator query's); it is no
// restricted member's search of every project, whose label names every project while the owner
// tests keep only the few that member sees; and its caller can read one of the projects it names,
// since otherwise no row passes the access tests and every kind's wide scan would walk its words'
// postings to the end. The rows that stay wide: every project for the server's viewer, for a full
// member and with a kind named; BIG; BIG for a restricted member who sees it, whose label holds the
// scan to BIG; and BIG and SMALL for that member, whose readable project is BIG.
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
	with := func(parameters searchParameters, change func(*searchParameters)) searchParameters {
		change(&parameters)
		return parameters
	}
	for _, row := range []struct {
		name       string
		parameters searchParameters
		want       searchBM25Path
	}{
		{"every project", pathSearch(""), searchBM25Wide},
		{"every project, for a full member", with(pathSearch(""), func(p *searchParameters) { p.viewer = full }), searchBM25Wide},
		{"every project, of issues alone", with(pathSearch(""), func(p *searchParameters) { p.kinds = issues }), searchBM25Wide},
		{"BIG", pathSearch("BIG"), searchBM25Wide},
		{"BIG, for a restricted member who sees it", with(pathSearch("BIG"), func(p *searchParameters) { p.viewer = seesBig }), searchBM25Wide},
		{"every project, by an author", with(pathSearch(""), func(p *searchParameters) { p.author = "alice" }), searchBM25Narrow},
		{"every project, of an issue status", with(pathSearch(""), func(p *searchParameters) { p.status = "triage" }), searchBM25Narrow},
		{"every project, since a time", with(pathSearch(""), func(p *searchParameters) { p.since = &since }), searchBM25Narrow},
		{"every project, until a time", with(pathSearch(""), func(p *searchParameters) { p.until = &until }), searchBM25Narrow},
		{"every project, a query with a condition", with(pathSearch(""), func(p *searchParameters) { p.text = "sextant -orrery" }), searchBM25Narrow},
		{"every project, for a restricted member", with(pathSearch(""), func(p *searchParameters) { p.viewer = restricted }), searchBM25Narrow},
		{"BIG, by an author", with(pathSearch("BIG"), func(p *searchParameters) { p.author = "alice" }), searchBM25Narrow},
		{"BIG, a query with a condition", with(pathSearch("BIG"), func(p *searchParameters) { p.text = `"sextant calibration"` }), searchBM25Narrow},
		{"BIG, for a restricted member who sees only SMALL", with(pathSearch("BIG"), func(p *searchParameters) { p.viewer = restricted }), searchBM25Narrow},
		{"BIG and MID, for a restricted member who sees only SMALL", with(pathSearch("", "BIG", "MID"), func(p *searchParameters) { p.viewer = restricted }), searchBM25Narrow},
		{"BIG and SMALL, for a restricted member who sees only BIG", with(pathSearch("", "BIG", "SMALL"), func(p *searchParameters) { p.viewer = seesBig }), searchBM25Wide},
	} {
		if got := searchPathOf(t, database, row.parameters); got != row.want {
			t.Errorf("a search of %s reads on path %d, want %d (shares %v)", row.name, got, row.want, shares)
		}
	}
}

// The read binds, and its path reads the share of, the same projects: the ones the search names
// that its caller may read (searchParameters.readableProjects). For each caller and each set of
// named projects, the list a search of several binds ($2, projectArgument) is that set where it is
// not empty and the named list where it is, and the path is wide exactly where that set's share of
// search_items reaches searchBM25WideShare - narrow where it is empty, and narrow where only SMALL
// is readable even when BIG or MID, which hold more, is named.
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
			parameters.viewer = viewer
			readable := parameters.readableProjects()
			for _, project := range readable {
				if !viewerReads(viewer, project) || !slices.Contains(named, project) {
					t.Errorf("%s searching %v: readableProjects holds %q, which it may not read or did not name", viewerName, named, project)
				}
			}
			if len(named) > 1 {
				want := readable
				if len(want) == 0 {
					want = named
				}
				if bound := parameters.projectArgument().([]string); !slices.Equal(bound, want) {
					t.Errorf("%s searching %v: the read binds %v, want %v (its readable projects %v)", viewerName, named, bound, want, readable)
				}
			}
			share, want := 0.0, searchBM25Narrow
			for _, project := range readable {
				share += shares[project]
			}
			if share >= searchBM25WideShare {
				want = searchBM25Wide
			}
			if got := searchPathOf(t, database, parameters); got != want {
				t.Errorf("%s searching %v, of which it reads %v (share %v), reads on path %s, want %s", viewerName, named, readable, share, got, want)
			}
		}
	}
}

// While the index over every kind is missing, every search reads narrow: each kind's scan then
// reads the kind's own index on either path (searchBM25BodyScan), so the path the read names, as
// a search's record does (searchStep.Path), is the narrow one it took. The control is the same
// searches with that index built, which read wide.
// If this test fails because it is brittle, delete it.
func TestASearchReadsNarrowWhileTheIndexOverEveryKindIsMissing(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchBM25Index })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", searchBM25Index)
	}
	for _, parameters := range []searchParameters{pathSearch(""), pathSearch("BIG")} {
		if got := searchPathOf(t, database, parameters); got != searchBM25Wide {
			t.Fatalf("control: with %s built a search of %q reads on path %d, want wide (%d)", searchBM25Index, parameters.project, got, searchBM25Wide)
		}
		parameters.missingIndexes = store.SearchIndexSet(1) << at
		if got := searchPathOf(t, database, parameters); got != searchBM25Narrow {
			t.Errorf("with %s missing a search of %q reads on path %d, want narrow (%d)", searchBM25Index, parameters.project, got, searchBM25Narrow)
		}
	}
}

// The share is read from the statistics of the search_items the read names, the table
// 'search_items'::regclass resolves to, and not of a table of that name in current_schema(): with
// a schema that holds no search_items first on search_path, current_schema() is that schema, and a
// search of BIG still reads its share and the wide path.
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
	path, err := searchBM25PathFor(ctx, tx, pathSearch("BIG"), searchEngine{ranked: "sextant"})
	if err != nil {
		t.Fatal(err)
	}
	if path != searchBM25Wide {
		t.Errorf("with path_shadow first on search_path a search of BIG reads on path %d, want wide (%d): its share was read in another schema", path, searchBM25Wide)
	}
}

// The wide read binds the name query wherever its own text names it: with a kind's own index
// missing it still scans the index over every kind for that kind, so a search of comments alone
// has a body scan there, and with it the grouping's title select, which names the name query,
// where the narrow read of the same search has no scan and names none. The read answers the
// world's comment through the index over every kind.
func TestTheWideReadAnswersAKindWhoseOwnIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "WIDEMISS")
	dropSearchIndex(t, w.database, searchBM25KindIndex("comment"))
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	comments, _ := parseSearchKinds([]string{"comment"})
	parameters := searchParameters{text: "orrery", kinds: comments, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
	drainSearchItems(t, ctx, w.database)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatalf("the read of comments with %s missing: %v", searchBM25KindIndex("comment"), err)
	}
	if body, _ := bm25ReadLists(read, w.comment); !body {
		t.Errorf("the read of comments with %s missing answered %v %v, want the comment %s in its body list",
			searchBM25KindIndex("comment"), read.lists, read.ids, w.comment)
	}
}

// The wide read's scan of each kind tests the row's kind first, written `(s.kind = 'X') is true` as
// searchBM25Label writes the label: Postgres takes a bare `s.kind = 'X'` as an equivalence class
// and adds it back after the scan's other tests, behind the test of the row's vector, which reads
// the vector. Written so, a row of another kind, most of what a rare kind's scan hands back, costs
// the scan one comparison of a column of its row.
// If this test fails because it is brittle, delete it.
func TestTheWideReadTestsEachRowsKindFirst(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "KINDFIRST")
	ctx := context.Background()
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	plan := explainBM25Read(t, ctx, w.database, "explain (format json) ", bm25ReadOn(parameters, searchBM25Wide), searchBM25Wide, parameters)
	var first []string
	for _, read := range searchItemsReads(newSearchPlanTree(t, plan)) {
		if read.Type != "Index Scan" || read.Index != searchBM25Index || !strings.Contains(read.OrderBy, "<@>") {
			continue
		}
		kind, rest, ok := strings.Cut(strings.TrimLeft(read.Filter, "("), "'::text) IS TRUE)")
		kind, named := strings.CutPrefix(strings.TrimPrefix(kind, "s."), "kind = '")
		if !ok || !named || strings.Contains(kind, "'") || !strings.HasPrefix(rest, " AND ") {
			t.Errorf("a scan of %s is filtered by %q, want its kind's test, (s.kind = '...') IS TRUE, first", searchBM25Index, read.Filter)
			continue
		}
		first = append(first, kind)
	}
	slices.Sort(first)
	if want := slices.Sorted(slices.Values(searchIndexedKinds[:])); !slices.Equal(first, want) {
		t.Errorf("the wide read's scans of %s test the kinds %v first, want one scan of each of %v:\n%s",
			searchBM25Index, first, want, explaintest.Outline(t, plan))
	}
}
