package events

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const repositoryProjectsQuery = `
	select key from projects where default_repo = $1
	union
	select project_key from issues where repo = $1 and project_key is not null
	order by 1`

// RepositoryProjects are the projects that name repo, as their default repository or as an issue's own.
func RepositoryProjects(ctx context.Context, q store.Queryer, repo string) ([]string, error) {
	rows, err := q.Query(ctx, repositoryProjectsQuery, strings.ToLower(repo))
	if err != nil {
		return nil, fmt.Errorf("read the projects of %s: %w", repo, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LockProjectRows takes the row of each of projects, in which their events are numbered, in one
// statement and in the order of the keys. A write takes them before its first write: in its opening
// where no work on a document follows, and else right before it writes.
func LockProjectRows(ctx context.Context, tx pgx.Tx, projects ...string) error {
	if len(projects) == 0 {
		return nil
	}
	if _, err := store.LockRows(ctx, tx, `select 1 from projects where key = any($1) order by key for no key update`, projects); err != nil {
		return fmt.Errorf("lock the rows of the projects: %w", err)
	}
	return nil
}

// LockRepositoryProjects takes the owner lock of each project that names repo, then their rows, and
// answers these projects. A write that appends on them (AppendOnProjects) calls it before it locks or
// changes another row. It appends on these projects alone: with the lock of one more project, taken after these, it
// could meet a write that takes them all in order, and each would wait for the other.
func (b *Broker) LockRepositoryProjects(ctx context.Context, tx pgx.Tx, repo string) ([]string, error) {
	projects, err := RepositoryProjects(ctx, tx, repo)
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	owners := make([]model.Event, len(projects))
	for index := range projects {
		owners[index].ProjectKey = &projects[index]
	}
	if err := b.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	return projects, LockProjectRows(ctx, tx, projects...)
}

// AppendOnProjects appends e on each of projects, whose locks the caller holds (LockRepositoryProjects).
func (b *Broker) AppendOnProjects(ctx context.Context, tx pgx.Tx, projects []string, e model.Event) ([]model.Event, error) {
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
