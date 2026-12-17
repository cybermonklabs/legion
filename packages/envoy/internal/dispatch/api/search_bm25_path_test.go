package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pathWorld is a fixture of three projects whose shares of search_items differ: BIG holds most of
// them, MID about a fifth, and SMALL one issue.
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

// searchPathOf is the path the bm25 read of parameters takes in a transaction of its own on
// database (searchBM25PathFor).
func searchPathOf(t *testing.T, database *store.Store, parameters searchParameters) searchBM25Path {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	path, err := searchBM25PathFor(ctx, tx, parameters)
	if err != nil {
		t.Fatal(err)
	}
	return path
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
// BIG holds most of the fixture's items, MID about a fifth, under the share, and SMALL one issue.
func TestASearchReadsWideOverAProjectOfThirtyPercentOfTheItemsAndNarrowOverASmallerOne(t *testing.T) {
	t.Parallel()
	database := pathWorld(t)
	if _, err := database.Pool.Exec(context.Background(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	shares := projectShares(t, database)
	if shares["BIG"] < searchBM25WideShare || shares["MID"] < 0.1 || shares["MID"] >= searchBM25WideShare {
		t.Fatalf("the fixture's shares are %v, want BIG at %v or more and MID between a tenth and that", shares, searchBM25WideShare)
	}
	for _, row := range []struct {
		name       string
		parameters searchParameters
		want       searchBM25Path
	}{
		{"every project", pathSearch(""), searchBM25Wide},
		{"BIG", pathSearch("BIG"), searchBM25Wide},
		{"MID", pathSearch("MID"), searchBM25Narrow},
		{"SMALL", pathSearch("SMALL"), searchBM25Narrow},
		{"SMALL and BIG", pathSearch("", "SMALL", "BIG"), searchBM25Wide},
		{"SMALL and a project with no items", pathSearch("", "SMALL", "NONE"), searchBM25Narrow},
	} {
		if got := searchPathOf(t, database, row.parameters); got != row.want {
			t.Errorf("a search of %s reads on path %d, want %d (shares %v)", row.name, got, row.want, shares)
		}
	}
}

// Where search_items has no statistics yet, as before its first ANALYZE, a project reads as no
// share and its search reads narrow, whose rows are the read's before the wide path; a search of
// every project still reads wide. The control is the same fixture once analyzed, where BIG's search
// reads wide (TestASearchReadsWideOverAProjectOfThirtyPercentOfTheItemsAndNarrowOverASmallerOne).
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
