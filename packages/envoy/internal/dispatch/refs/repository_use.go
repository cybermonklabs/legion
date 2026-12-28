package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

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

// RepositoryNamesPageLimit bounds the names returned by one background discovery page.
const RepositoryNamesPageLimit = 1000

// The CTE named is materialized because PostgreSQL would otherwise match the address of every link again for each
// later mention of its repository.
var repositoryNamesQuery = `with ` + store.RepositoryNamingSQL("") + `, named as materialized (
	select distinct repository from naming
), normalized as (
	select regexp_replace(repository, '\.git$', '') as repository from named
), valid as (
	select distinct repository collate "C" as repository from normalized
	where repository ~ '^[a-z0-9][a-z0-9_-]{0,38}/[a-z0-9._-]{1,100}$'
		and split_part(repository, '/', 2) not in ('.', '..')
)
select repository from valid where repository > $1 collate "C" order by repository limit $2`

// RepositoryNames returns, in order, the first limit repositories behind the name after of all that projects name
// (store.RepositoryNamingSQL), in lower case and without a .git suffix. A full page can have another behind it.
func RepositoryNames(ctx context.Context, q store.Queryer, after string, limit int) ([]string, error) {
	if limit < 1 || limit > RepositoryNamesPageLimit {
		return nil, fmt.Errorf("repository name page limit must be between 1 and %d", RepositoryNamesPageLimit)
	}
	if after != "" {
		_, _, err := SplitGitHubRepo(after)
		if err != nil || after != strings.ToLower(after) {
			return nil, fmt.Errorf("repository name cursor must be a normalized owner/name")
		}
	}
	rows, err := q.Query(ctx, repositoryNamesQuery, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
