package thin

import "context"

type Executor interface {
	Exec(context.Context, string, ...any) error
}

func unvisited(ctx context.Context, db Executor) error {
	return db.Exec(ctx, "SELECT id FROM public.records WHERE owner_id = $1", "owner")
}

func dynamic(ctx context.Context, db Executor, query string) error {
	return db.Exec(ctx, query)
}

func explain(ctx context.Context, db Executor) error {
	return db.Exec(ctx, "EXPLAIN SELECT id FROM records")
}

func forward(ctx context.Context, db Executor, query string) error {
	return db.Exec(ctx, query)
}

func caller(ctx context.Context, db Executor) error {
	return forward(ctx, db, "SELECT id FROM records")
}
