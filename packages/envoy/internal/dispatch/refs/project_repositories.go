package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// projectRepositoriesQuery is IssueRepoTerms over every issue of one project, of every status:
// each issue's key, the repository it resolves to in lower case (null where none does) and
// whether its walk ran out of depth.
var projectRepositoriesQuery = `
	with recursive subjects as (select key from issues where project_key = $1), ` + IssueRepoTerms + `
	select i.key, lower(` + IssueRepoResolved + `), ` + IssueRepoTooDeep + `
	from issues i ` + IssueRepoJoin + `
	where i.project_key = $1`

// ProjectRepositories is every repository an issue of project resolves to, read through q by the
// rule IssueRepository reads one issue by: each in lower case and once, sorted byte by byte, and
// an empty list, never nil, where none resolves, as for a key no project has. One issue whose
// chain the walk could not finish makes the whole read an error with no list: the broker holds a
// credential's repositories to this list (GET /api/v1/access/projects/{key}/repositories), and a
// shorter one would be a wrong answer about what the project owns.
func ProjectRepositories(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	rows, err := q.Query(ctx, projectRepositoriesQuery, project)
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	repositories := []string{}
	var key string
	var resolved *string
	var tooDeep bool
	_, err = pgx.ForEachRow(rows, []any{&key, &resolved, &tooDeep}, func() error {
		if tooDeep {
			return errIssueRepoTooDeep(key)
		}
		if resolved != nil {
			repositories = append(repositories, *resolved)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	slices.Sort(repositories)
	return slices.Compact(repositories), nil
}
