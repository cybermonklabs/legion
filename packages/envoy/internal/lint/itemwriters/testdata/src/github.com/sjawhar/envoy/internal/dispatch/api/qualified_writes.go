package api

import "fmt"

// qualifiedWrite writes item rows and tables the rule cannot read, each table qualified by ONLY
// or by a schema, a quoted schema or a format verb: each is read as the same write unqualified.
func qualifiedWrite(exec func(string, ...any), schema, table string) {
	exec("update public.comments set body = $2 where id = $1")         // want `^itemwriters: internal/dispatch/api/qualified_writes\.go qualifiedWrite writes an item row.*"update public\.comments set body = \$2 where id = \$1"`
	exec(`delete from only "public".asks where id = $1`)               // want `^itemwriters: .* qualifiedWrite writes an item row.*"delete from only \\"public\\"\.asks where id = \$1"`
	exec(fmt.Sprintf("insert into public.%s (id) values ($1)", table)) // want `^itemwriters: .* qualifiedWrite writes an item row, or a table the rule cannot read`
	exec(fmt.Sprintf("update %s.%s set body = $2", schema, table))     // want `^itemwriters: .* qualifiedWrite writes an item row, or a table the rule cannot read`
	exec("update public." + table + " set body = $2 where id = $1")    // want `^itemwriters: .* qualifiedWrite writes an item row.*"update public\.<a table the rule cannot read>"`
	exec(`delete from "upkeep_proof".` + table + ` where id = $1`)     // want `^itemwriters: .* qualifiedWrite writes an item row.*"delete from \\"upkeep_proof\\"\.<a table the rule cannot read>"`
	exec("insert into public." + table + " (id) values ($1)")          // want `^itemwriters: .* qualifiedWrite writes an item row.*"insert into public\.<a table the rule cannot read>"`
}

// qualifiedOthers reads the same tables qualified, and runs other verbs on them.
func qualifiedOthers(exec func(string, ...any), table string) {
	exec("select body from public.comments where id = $1")                    // allowed: a read
	exec("select id from public." + table + " where id = $1")                 // allowed: a read of a table the rule cannot read
	exec("analyze public." + table)                                           // allowed: another verb
	exec("alter table public." + table + " set (autovacuum_enabled = false)") // allowed: another verb
	exec(fmt.Sprintf("create index on public.%s (id)", table))                // allowed: another verb
}
