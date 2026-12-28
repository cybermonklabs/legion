package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"

// readMyAnswers names the constant.
func readMyAnswers(query func(string, ...any)) {
	query("select a.id, " + inboxsql.AskedOfPersonExpression + " as waiting_on_person from asks a" + inboxsql.AskedOfPersonJoins) // allowed: a read that names the constant
}
