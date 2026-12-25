package api

// handAskOn is the plant: the two-step spelling of the rule in place of the spliced constant.
func handAskOn(query func(string, ...any)) { // want `^askedofexpr: handAskOn's query does not name AskedOfPersonExpression: a read with its own copy of the rule answers a different person`
	query(`select coalesce(a.asked_of, i.assignee), i.assignee from asks a`) // want `^askedofexpr: internal/dispatch/api/ask_asked_of\.go spells the rule for which person an ask waits on, which is written once, in internal/dispatch/inbox/inboxsql/asks\.go: name the constant AskedOfPersonExpression`
}
