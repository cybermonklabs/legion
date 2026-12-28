// Package api holds locks of several rows, in the order of their table and in another one.
package api

const inTheirOrder = `order by e.kind, e.id for no key update of e` // allowed: a part that names no table

func lockRows(exec func(string, ...any)) {
	exec("select id from messages where id = any($1) order by created_at, id for no key update")                         // allowed: the table's order
	exec("with locked as (select e.id from v join embeddings e on e.id = v.id " + inTheirOrder + ") select from locked") // allowed: the table's order, in a constant
	exec("select 1 from public.messages m where m.id = any($1) order by m.created_at, m.id limit $2 for update of m")    // allowed: the table's order under a limit
	exec("select id from messages where id = $1 for update")                                                             // allowed: one row
	exec("select id from messages where done_at is null order by id limit 1 for update")                                 // allowed: one row
	exec("select id from messages order by id limit $1 for update skip locked")                                          // allowed: it waits for no row
	exec("select id from (select id from messages order by id) m for update")                                            // allowed: the order is not the lock's
	exec("select id from messages where id = any($1) order by id for no key update")                                     // want `^roworders: a statement locks rows of messages in the order "id", and roworders\.Orders gives \["created_at, id"\]`
	exec("with held as (select e.id from v join embeddings e on e.id = v.id order by e.id for update of e) select 1")    // want `^roworders: a statement locks rows of embeddings in the order "id"`
	exec("select id from reactions where id = any($1) order by id for update")                                           // want `^roworders: a statement locks rows of reactions in the order "id", and roworders\.Orders gives \[\]`
}
