// Package api holds six of the eight reads, with the shared rule declared in inboxsql.
package api

import "github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

func readInboxAsks(query func(string, ...any)) {
	query("select a.id from asks a" + inboxsql.AskedOfPersonJoins + " where " + inboxsql.AskedOfPersonExpression + " = $1")
}

func listOpenAsks(query func(string, ...any)) {
	query("select a.id from asks a" + inboxsql.AskedOfPersonJoins + " where " + inboxsql.AskedOfPersonExpression + " is null")
}

// askWaitingOnPerson names the constant.
func askWaitingOnPerson(query func(string, ...any)) {
	query("select " + inboxsql.AskedOfPersonExpression + " from asks a" + inboxsql.AskedOfPersonJoins + " where a.id = $1") // allowed: a read that names the constant
}

func WaitingPairs() string { return "select " + inboxsql.AskedOfPersonExpression }
