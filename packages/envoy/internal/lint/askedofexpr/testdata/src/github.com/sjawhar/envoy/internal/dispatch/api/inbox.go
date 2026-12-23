// Package api holds five of the seven reads, each naming the rule's constant from inboxsql.
package api

import "github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

func inboxRowsQuery(query func(string, ...any)) {
	query("select a.id from asks a" + inboxsql.AskedOfPersonJoins + " where " + inboxsql.AskedOfPersonExpression + " = $1")
}

func openAsksStatement(query func(string, ...any)) {
	query("select a.id from asks a" + inboxsql.AskedOfPersonJoins + " where " + inboxsql.AskedOfPersonExpression + " is null")
}

// askWaitingOnPerson names the constant.
func askWaitingOnPerson(query func(string, ...any)) {
	query("select " + inboxsql.AskedOfPersonExpression + " from asks a" + inboxsql.AskedOfPersonJoins + " where a.id = $1") // allowed: a read that names the constant
}
