package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const projectOfQuery = `select project_key from issues where key = $1`

// ProjectOf answers the project of issue key, and pgx.ErrNoRows where no issue has that key.
func ProjectOf(ctx context.Context, q store.Queryer, key string) (project string, err error) {
	err = q.QueryRow(ctx, projectOfQuery, key).Scan(&project)
	return project, err
}

// LockedProjectOf takes the locks of owners and answers what ProjectOf does under them.
func LockedProjectOf(ctx context.Context, tx pgx.Tx, key string, owners ...store.Owner) (project string, err error) {
	err = store.LockOwnersAndRead(ctx, tx, owners, projectOfQuery, []any{key}, &project)
	return project, err
}
