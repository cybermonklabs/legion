// Package inboxsql spells the rule's join once, but as an inner join.
package inboxsql

// AskedOfPersonExpression is the one rule.
const AskedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)`

// AskedOfPersonJoins drops an ask whose project nothing reaches.
const AskedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	join projects p on p.key = coalesce(i.project_key, ar.project_key)` // want `^askedofexpr: internal/dispatch/inbox/inboxsql/asks\.go spells the join the rule reads, the project reached through either owner in another join than a left join of projects p`

// AskReadColumns names the constant.
var AskReadColumns = "a.id, " + AskedOfPersonExpression + " as waiting_on_person"

// myRepliesNotOpenAsk names the constant in a value.
var myRepliesNotOpenAsk = " and " + AskedOfPersonExpression + " = $1"
