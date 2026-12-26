package store

import "github.com/jackc/pgx/v5"

var opaqueText func() string

func runtimeText(text string) string {
	return "project_key is not null and " + text
}

func runtimeArgument(query func(string, ...any), text string) {
	complete := runtimeText(text)
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in runtimeArgument takes a row lock on`
}

func unreadCall() string {
	return "project_key is not null and " + opaqueText()
}

func unreadBuilderCall(query func(string, ...any)) {
	complete := unreadCall()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in unreadBuilderCall takes a row lock on`
}

func unreadLoop() string {
	expression := "true"
	for range 2 {
		expression += " and true"
	}
	return expression
}

func unreadBuilderLoop(query func(string, ...any)) {
	complete := unreadLoop()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in unreadBuilderLoop takes a row lock on`
}

func unreadClosure() string {
	expression := "true"
	changed := func() bool {
		expression = opaqueText()
		return true
	}()
	if changed {
		return expression
	}
	return "false"
}

func unreadBuilderClosure(query func(string, ...any)) {
	complete := unreadClosure()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in unreadBuilderClosure takes a row lock on`
}

func reassignedFragment(query func(string, ...any)) {
	_, complete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	complete = opaqueText()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in reassignedFragment takes a row lock on`
}

func addressedFragment(query func(string, ...any), change func(*string)) {
	_, complete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	change(&complete)
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in addressedFragment takes a row lock on`
}

func trailingFragment(query func(string, ...any), tail string) {
	_, complete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	query(`select (` + complete + `), exists (select from artifacts) from events for key share ` + tail) // want `^ownerlocks: the statement in trailingFragment takes a row lock on`
}

func relationIdentifier() string {
	return "exists (select from " + pgx.Identifier{opaqueText()}.Sanitize() + " for share)"
}

func identifierNamesRelation(query func(string, ...any)) {
	complete := relationIdentifier()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in identifierNamesRelation takes a row lock on`
}

func literalIdentifier() string {
	return "$$" + pgx.Identifier{opaqueText()}.Sanitize() + "$$ is not null"
}

func identifierInsideLiteral(query func(string, ...any)) {
	complete := literalIdentifier()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in identifierInsideLiteral takes a row lock on`
}

func comparedIdentifier() string {
	key := pgx.Identifier{opaqueText()}.Sanitize()
	if key == `"owner"` {
		return "exists (select from projects for share)" // want `^ownerlocks: the statement in comparedIdentifier takes a row lock on`
	}
	return "true"
}

func identifierDecidesBranch(query func(string, ...any)) {
	complete := comparedIdentifier()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in identifierDecidesBranch takes a row lock on`
}

func parenthesizedIdentifier() string {
	if (pgx.Identifier{opaqueText()}).Sanitize() == `"owner"` {
		return "exists (select from projects for share)" // want `^ownerlocks: the statement in parenthesizedIdentifier takes a row lock on`
	}
	return "true"
}

func parenthesizedIdentifierDecidesBranch(query func(string, ...any)) {
	complete := parenthesizedIdentifier()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in parenthesizedIdentifierDecidesBranch takes a row lock on`
}
