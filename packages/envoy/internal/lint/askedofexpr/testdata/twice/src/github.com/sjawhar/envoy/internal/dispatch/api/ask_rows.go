package api // want `^askedofexpr: internal/dispatch/api/ask_rows\.go spells the join the rule reads, the project reached through either owner 0 times, want it written once, there`

const askedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)` // want `^askedofexpr: internal/dispatch/api/ask_rows\.go spells the rule for which person an ask waits on 2 times, want it written once: name the constant askedOfPersonExpression`

// The rule spelled again in a comment: coalesce(a.asked_of, i.assignee). // want `^askedofexpr: internal/dispatch/api/ask_rows\.go spells the rule for which person an ask waits on 2 times`

var askReadColumns = askedOfPersonExpression

var myRepliesOwner = askedOfPersonExpression

func listInbox() string { return askedOfPersonExpression }

func listOpenAsks() string { return askedOfPersonExpression }

func handAskOn() string { return askedOfPersonExpression }

func askWaitingOnPerson() string { return askedOfPersonExpression }

func readMyAnswers() string { return askedOfPersonExpression }

func WaitingPairs() string { return askedOfPersonExpression }

func AskWaitsOn() string { return askedOfPersonExpression }
