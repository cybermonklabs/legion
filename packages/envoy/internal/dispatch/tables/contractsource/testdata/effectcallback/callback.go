package effectcallback

import (
	"context"
	"sync"
)

type Executor interface {
	Exec(context.Context, string, ...any) error
}

type state struct {
	query string
}

var callbacks []*sync.Pool

func Register(ctx context.Context, db Executor) {
	captured := &state{query: "SELECT label FROM entries"}
	callbacks = append(callbacks, &sync.Pool{New: func() any {
		_ = db.Exec(ctx, captured.query)
		return nil
	}})
}
