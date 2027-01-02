package searchkit

import (
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchSeenProjectsSQL = `select current_user = '` + store.RequestRole + `',
       coalesce(array(select p.key from public.projects p order by p.key), '{}'::text[])
         || case when '*' = any(coalesce((select public.dispatch_viewer_projects()), '{}'::text[])) then '{*}'::text[] else '{}'::text[] end`

type searchSeen struct {
	limited  bool
	projects []string
}

func queueSearchSeen(batch *pgx.Batch, seen *searchSeen) {
	batch.Queue(searchSeenProjectsSQL).QueryRow(func(row pgx.Row) error {
		return row.Scan(&seen.limited, &seen.projects)
	})
}

func (s searchSeen) within(projects []string) []string {
	if !s.limited || slices.Contains(s.projects, "*") {
		return projects
	}
	if projects == nil {
		return slices.Clone(s.projects)
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return !slices.Contains(s.projects, project) })
}

const searchSeenReadSQL = `
   where current_user <> '` + store.RequestRole + `' or case a.kind
           when 'issue' then exists (select from public.issues seen where seen.key = a.id)
           when 'document' then exists (select from public.artifacts seen where seen.id = a.artifact_id)
           when 'comment' then exists (select from public.comments seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           when 'ask' then exists (select from public.asks seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           when 'message' then exists (select from public.messages seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           else false end`
