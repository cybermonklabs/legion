// Package pgx stands in for pgx, whose connection's statement methods the rule reads at their
// call sites.
package pgx

import "context"

// Row is a row a QueryRow returns.
type Row interface{ Scan(dest ...any) error }

// Conn is one connection.
type Conn struct{}

func (*Conn) QueryRow(ctx context.Context, sql string, args ...any) Row { return nil }
