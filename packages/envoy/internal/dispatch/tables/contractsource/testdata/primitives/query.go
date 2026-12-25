package proof

import "context"

type Executor interface {
	Exec(context.Context, string, ...any) error
}

func unvisited(ctx context.Context, db Executor) error {
	return db.Exec(ctx, "SELECT id FROM entries")
}
