//go:build testhooks

package store

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ConnForTest is the connection that tx runs on.
func ConnForTest(tx pgx.Tx) *pgx.Conn { return pgxConnOf(tx) }

// PgxPoolForTest is the pool behind s, for a test that compares the one a tracer names.
func (s SeparatePool) PgxPoolForTest() *pgxpool.Pool { return s.pool }
