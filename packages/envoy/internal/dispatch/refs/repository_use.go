package refs

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepositoryUse distinguishes an unused repository from one named only by hidden projects.
// Readable means at least one naming project is visible; no naming identity leaves this result.
type RepositoryUse struct{ Used, Readable bool }

// Hidden says that every project naming the repository is hidden from the reader.
func (u RepositoryUse) Hidden() bool { return u.Used && !u.Readable }

var repositoryUseQuery = `with ` + store.RepositoryNamingSQL("$1") + `
	select exists (select from naming), exists (select from naming where project = any($2))`

// ReadRepositoryUse requires complete live-link metadata, not request-filtered naming rows.
func ReadRepositoryUse(ctx context.Context, q store.Queryer, repository string, projects []string) (RepositoryUse, error) {
	owner, name, err := ParseGitHubRepo(repository)
	if err != nil {
		return RepositoryUse{}, err
	}
	full := owner + "/" + name
	var use RepositoryUse
	if err := q.QueryRow(ctx, repositoryUseQuery, []string{full, full + ".git"}, projects).Scan(&use.Used, &use.Readable); err != nil {
		return RepositoryUse{}, fmt.Errorf("read which projects name %s: %w", full, err)
	}
	return use, nil
}
