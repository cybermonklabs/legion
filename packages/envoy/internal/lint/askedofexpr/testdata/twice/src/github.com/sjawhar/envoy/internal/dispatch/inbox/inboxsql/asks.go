package inboxsql // want `^askedofexpr: internal/dispatch/inbox/inboxsql/asks\.go spells the join the rule reads, the project reached through either owner 0 times, want it written once, there`

const AskedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)` // want `^askedofexpr: internal/dispatch/inbox/inboxsql/asks\.go spells the rule for which person an ask waits on 2 times, want it written once: name the constant AskedOfPersonExpression`

// The rule spelled again in a comment: coalesce(a.asked_of, i.assignee). // want `^askedofexpr: internal/dispatch/inbox/inboxsql/asks\.go spells the rule for which person an ask waits on 2 times`

var AskReadColumns = AskedOfPersonExpression

var myRepliesNotOpenAsk = AskedOfPersonExpression // allowed: each of inboxsql's two reads names the constant
