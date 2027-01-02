package searchkit

import (
	"context"
	"fmt"
	"slices"
	"time"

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

func readSearchSeen(ctx context.Context, tx pgx.Tx) (searchSeen, error) {
	var seen searchSeen
	if err := tx.QueryRow(ctx, searchSeenProjectsSQL).Scan(&seen.limited, &seen.projects); err != nil {
		return searchSeen{}, fmt.Errorf("read the projects that the search's caller sees: %w", err)
	}
	return seen, nil
}

func (s searchSeen) within(projects []string) []string {
	if !s.limited || slices.Contains(s.projects, "*") {
		return projects
	}
	if projects == nil {
		return append([]string{}, s.projects...)
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return !slices.Contains(s.projects, project) })
}

func (s *Server) openMeaningQueue(
	ctx context.Context, tx pgx.Tx, parameters SearchParameters, arms []*meaningVectorArmKind, readProjects []string, deadline time.Time, identity string,
) (*meaningQueue, error) {
	if store.RunsAsRequest(tx) {
		seen, err := readSearchSeen(ctx, tx)
		if err != nil {
			return nil, err
		}
		readProjects = s.aroundSearchSeen(seen).within(readProjects)
	}
	return s.newMeaningQueue(parameters, arms, readProjects, deadline, identity), nil
}

var searchSeenReads = map[int]string{
	searchIssueKind:    `when 'issue' then exists (select from public.issues seen where seen.key = a.id)`,
	searchDocumentKind: `when 'document' then exists (select from public.artifacts seen where seen.id = a.artifact_id)`,
	SearchCommentKind:  `when 'comment' then exists (select from public.comments seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)`,
	searchAskKind:      `when 'ask' then exists (select from public.asks seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)`,
}

func searchSeenReadSQL(arm *meaningVectorArmKind) string {
	read, ok := searchSeenReads[arm.search]
	if !ok {
		panic("dispatch search: the caller's role has no read of the hits of the meaning arm " + arm.name)
	}
	return `
   where current_user <> '` + store.RequestRole + `' or case a.kind
           ` + read + `
           else false end`
}
