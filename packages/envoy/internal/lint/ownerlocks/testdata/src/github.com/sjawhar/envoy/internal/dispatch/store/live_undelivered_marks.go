package store

func repairUndeliveredMark(query func(string, ...any), ids []int64, issue string) {
	_, eventComplete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	query(`select id, (`+eventComplete+`) is true and copied_reader_people is not null,
		issue_key = $2 or (issue_key is null and exists (select from public.artifacts a where a.id = events.artifact_id and a.issue_key = $2))
		from public.events where id = any($1::bigint[]) order by id for key share nowait`, ids, issue)
}

func plainScalar() (string, string) {
	return "", "project_key is not null"
}

func readableUnderAnyName(query func(string, ...any)) {
	_, complete := plainScalar()
	{
		complete := opaqueText()
		_ = complete
	}
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`)
}

func ownerLockedOutsideFragment(query func(string, ...any)) {
	_, complete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	query(`select (` + complete + `) from events join artifacts on true for key share`) // want `^ownerlocks: the statement in ownerLockedOutsideFragment takes a row lock on`
}

func ownerUpdatedOutsideFragment(query func(string, ...any)) {
	_, complete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	query(`select (` + complete + `) from asks for update`) // want `^ownerlocks: the statement in ownerUpdatedOutsideFragment locks a row of`
}

func branchLocksOwner(classes RowSecurityList) string {
	expression := "project_key is not null"
	if classes.HoldsOwner("events") {
		expression += " and exists (select from projects for share)" // want `^ownerlocks: the statement in branchLocksOwner takes a row lock on`
	}
	return expression
}

func changedBuilderBranch(query func(string, ...any)) {
	complete := branchLocksOwner(RowSecurityClasses)
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in changedBuilderBranch takes a row lock on`
}

func helperLocksOwner() string {
	return "project_key is not null and " + lockingHelper()
}

func lockingHelper() string {
	return "exists (select from issues for share)" // want `^ownerlocks: the statement in lockingHelper takes a row lock on`
}

func changedBuilderHelper(query func(string, ...any)) {
	complete := helperLocksOwner()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in changedBuilderHelper takes a row lock on`
}

func closesProjection() string {
	return "true) from artifacts for share; select (true" // want `^ownerlocks: the statement in closesProjection takes a row lock on`
}

func fragmentLeavesProjection(query func(string, ...any)) {
	complete := closesProjection()
	query(`select (` + complete + `), exists (select from artifacts) from events for key share`) // want `^ownerlocks: the statement in fragmentLeavesProjection takes a row lock on`
}
