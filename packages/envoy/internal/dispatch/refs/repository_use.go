package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepositoryNamesPageLimit bounds the names returned by one background discovery page.
const RepositoryNamesPageLimit = 1000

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
