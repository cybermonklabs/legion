package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type headsOwner struct{ q store.Queryer }

func (o headsOwner) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, o.q, rule, read)
}

func (o headsOwner) Query(ctx context.Context, sql string, args ...any) (rows pgx.Rows, err error) {
	err = store.AsOwnerIn(ctx, o.q, store.OwnerStoresPullRequestHeads, func(q store.Queryer) error {
		rows, err = q.Query(ctx, sql, args...)
		return err
	})
	return rows, err
}

func (o headsOwner) QueryRow(ctx context.Context, sql string, args ...any) (row pgx.Row) {
	if err := store.AsOwnerIn(ctx, o.q, store.OwnerStoresPullRequestHeads, func(q store.Queryer) error {
		row = q.QueryRow(ctx, sql, args...)
		return nil
	}); err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return row
}

func (o headsOwner) exec(ctx context.Context, sql string, args ...any) error {
	rows, err := o.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}
