package events

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const repositoryProjectsQuery = `
	select key from projects where default_repo = $1
	union
	select project_key from issues where repo = $1 and project_key is not null
	order by 1`

func RepositoryProjects(ctx context.Context, tx pgx.Tx, repo string) ([]string, error) {
	rows, err := tx.Query(ctx, repositoryProjectsQuery, strings.ToLower(repo))
	if err != nil {
		return nil, fmt.Errorf("read the projects of %s: %w", repo, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LockRepositoryProjects captures the projects that name repo and locks their event owners before
// the caller writes. The caller appends only on the returned projects.
func (b *Broker) LockRepositoryProjects(ctx context.Context, tx pgx.Tx, repo string) ([]string, error) {
	projects, err := RepositoryProjects(ctx, tx, repo)
	if err != nil {
		return nil, err
	}
	owners := make([]model.Event, len(projects))
	for i := range projects {
		owners[i].ProjectKey = &projects[i]
	}
	if err := b.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	return projects, nil
}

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
