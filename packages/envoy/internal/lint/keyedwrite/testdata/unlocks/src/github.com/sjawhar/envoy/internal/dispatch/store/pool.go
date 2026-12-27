package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

type Pool struct{}

func (*Pool) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
