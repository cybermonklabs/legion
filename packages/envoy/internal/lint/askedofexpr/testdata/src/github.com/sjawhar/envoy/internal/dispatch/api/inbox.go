package api

func inboxRowsQuery(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " = $1")
}

func openAsksStatement(query func(string, ...any)) {
	query("select a.id from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " is null")
}

// myRepliesOwner names the constant in a value.
var myRepliesOwner = " and " + askedOfPersonExpression + " = $1"

// askPartyRead names the constant in a value.
var askPartyRead = "select exists (select 1 from asks a" + askedOfPersonJoins + " where " + askedOfPersonExpression + " = $1)"
