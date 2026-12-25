// Package fields holds statements whose SQL a string field or an element of a package-level map
// gives, or the string result of a call with two results, and what the summary keeps of the
// stores, literals and calls the census admits such a text by.
package fields // want `field literals fields\.table\.name: "jobs" "steps"` `field literals fields\.table\.note: unread ""` `field stores fields\.table\.note` `map fields\.kinds constant` `map fields\.moved constant` `map fields\.built unread` `map writes fields\.moved` `called fields\.Rewrite`

import (
	"context"

	"example.com/pool"
)

type table struct {
	name string
	note string
}

var tables = []table{{name: "steps"}, {name: "jobs", note: noteOf()}}

func noteOf() string { return "a note" }

// forget stores into note.
func forget(t *table) { t.note = "" }

var (
	kinds = map[string]string{"step": "steps", "job": "jobs"}
	moved = map[string]string{"a": "b"}
	built = map[string]string{"c": noteOf()}
)

// move writes moved.
func move() { moved["c"] = "d" }

// Rewrite is a function of the module the package calls.
func Rewrite(ctx context.Context) context.Context { return ctx }

func Send(ctx context.Context, p *pool.Pool, t table, kind string) {
	p.Exec(Rewrite(ctx), "select 1 from "+t.name)         // want `sent join\(const field:fields\.table\.name\)`
	p.Exec(ctx, "select 1 from "+kinds[kind]+built[kind]) // want `sent join\(join\(const elem:fields\.kinds\) elem:fields\.built\)`
	query, held := statementOf(kind)
	if held {
		p.Exec(ctx, query) // want `sent all\(call\(param\)\)`
	}
}

func statementOf(kind string) (string, bool) {
	return "select 1 from " + kinds[kind], true
}
