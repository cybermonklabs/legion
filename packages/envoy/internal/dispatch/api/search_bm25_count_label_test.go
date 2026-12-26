package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestKeywordCountsMatchTheRequestedSourceProjects(t *testing.T) {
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
			var want int64
			if err := database.Pool.QueryRow(ctx, `select count(*) from (
				select key as id, project_key from issues
				union all select c.id::text, i.project_key from comments c join issues i on i.key = c.issue_key
			) source where cardinality($1::text[]) = 0 or project_key = any($1)`, projects).Scan(&want); err != nil {
				t.Fatal(err)
			}
			for _, form := range countForms(t) {
				parameters.missingIndexes = form.missing
				read := presentCountedRead(t, ctx, database, parameters)
				page := presentPageStatement(parameters, false)
				answer := readStatementAnswer(t, ctx, database, page,
					searchBM25StatementArguments(presentPageArguments(ctx, parameters, false), read, true), nil)
				if answer.total != want {
					t.Errorf("%s, %q, %s: count %d, want source count %d", scope.name, words, form.name, answer.total, want)
				}
			}
		}
	}
}
