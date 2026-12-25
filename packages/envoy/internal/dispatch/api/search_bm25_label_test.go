package api

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func bm25ReadRows(read searchBM25Read) []string {
	rows := make([]string, len(read.ids))
	for i := range read.ids {
		rows[i] = read.lists[i] + " " + read.kinds[i] + " " + read.ids[i]
	}
	return rows
}

func TestKeywordCandidateProjectScopeMatchesSourceRows(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, scope := range []struct {
		name, project string
		projects      []string
	}{
		{"one project", "SCOPE", nil},
		{"another project", "OTHER", nil},
		{"several projects", "", []string{"SCOPE", "THIRD"}},
		{"every project", "", nil},
	} {
		for _, words := range []string{"orrery", "-ferryboat"} {
			parameters := searchParameters{text: words, project: scope.project, projects: scope.projects, limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
			projects := parameters.readableProjects()
			if projects == nil {
				projects = []string{}
			}
			var want []string
			if err := database.Pool.QueryRow(ctx, `select array_agg(id order by id) from (
				select key as id, project_key from issues
				union all select c.id::text, i.project_key from comments c join issues i on i.key = c.issue_key
			) source where cardinality($1::text[]) = 0 or project_key = any($1)`, projects).Scan(&want); err != nil {
				t.Fatal(err)
			}
			for path := range searchBM25Paths {
				got := bm25ReadAnswerOf(t, ctx, database, bm25ReadOn(parameters, path), path, parameters)
				ids := slices.Sorted(slices.Values(got.ids))
				ids = slices.Compact(ids)
				if !slices.Equal(ids, want) {
					t.Errorf("%s, %q, %s: candidate ids %v, want source ids %v", scope.name, words, path, ids, want)
				}
			}
		}
	}
}
