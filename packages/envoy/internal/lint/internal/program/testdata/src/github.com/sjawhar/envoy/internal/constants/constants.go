// Package constants holds statements whose SQL is no constant the fold reads: a local and a
// function's result that only ever hold constants, whose texts the summary keeps; a local a call
// it cannot read feeds, whose it keeps none of; and such a local handed to a function of the
// module, whose texts the call's argument keeps. Each statement keeps the text it is built from
// (Sent), and each function with a string result and each declaration its literals (Pieces).
package constants // want `pieces constants\.statementOf: "select 2" "select 3"` `pieces constants\.tableOf: "select \* from "` `pieces constants\.steps: "steps"`

import (
	"context"

	"example.com/pool"
)

const steps = "steps"

func Local(ctx context.Context, p *pool.Pool, held bool) {
	query := "select 1 from " + steps
	if held {
		query = "update steps set held = true"
	}
	p.Exec(ctx, query) // want `sql texts "select 1 from steps" "update steps set held = true"` `sent all\(all\(const decl\) const\)`
}

func Returned(ctx context.Context, p *pool.Pool, held bool) {
	p.Exec(ctx, statementOf(held)) // want `sql texts "select 2" "select 3"` `sent call\(param\)`
}

func statementOf(held bool) string {
	if held {
		return "select 2"
	}
	statement := "select 3"
	return statement
}

func Fed(ctx context.Context, p *pool.Pool, name string) {
	query := "select 4"
	if name != "" {
		query = tableOf(name)
	}
	p.Exec(ctx, query) // want `sql unread` `sent all\(const call\(param\)\)`
}

func tableOf(name string) string { return "select * from " + name }

func Handed(ctx context.Context, p *pool.Pool, held bool) {
	query := "select 5"
	if held {
		query = "select 6"
	}
	send(ctx, p, query) // want `arg 2 texts "select 5" "select 6"`
}

func send(ctx context.Context, p *pool.Pool, sql string) {
	p.Exec(ctx, sql) // want `sql param 2` `sent param`
}
