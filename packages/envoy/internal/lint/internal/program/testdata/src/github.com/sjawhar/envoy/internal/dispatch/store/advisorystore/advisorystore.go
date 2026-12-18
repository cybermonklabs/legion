package advisorystore // want package:`\Q") internal/dispatch/store/advisorystore (declares 3, registry "select pg_advisory_xact_lock($1, hashtext($2))" "select pg_try_advisory_xact_lock($1)"): advisorystore.LockProjectCopies {copylock}; advisorystore.Take.Exec {iface advisorystore.Execer.Exec recv 1 registry, 0 advisorystore.Execer.Exec -> nothing arg 1 registry holds 0 as 0}; type advisorystore.Take {Exec}}\E$`

import "context"

// Statement is a row's statement.
type Statement struct {
	Mode  int
	Scope int
	sql   string
}

const projectCopiesSQL = `select   pg_advisory_xact_lock($1,
	hashtext($2))`

// rows are the registry's statements: one written in place, one keyed, and one that names no sql.
var rows = []Statement{{1, 1, projectCopiesSQL}, {Mode: 2, sql: "select pg_try_advisory_xact_lock($1)"}, {Mode: 3}}

// Execer sends a statement.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

// Take is one take of a row's lock.
type Take struct{ statement Statement }

// LockProjectCopies is the take of a project's copy lock.
func LockProjectCopies(project string) Take { return Take{statement: rows[0]} }

// Embed gives the take a statement of the caller's.
func (t Take) Embed(sql string) Take {
	t.statement.sql = sql
	return t
}

// Exec sends the take on q.
func (t Take) Exec(ctx context.Context, q Execer) error { return q.Exec(ctx, t.statement.sql) }
