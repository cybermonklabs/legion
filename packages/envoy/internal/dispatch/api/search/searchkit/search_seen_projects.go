package searchkit

import (
	"slices"

	"github.com/jackc/pgx/v5"
)

const searchSeenProjectsSQL = `select coalesce((select array_agg(p.key order by p.key) from public.projects p), '{}'::text[]),
       coalesce((select public.dispatch_viewer_parties()), '{}'::text[])`

type searchSeen struct {
	projects []string
	parties  []string
}

func queueSearchSeen(batch *pgx.Batch, seen *searchSeen) {
	batch.Queue(searchSeenProjectsSQL).QueryRow(func(row pgx.Row) error {
		return row.Scan(&seen.projects, &seen.parties)
	})
}

func (s searchSeen) within(projects []string) []string {
	if s.projects == nil {
		return projects
	}
	if projects == nil {
		return slices.Clone(s.projects)
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return !slices.Contains(s.projects, project) })
}

func searchWithinSeenProjects(alias, projects, parties string) string {
	return `((` + alias + `.subject_project = any(` + projects + `::text[])
          or ` + alias + `.subject_project is null and ` + alias + `.owner is not null and ` + alias + `.parties && ` + parties + `::text[])
         and ` + alias + `.target_project_keys is not null and ` + alias + `.target_project_keys <@ ` + projects + `::text[]
         and (not ` + alias + `.target_owner_required or ` + alias + `.target_parties && ` + parties + `::text[]))`
}
