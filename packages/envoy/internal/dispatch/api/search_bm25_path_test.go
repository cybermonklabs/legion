package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func pathSearch(project string, projects ...string) searchParameters {
	return searchParameters{text: "sextant", project: project, projects: projects, viewer: model.Viewer{All: true}}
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

func TestTheSharedPassLimitUsesOnlyTheReadableProjectsShare(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	p := pathSearch("BIG")
	read := func(p searchParameters) (searchBM25Path, searchBM25Pass) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		path, limit, err := searchBM25PathFor(t.Context(), tx, p, searchEngine{ranked: "sextant"})
		if err != nil {
			t.Fatal(err)
		}
		return path, limit
	}
	if path, limit := read(pathSearch("")); path != searchBM25Wide || limit != (searchBM25Pass{scan: searchBM25PassScanned, take: searchBM25PassTaken}) {
		t.Errorf("every project: path=%s limit=%+v, want wide and the named scanned and taken limits", path, limit)
	}
	if path, limit := read(p); path != searchBM25Narrow || limit != (searchBM25Pass{}) {
		t.Errorf("no statistics: path=%s limit=%+v, want narrow and no shared pass", path, limit)
	}
	seedExec(t, database, "analyze scope shares", `analyze search_items`)
	var share float64
	if err := database.Pool.QueryRow(t.Context(), searchBM25ProjectShares, []string{"BIG"}).Scan(&share); err != nil {
		t.Fatal(err)
	}
	if path, limit := read(p); path != searchBM25Wide || limit.scan <= searchBM25PassScanned || limit.take >= limit.scan {
		t.Errorf("share %v: path=%s limit=%+v, want wide and a deeper scan that takes fewer rows", share, path, limit)
	}
	_, pass := read(p)
	statement, _ := p.bm25SharedRead(pass)
	for _, literal := range []string{
		fmt.Sprintf("limit %d) ranked_pass", pass.scan),
		fmt.Sprintf("ranked_pass limit %d", pass.take),
		fmt.Sprintf("pass.n = %d", pass.take),
	} {
		if !strings.Contains(statement, literal) {
			t.Errorf("the scoped shared statement omits %q for pass %+v", literal, pass)
		}
	}
	p.bm25PassLimits.cap = 1
	if path, limit := read(p); path != searchBM25Wide || limit.scan != 1 {
		t.Errorf("limit above cap: path=%s limit=%+v, want wide and a shared scan clamped to 1", path, limit)
	}
	seedExec(t, database, "omit projects outside the most common values", `alter table search_items alter column project_key set statistics 1; analyze search_items`)
	if err := database.Pool.QueryRow(t.Context(), searchBM25ProjectShares, []string{"MID"}).Scan(&share); err != nil {
		t.Fatal(err)
	}
	if share != 0 {
		t.Fatalf("MID's share is %v with one most-common value, want omitted", share)
	}
	if path, limit := read(pathSearch("MID")); path != searchBM25Narrow || limit != (searchBM25Pass{}) {
		t.Errorf("project outside the most-common values: path=%s limit=%+v, want narrow and no shared pass", path, limit)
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
	path, _, err := searchBM25PathFor(ctx, tx, pathSearch("BIG"), searchEngine{ranked: "sextant"})
	if err != nil {
		t.Fatal(err)
	}
	if path != searchBM25Wide {
		t.Errorf("with path_shadow first on search_path a search of BIG reads on path %d, want wide (%d): its share was read in another schema", path, searchBM25Wide)
	}
}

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
