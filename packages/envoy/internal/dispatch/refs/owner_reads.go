package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func readAsOwner[T any](ctx context.Context, q store.Queryer, rule store.OwnerRule, read func(q store.Queryer) (T, error)) (found T, err error) {
	err = store.AsOwnerIn(ctx, q, rule, func(q store.Queryer) (err error) {
		found, err = read(q)
		return err
	})
	return found, err
}

func queryAsOwner(ctx context.Context, q store.Queryer, rule store.OwnerRule, sql string, args ...any) (pgx.Rows, error) {
	return readAsOwner(ctx, q, rule, func(q store.Queryer) (pgx.Rows, error) { return q.Query(ctx, sql, args...) })
}
