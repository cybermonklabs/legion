package deliverystore

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var projectDefaultRepositories = store.NewStatement("delivery.projectDefaultRepositories", `select distinct lower(default_repo) from projects where default_repo is not null`, store.Read)

// ProjectDefaultRepositories returns the distinct lowercase project defaults in sorted order.
func ProjectDefaultRepositories(ctx context.Context, db any) ([]string, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, projectDefaultRepositories)
	if err != nil {
		return nil, err
	}
	defaults, err := pgx.CollectRows(rows, pgx.RowTo[string])
	slices.Sort(defaults)
	if len(defaults) == 0 {
		return nil, err
	}
	return defaults, err
}
