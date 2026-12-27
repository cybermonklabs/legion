package pgx

import "context"

type Row interface{ Scan(...any) error }

type Tx interface {
	QueryRow(context.Context, string, ...any) Row
	Commit(context.Context) error
}
