package pgx

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"
)

type Identifier []string
type Batch struct{}

func (*Batch) Queue(query string, args ...any) {}

type Tx interface {
	CopyFrom(context.Context, Identifier, []string, any) (int64, error)
}

type Conn struct{}

func (*Conn) PgConn() *pgconn.PgConn { return nil }
