//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type oracleStatements struct{}

func (oracleStatements) add(string, Class) {}

func (oracleStatements) judge(context.Context, *pgx.Conn, bool) error { return nil }
