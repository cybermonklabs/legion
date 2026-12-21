package api // want `^askedofexpr: internal/dispatch/api/ask_rows\.go is gone from package api` `^askedofexpr: askReadColumns is no longer declared in package api` `^askedofexpr: listOpenAsks's query is no longer declared in package api` `^askedofexpr: myRepliesOwner is no longer declared in package api` `^askedofexpr: handAskOn's query is no longer declared in package api` `^askedofexpr: askWaitingOnPerson's query is no longer declared in package api: the reads this rule holds to askedOfPersonExpression have moved` `^askedofexpr: readMyAnswers's query is no longer declared in package api` `^askedofexpr: WaitingPairs's query is no longer declared in package api` `^askedofexpr: AskWaitsOn's query is no longer declared in package api`

// askedOfPersonExpression is declared here now, its text elsewhere.
const askedOfPersonExpression = "the rule"

func listInbox(query func(string, ...any)) {
	query("select a.id from asks a where " + askedOfPersonExpression + " = $1")
}
