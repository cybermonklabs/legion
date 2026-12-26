package store

var predicate string
var changePredicate func() int

func buildPredicate() string {
	predicate = "true"
	ignored := changePredicate()
	_ = ignored
	return predicate
}

func ownerLockThroughChangedGlobal(query func(string, ...any)) {
	complete := buildPredicate()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in ownerLockThroughChangedGlobal takes a row lock on`
}

func buildNestedPredicate() string {
	return buildPredicate()
}

func ownerLockThroughNestedGlobal(query func(string, ...any)) {
	complete := buildNestedPredicate()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in ownerLockThroughNestedGlobal takes a row lock on`
}

func buildGlobalArgument() string {
	predicate = "true"
	ignored := changePredicate()
	_ = ignored
	return runtimeText(predicate)
}

func globalPassedToBuilder(query func(string, ...any)) {
	complete := buildGlobalArgument()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in globalPassedToBuilder takes a row lock on`
}

func earlierParameterUse(query func(string, ...any), complete string) {
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in earlierParameterUse takes a row lock on`
	n, complete := plainScalar()
	_, _ = n, complete
}

func earlierVariableUse(query func(string, ...any)) {
	var complete = opaqueText()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in earlierVariableUse takes a row lock on`
	n, complete := plainScalar()
	_, _ = n, complete
}

func reusedParameterAfterAssignment(query func(string, ...any), complete string) {
	n, complete := plainScalar()
	_ = n
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in reusedParameterAfterAssignment takes a row lock on`
}

func localFragmentIgnoresGlobalCallback(query func(string, ...any)) {
	complete := localPredicate()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`)
}

func localPredicate() string {
	predicate := "true"
	ignored := changePredicate()
	_ = ignored
	return predicate
}
