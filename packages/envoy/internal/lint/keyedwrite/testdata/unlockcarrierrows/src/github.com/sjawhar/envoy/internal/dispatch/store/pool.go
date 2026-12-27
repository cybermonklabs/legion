package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Pool struct{}

func (*Pool) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
func (*Pool) Begin(context.Context) (pgx.Tx, error)            { return nil, nil }
