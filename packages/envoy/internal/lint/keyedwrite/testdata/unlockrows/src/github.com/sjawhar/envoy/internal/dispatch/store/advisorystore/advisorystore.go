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
	unlockSQL:  "delete from planted where id = 1",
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

var Unknown = Row{unlockSQL: unreadableSQL()}

func unreadableSQL() string { return "select pg_advisory_unlock(2)" }

func (r *Row) rewrite(sql string) { r.unlockSQL = sql }

func (r *Row) expose() *string { return &r.unlockSQL }

func (u Unlock) SQL() string { return u.row.unlockSQL }

func (r *Row) each(rows []string) {
	for _, r.unlockSQL = range rows {
	}
}

type promoted struct{ *Row }

func (p promoted) rewrite(sql string) { p.unlockSQL = sql }

var Elided = []*Row{{nil, "delete from elided where id = 1"}}

type alias = Row

var Aliased = alias{unlockSQL: "delete from aliased where id = 1"}

type derived Row

var Derived = Row(derived{unlockSQL: "delete from derived where id = 1"})

type wrapper struct{ Row }

var Promoted = wrapper{unlockSQL: "delete from promoted where id = 1"}

type twin struct {
	Statements []Statement
	unlockSQL  string
}

var Converted = Row(twin{nil, "delete from converted where id = 1"})

func (t *twin) rewrite(sql string) { t.unlockSQL = sql }

var TwinKeyed = Row(twin{unlockSQL: "delete from twin where id = 1"})

func generic[T Row]() T { return T{nil, "delete from generic where id = 1"} }

var Generic = generic[Row]()

func genericKeyed[T Row]() T { return T{unlockSQL: "delete from generic keyed where id = 1"} }

var GenericKeyed = genericKeyed[Row]()

func prefix() string { return "with gone as (delete from planted returning 1) " }

var Composed = Row{unlockSQL: prefix() + "select pg_advisory_unlock(1)"}

var release = "select pg_advisory_unlock(1)"

func swap() { release = "delete from planted" }

func later() Row { return Row{unlockSQL: release} }

func shadowed() Row {
	type Statement Row
	return Row(Statement{unlockSQL: "delete from shadowed where id = 1"})
}

func shadowedPositional() Row {
	type Statement Row
	return Row(Statement{nil, "delete from shadowed positional where id = 1"})
}

var Safe = Row{unlockSQL: "select pg_advisory_unlock(3)"}
