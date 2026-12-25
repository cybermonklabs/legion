package pgxpool

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Conn struct{}

func (*Conn) Exec(context.Context, string, ...any) error { return nil }

func (*Conn) Conn() *pgx.Conn { return nil }
