package events

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// LockEngineProjects reserves each publisher cursor in the same order before cross-project appends.
func LockEngineProjects(ctx context.Context, tx pgx.Tx, projects []string) error {
	if len(projects) < 2 || !slices.ContainsFunc(projects[1:], func(project string) bool { return project != projects[0] }) {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into project_event_seq (project,last)
  select distinct project,0 from unnest($1::text[]) project order by project
  on conflict (project) do update set last=project_event_seq.last`, projects)
	return err
}
