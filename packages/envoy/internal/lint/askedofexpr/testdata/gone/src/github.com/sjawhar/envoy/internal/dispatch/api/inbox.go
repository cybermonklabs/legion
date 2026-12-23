package api // want `^askedofexpr: readInboxAsks's query is no longer declared in package api` `^askedofexpr: listOpenAsks's query is no longer declared in package api` `^askedofexpr: handAskOn's query is no longer declared in package api` `^askedofexpr: askWaitingOnPerson's query is no longer declared in package api: the reads this rule holds to AskedOfPersonExpression have moved` `^askedofexpr: readMyAnswers's query is no longer declared in package api` `^askedofexpr: WaitingPairs's query is no longer declared in package api` `^askedofexpr: AskWaitsOn's query is no longer declared in package api`

import "github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

func listInbox(query func(string, ...any)) {
	query("select a.id from asks a where " + inboxsql.AskedOfPersonExpression + " = $1")
}
