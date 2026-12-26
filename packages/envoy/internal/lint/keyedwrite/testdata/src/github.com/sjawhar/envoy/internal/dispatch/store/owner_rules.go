package store

import "context"

type Queryer interface {
	Query(context.Context, string, ...any) error
	QueryRow(context.Context, string, ...any) error
}

func AsOwnerIn(ctx context.Context, q Queryer, rule string, fn func(Queryer) error) error {
	if pool, ok := q.(*Pool); ok {
		return fn(ownerStatements{pool: pool})
	}
	return fn(q)
}

type ownerStatements struct{ pool *Pool }

func (o ownerStatements) Query(ctx context.Context, sql string, args ...any) error {
	return o.pool.query(ctx, true, sql, args)
}

func (o ownerStatements) QueryRow(ctx context.Context, sql string, args ...any) error {
	return o.pool.queryRow(ctx, true, sql, args)
}

func OwnerQuery(ctx context.Context, pool *Pool, sql string) error {
	return (ownerStatements{pool: pool}).Query(ctx, sql)
}

func OwnerQueryRow(ctx context.Context, pool *Pool, sql string) error {
	return (ownerStatements{pool: pool}).QueryRow(ctx, sql)
}

func Run(ctx context.Context, work func() error) error { return work() }

func WriteAsOwner(ctx context.Context, pool *Pool) error {
	return (ownerStatements{pool: pool}).Query(ctx, "update notes set concrete = true")
}

func OnPool(ctx context.Context, work func(Queryer) error) error { return work(&Pool{}) }
