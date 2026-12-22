package api

func inboxRowsQuery(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " = $1")
}

func openAsksStatement(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " is null")
}

// myRepliesNotOpenAsk names the constant in a value.
var myRepliesNotOpenAsk = " and " + askedOfPersonExpression + " = $1"
