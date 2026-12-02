package pgxpool

import "context"

type Conn struct{}

func (*Conn) Exec(context.Context, string, ...any) error { return nil }
