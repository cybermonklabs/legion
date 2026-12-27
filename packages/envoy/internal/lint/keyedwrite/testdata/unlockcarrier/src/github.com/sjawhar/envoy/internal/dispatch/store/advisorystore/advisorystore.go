package advisorystore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Statement struct {
	Mode  int
	Scope int
	sql   string
}

type Row struct {
	Statements []Statement
	unlockSQL  string
}

var Registered = Row{
	Statements: []Statement{{1, 1, "select pg_advisory_lock(1)"}},
	unlockSQL:  "select pg_advisory_unlock(1)",
}

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Unlock struct{ row *Row }

func Release() Unlock { return Unlock{row: &Registered} }

func (u Unlock) Try(ctx context.Context, q RowQuerier) (bool, error) {
	var freed bool
	err := q.QueryRow(ctx, u.row.unlockSQL).Scan(&freed)
	return freed, err
}
