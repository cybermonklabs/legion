package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const labelCrowd = 30

func newLabelWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	scope := createInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	createProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	searchComment(t, handler, scope.Key, "alice", "The orrery case is cracked.")
	createInteractionIssue(t, handler, "OTHER", "Orrery crowd 0", "An orrery, one of many.")
	for i := 1; i < labelCrowd; i++ {
		createProjectIssue(t, handler, "OTHER", fmt.Sprintf("Orrery crowd %d", i), fmt.Sprintf("Orrery number %d of the crowd.", i))
	}
	createInteractionIssue(t, handler, "THIRD", "Orrery museum", "The museum's orrery.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, context.Background(), database)
	return database
}

func withoutLabel(t *testing.T, read string, parameters searchroutes.SearchParameters) string {
	t.Helper()
	label := searchroutes.SearchBM25Label(parameters.ProjectScope()) + " and "
	scans := strings.Count(read, "from search_items s\n")
	if labels := strings.Count(read, label); labels != scans || scans == 0 {
		t.Fatalf("the read tests the project label %d times in its %d candidate scans of search_items, want once in each: %s", labels, scans, read)
	}
	return strings.ReplaceAll(read, label, "")
}

func bm25ReadRows(read searchBM25Read) []string {
	rows := make([]string, len(read.ids))
	for i := range read.ids {
		rows[i] = read.lists[i] + " " + read.kinds[i] + " " + read.ids[i]
	}
	return rows
}

func TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	parameters := searchroutes.SearchParameters{Text: "orrery", Project: "SCOPE", Limit: searchroutes.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}
	for path := range searchroutes.SearchBM25Paths {
		probes := func(read string) float64 {
			var loops float64
			for _, node := range explaintest.Nodes(t, explainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
				if node.Relation == "issues" && node.Alias == "i" {
					loops += node.Loops
				}
			}
			return loops
		}
		read := bm25ReadOn(parameters, path)
		if control := probes(withoutLabel(t, read, parameters)); control < labelCrowd {
			t.Fatalf("on path %d the read without the label probed issues' owners %v times, want at least OTHER's %d: the fixture reaches no probe", path, control, labelCrowd)
		}
		if got := probes(read); got >= labelCrowd {
			t.Errorf("on path %d the read probed issues' owners %v times, want fewer than OTHER's %d issues: another project's rows reach the probes", path, got, labelCrowd)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, row := range []struct {
		name     string
		text     string
		project  string
		projects []string
	}{
		{"one project", "orrery", "SCOPE", nil},
		{"another project", "orrery", "OTHER", nil},
		{"several projects", "orrery", "", []string{"SCOPE", "THIRD"}},
		{"every project", "orrery", "", nil},
		{"conditions alone, one project", "-ferryboat", "SCOPE", nil},
	} {
		for path := range searchroutes.SearchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", row.name, path), func(t *testing.T) {
				parameters := searchroutes.SearchParameters{Text: row.text, Project: row.project, Projects: row.projects, Limit: searchroutes.SearchDefaultLimit,
					Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}
				read := bm25ReadOn(parameters, path)
				got := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
				want := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters)
				if len(want.ids) == 0 {
					t.Fatalf("the read without the label answers nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(bm25ReadRows(got), bm25ReadRows(want)) {
					t.Errorf("with the label the read answers %v, without it %v", bm25ReadRows(got), bm25ReadRows(want))
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBM25ReadComparisonSeesAStaleLabel(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	var stale string
	if err := database.Pool.QueryRow(ctx, `update search_items set project_key = 'OTHER'
		where (kind, id) = (select kind, id from search_items where kind = 'issue' and project_key = 'SCOPE' order by id limit 1)
		returning id`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	parameters := searchroutes.SearchParameters{Text: "orrery", Project: "SCOPE", Limit: searchroutes.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}
	holds := func(answer searchBM25Read) bool {
		return slices.ContainsFunc(bm25ReadRows(answer), func(row string) bool { return strings.HasSuffix(row, " issue "+stale) })
	}
	for path := range searchroutes.SearchBM25Paths {
		read := bm25ReadOn(parameters, path)
		if got, want := bm25ReadAnswerOf(t, ctx, database, read, path, parameters), bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters); holds(got) || !holds(want) {
			t.Errorf("on path %d, with %s relabelled OTHER, the read with the label holds it: %t, and without it: %t; want false and true", path, stale, holds(got), holds(want))
		}
	}
}
