package store

import "context"

type Pool struct{}

func (*Pool) Query(ctx context.Context, sql string, args ...any) error { return nil }
