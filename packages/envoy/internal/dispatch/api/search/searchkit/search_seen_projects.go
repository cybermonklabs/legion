package searchkit

import (
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchSeenProjectsSQL = `select current_user = '` + store.RequestRole + `',
       coalesce(array(select p.key from public.projects p order by p.key), '{}'::text[])
         || case when '*' = any(coalesce((select public.dispatch_viewer_projects()), '{}'::text[])) then '{*}'::text[] else '{}'::text[] end,
       coalesce((select public.dispatch_viewer_parties()), '{}'::text[]),
       coalesce((select public.dispatch_viewer_open()), false)`

type searchSeen struct {
	limited  bool
	projects []string
	parties  []string
	open     bool
}

func queueSearchSeen(batch *pgx.Batch, seen *searchSeen) {
	batch.Queue(searchSeenProjectsSQL).QueryRow(func(row pgx.Row) error {
		return row.Scan(&seen.limited, &seen.projects, &seen.parties, &seen.open)
	})
}

func (s searchSeen) within(projects []string) []string {
	if !s.limited {
		return projects
	}
	if projects == nil {
		return slices.DeleteFunc(slices.Clone(s.projects), func(project string) bool { return project == "*" })
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return !slices.Contains(s.projects, project) })
}

func (s searchSeen) arguments() []any {
	return []any{s.projects, s.parties, s.open}
}

func searchWithinSeenProjects(alias, projects, parties, open string) string {
	return `((` + alias + `.subject_project = any(` + projects + `::text[])
           or ` + alias + `.subject_project is null and (` + open + `::boolean or ` + alias + `.owner is not null and ` + alias + `.parties && ` + parties + `::text[]))
         and ` + alias + `.target_project_keys <@ ` + projects + `::text[]
         and (not ` + alias + `.target_owner_required or ` + open + `::boolean or ` + alias + `.target_parties && ` + parties + `::text[]))`
}

var searchSeenItemKinds = map[string]string{
	"issue": "issue", "document_block": "document", "comment_block": "comment", "ask_part": "ask", "message_block": "message",
}

func searchSeenItem(vectorKind, owner, projects, parties, open string) string {
	return `exists (select from public.search_items seen_item where seen_item.kind = '` + searchSeenItemKinds[vectorKind] + `' and seen_item.id = ` + owner + `
                  and ` + searchWithinSeenProjects("seen_item", projects, parties, open) + `)`
}

const searchSeenReadSQL = `
   where case a.kind
           when 'issue' then exists (select from public.issues seen where seen.key = a.id)
           when 'document' then exists (select from public.artifacts seen where seen.id = a.artifact_id)
           when 'comment' then exists (select from public.comments seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           when 'ask' then exists (select from public.asks seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           when 'message' then exists (select from public.messages seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
           else false end`
