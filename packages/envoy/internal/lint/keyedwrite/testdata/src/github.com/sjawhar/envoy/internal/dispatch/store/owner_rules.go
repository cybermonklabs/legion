package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Queryer interface {
	Query(context.Context, string, ...any) error
}

type ownerStatements struct{ pool *Pool }

func (o ownerStatements) Query(ctx context.Context, statement string, args ...any) error {
	return o.pool.query(ctx, true, statement, args)
}

func (o ownerStatements) QueryRow(ctx context.Context, statement string, args ...any) error {
	return o.pool.query(ctx, true, statement, args)
}

func AsOwnerIn(ctx context.Context, q Queryer, rule string, work func(Queryer) error) error {
	switch q := q.(type) {
	case pgx.Tx:
		return work(q)
	case *Pool:
		return work(ownerStatements{pool: q})
	}
	return work(q)
}

func Run(ctx context.Context, work func() error) error { return work() }

func OnPool(ctx context.Context, work func(Queryer) error) error { return work(&Pool{}) }

func WriteAsOwner(ctx context.Context, pool *Pool) error {
	return (ownerStatements{pool: pool}).Query(ctx, "update notes set concrete = true")
}
