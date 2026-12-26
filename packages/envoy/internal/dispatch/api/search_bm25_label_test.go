package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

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

// The project label is the candidate statement's only test of the project a search names, so a statement without it
// answers every project. These tests compare it with the project of the item's own row, and name the searched projects
// themselves: a statement that is given the wrong ones differs too.
const searchSourceProject = `(case s.kind
      when 'issue' then (select i.project_key from public.issues i where i.key = s.id)
      when 'document' then (select a.project_key from public.artifacts a where a.id::text = s.id)
      when 'comment' then (select coalesce(i.project_key, a.project_key) from public.comments c
        left join public.issues i on i.key = c.issue_key
        left join public.artifacts a on a.id = c.artifact_id where c.id::text = s.id)
      when 'ask' then (select coalesce(i.project_key, a.project_key) from public.asks k
        left join public.issues i on i.key = k.issue_key
        left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id) where k.id::text = s.id)
      when 'message' then (select i.project_key from public.messages m
        join public.issues i on i.key = m.issue_key where m.id::text = s.id) end)`

func withProjectLabel(statement, label string) string {
	return searchLabelReplacement + label + " */\n" + statement
}

func withSourceProjects(statement string, parameters searchParameters) string {
	projects := parameters.projects
	if parameters.project != "" {
		projects = []string{parameters.project}
	}
	if len(projects) == 0 {
		return withProjectLabel(statement, "true")
	}
	names := make([]string, len(projects))
	for i, project := range projects {
		names[i] = store.QuoteLiteral(project)
	}
	return withProjectLabel(statement, searchSourceProject+" = any(array["+strings.Join(names, ", ")+"]::text[])")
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
	parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	for path := range searchBM25Paths {
		probes := func(read string) float64 {
			var loops float64
			for _, node := range explaintest.Nodes(t, explainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
				if node.Relation == "issues" {
					loops += node.Loops
				}
			}
			return loops
		}
		read := bm25ReadOn(parameters, path)
		if control := probes(withProjectLabel(read, "true")); control < labelCrowd {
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
		for path := range searchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", row.name, path), func(t *testing.T) {
				parameters := searchParameters{text: row.text, project: row.project, projects: row.projects, limit: searchDefaultLimit,
					who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
				read := bm25ReadOn(parameters, path)
				got := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
				want := bm25ReadAnswerOf(t, ctx, database, withSourceProjects(read, parameters), path, parameters)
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
	parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	holds := func(answer searchBM25Read) bool {
		return slices.ContainsFunc(bm25ReadRows(answer), func(row string) bool { return strings.HasSuffix(row, " issue "+stale) })
	}
	for path := range searchBM25Paths {
		read := bm25ReadOn(parameters, path)
		if got, want := bm25ReadAnswerOf(t, ctx, database, read, path, parameters), bm25ReadAnswerOf(t, ctx, database, withSourceProjects(read, parameters), path, parameters); holds(got) || !holds(want) {
			t.Errorf("on path %d, with %s relabelled OTHER, the read with the label holds it: %t, and without it: %t; want false and true", path, stale, holds(got), holds(want))
		}
	}
}
