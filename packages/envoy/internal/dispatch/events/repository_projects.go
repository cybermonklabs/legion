package events

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// repositoryProjectsQuery is the projects that name $1, a repository in lower case, as one of
// theirs, in key order: as their default repository, or as the repository one of their issues
// names as its own, the two every issue of a project resolves to (api's
// projectsNameRepositoryQuery). Both columns hold lower case, and the second read takes the
// issues_repo index.
const repositoryProjectsQuery = `
	select key from projects where default_repo = $1
	union
	select project_key from issues where repo = $1 and project_key is not null
	order by 1`

// RepositoryProjects answers the projects that name repo as one of theirs (repositoryProjectsQuery):
// the owners of an event that records a fact of a repository rather than of one issue, such as a
// deploy's write, a merge bot group or the merge window's stack lending. A repository no project
// names has none, and such an event is appended nowhere. q is the transaction that appends the
// events, or a pool, where the write reads them before its transaction to hold their owners.
func RepositoryProjects(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, repo string) ([]string, error) {
	rows, err := q.Query(ctx, repositoryProjectsQuery, strings.ToLower(repo))
	if err != nil {
		return nil, fmt.Errorf("read the projects of %s: %w", repo, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AppendOnProjects appends e once on each of projects (its ProjectKey set to each, in the order
// given), in tx, after taking every project's owner lock in one order (LockOwners), and answers
// the events, which the caller publishes once tx commits. No project appends nothing.
func (b *Broker) AppendOnProjects(ctx context.Context, tx pgx.Tx, projects []string, e model.Event) ([]model.Event, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	owners := make([]model.Event, len(projects))
	for index := range projects {
		owners[index].ProjectKey = &projects[index]
	}
	if err := b.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	appended := make([]model.Event, 0, len(projects))
	for index := range projects {
		event := e
		event.ProjectKey = &projects[index]
		written, err := b.Append(ctx, tx, event)
		if err != nil {
			return nil, fmt.Errorf("append %s on %s: %w", e.Type, projects[index], err)
		}
		appended = append(appended, written)
	}
	return appended, nil
}
