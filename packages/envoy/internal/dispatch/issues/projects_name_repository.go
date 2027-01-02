// Package issues holds what the subject issues offers to the subjects above it.
package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const projectsNameRepositoryQuery = `
	select exists (select from projects p where p.key = any($1::text[]) and p.default_repo = $2::text)
		or exists (select from issues i where i.repo = $2::text and i.project_key = any($1::text[]))`

// ProjectsNameRepository reports whether a project of sees names repository, by its default
// repository or by an issue's. repository is in the form Dispatch stores (reponame.ExternalRepo).
func ProjectsNameRepository(ctx context.Context, q store.Queryer, sees []string, repository string) (bool, error) {
	var named bool
	err := q.QueryRow(ctx, projectsNameRepositoryQuery, sees, repository).Scan(&named)
	return named, err
}

const projectsDefaultToRepositoryQuery = `
	select exists (select from projects p where p.key = any($1::text[]) and p.default_repo = $2::text)`

// ProjectsDefaultToRepository reports whether a project of sees has repository as its default one. It leaves out the
// repository of an issue, since whoever may file an issue sets that one. repository is in the form Dispatch stores
// (reponame.ExternalRepo).
func ProjectsDefaultToRepository(ctx context.Context, q store.Queryer, sees []string, repository string) (bool, error) {
	var isDefault bool
	err := q.QueryRow(ctx, projectsDefaultToRepositoryQuery, sees, repository).Scan(&isDefault)
	return isDefault, err
}
