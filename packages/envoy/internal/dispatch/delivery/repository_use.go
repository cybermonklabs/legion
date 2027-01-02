package delivery

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func hiddenRepositoryQuery(naming string) string {
	return `with names as materialized (
		select regexp_replace(name, '\.git$', '') as name, present from public.pull_request_repository_names(array[$1::text])
	), ` + naming + `, used as (
		select names.present, not bool_or(naming.project = any($2::text[])) as unseen
		from names join naming on regexp_replace(naming.repository, '\.git$', '') = names.name
		group by names.name, names.present
	)
	select coalesce(bool_or(unseen) filter (where present), bool_or(unseen), false) from used`
}

var (
	hiddenOwnRepositoryQuery = hiddenRepositoryQuery(`naming (project, repository) as (
		select key, default_repo from public.projects where default_repo = any(array(select name from names))
		union
		select project_key, repo from public.issues where repo = any(array(select name from names)) and project_key is not null
	)`)
	hiddenLinkedRepositoryQuery = hiddenRepositoryQuery(
		store.RepositoryNamingSQL(`array(select names.name || ending from names cross join (values (''), ('.git')) endings (ending))`))
)

func hidesRepository(ctx context.Context, q store.Queryer, query, repository string, sees []string) (bool, error) {
	var hidden bool
	if err := q.QueryRow(ctx, query, strings.TrimSuffix(strings.ToLower(repository), ".git"), nonNil(sees)).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read which projects use %s: %w", repository, err)
	}
	return hidden, nil
}

// HidesRepository says that only projects outside sees use repository (owner/name), as their default repository or as an
// issue's own. The asked name and the last one that GitHub is known to have given the same repository decide, each by itself.
// Where no project uses either, any other name of the repository does. Another name opens nothing, since another repository
// can have had it.
func HidesRepository(ctx context.Context, q store.Queryer, repository string, sees []string) (bool, error) {
	return hidesRepository(ctx, q, hiddenOwnRepositoryQuery, repository, sees)
}

// HidesLinkedRepository is HidesRepository where every live link of a project (store.RepositoryNamingSQL) is a use.
func HidesLinkedRepository(ctx context.Context, q store.Queryer, repository string, sees []string) (bool, error) {
	return hidesRepository(ctx, q, hiddenLinkedRepositoryQuery, repository, sees)
}
