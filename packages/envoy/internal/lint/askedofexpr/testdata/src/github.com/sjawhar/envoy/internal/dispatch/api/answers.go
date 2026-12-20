package api

// readMyAnswers names the constant.
func readMyAnswers(query func(string, ...any)) {
	query("select a.id, " + askedOfPersonExpression + " as waiting_on_person from asks a" + askedOfPersonJoins) // allowed: a read that names the constant
}
