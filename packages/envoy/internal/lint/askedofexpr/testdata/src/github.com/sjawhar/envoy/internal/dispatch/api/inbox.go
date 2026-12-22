package api

func listInbox(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " = $1")
}

func listOpenAsks(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " is null")
}

// myRepliesNotOpenAsk names the constant in a value.
var myRepliesNotOpenAsk = " and " + askedOfPersonExpression + " = $1"
