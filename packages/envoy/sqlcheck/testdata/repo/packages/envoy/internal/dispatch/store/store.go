package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type WriteBatch struct{}

func (*WriteBatch) Queue(what, sql string, args ...any)                      {}
func (*WriteBatch) QueueBuilt(what, sql string, build func() ([]any, error)) {}

type Pool struct{}

func (*Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error { return nil }
