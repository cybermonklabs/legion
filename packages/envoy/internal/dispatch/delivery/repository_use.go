package delivery

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var hiddenRepositoryQuery = `with ` + itemRepositoryNames + `, ` +
	store.RepositoryNamingSQL(`array(select names.name || ending from names cross join (values (''), ('.git')) endings (ending))`) + `
	select exists (select from naming) and not exists (select from naming where project = any($2::text[]))`

// HidesRepository says that some project names repository (owner/name) by a live link (store.RepositoryNamingSQL), and that none of
// the projects sees does. A name that GitHub is known to have given the same repository counts as repository itself.
func HidesRepository(ctx context.Context, q store.Queryer, repository string, sees []string) (bool, error) {
	var hidden bool
	if err := q.QueryRow(ctx, hiddenRepositoryQuery, strings.TrimSuffix(strings.ToLower(repository), ".git"), sees).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read which projects name %s: %w", repository, err)
	}
	return hidden, nil
}
