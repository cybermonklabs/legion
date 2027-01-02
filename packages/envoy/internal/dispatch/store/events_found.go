package store

import "strings"

// EventsFound is the from item alias of the events whose ids the named key functions find for ids, a text[] expression.
//
// Each function searches its index as the tables' owner, and the events are then looked up by their ids: PostgreSQL takes
// an array that it does not know to hold ten ids, and the rows of a function for a thousand. Offset 0 keeps the conditions
// of the statement out of that lookup, where they would name the predicate of a partial index that the planner then reads
// whole.
func EventsFound(alias, ids string, functions ...string) string {
	keys := make([]string, len(functions))
	for at, function := range functions {
		keys[at] = `select found.id from public.` + function + `(` + ids + `) found`
	}
	return `(
			select one.id, one.type, one.actor, one.created_at, one.payload from events one
			where one.id = any(array(` + strings.Join(keys, ` union all `) + `)) offset 0) ` + alias
}
