package dependency

import "context"

type Executor interface {
	Exec(context.Context, string, ...any) error
}

type private struct{}

func (private) unvisited(ctx context.Context, db Executor) error {
	return db.Exec(ctx, "SELECT label FROM entries")
}
