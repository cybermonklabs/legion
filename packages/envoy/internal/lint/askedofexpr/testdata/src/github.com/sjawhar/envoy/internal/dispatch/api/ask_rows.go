package api

// askedOfPersonExpression is the one rule.
const askedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)` // allowed: the rule's one spelling, in ask_rows.go

// askedOfPersonJoins are the three joins the rule reads, the last its own.
const askedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	left join projects p on p.key = coalesce(i.project_key, ar.project_key)` // allowed: the join's one spelling, in ask_rows.go

// askReadColumns names the constant.
var askReadColumns = "a.id, " + askedOfPersonExpression + " as waiting_on_person" // allowed: a read that names the constant

// askWaitingOnPerson names the constant.
func askWaitingOnPerson(query func(string, ...any)) {
	query("select " + askedOfPersonExpression + " from asks a" + askedOfPersonJoins + " where a.id = $1") // allowed: a read that names the constant
}

func WaitingPairs() string { return "select " + askedOfPersonExpression }

func AskWaitsOn() string { return "select true" } // want `^askedofexpr: AskWaitsOn's query does not name askedOfPersonExpression`
