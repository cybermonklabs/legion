package delivery

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var hiddenRepositoryQuery = `with names as materialized (
		select name, present, array[name, name || '.git'] as spelled from public.pull_request_repository_names(array[$1::text])
	), ` + store.RepositoryNamingSQL(`array(select unnest(spelled) from names)`) + `, used as (
		select names.present, count(*) filter (where naming.project = any($2::text[])) = 0 as unseen
		from names join naming on naming.repository = any(names.spelled)
		group by names.name, names.present
	)
	select coalesce(bool_or(unseen) filter (where present), bool_or(unseen), false) from used`

// HidesRepository says that only projects outside sees use repository (owner/name), by a live link (store.RepositoryNamingSQL).
// The asked name and the last one that GitHub is known to have given the same repository decide, each by itself. Where no
// project uses either, any other name of the repository does. Another name opens nothing, since another repository can have
// had it.
func HidesRepository(ctx context.Context, q store.Queryer, repository string, sees []string) (bool, error) {
	var hidden bool
	if err := q.QueryRow(ctx, hiddenRepositoryQuery, strings.TrimSuffix(strings.ToLower(repository), ".git"), sees).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read which projects use %s: %w", repository, err)
	}
	return hidden, nil
}
