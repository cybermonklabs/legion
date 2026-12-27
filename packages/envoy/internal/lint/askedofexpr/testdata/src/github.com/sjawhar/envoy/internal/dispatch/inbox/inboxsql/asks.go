// Package inboxsql holds the rule for which person an ask waits on, spelled once, and the two of
// the seven reads that are the Inbox's own fragments.
package inboxsql

import "github.com/sjawhar/envoy/internal/dispatch/store"

// AskedOfPersonExpression is the one rule.
const AskedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)` // allowed: the rule's one spelling, in inboxsql's asks.go

// AskedOfPersonJoins are the three joins the rule reads, the last its own.
var AskedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	left join projects p on p.key = ` + store.FallbackKey("i.project_key", "ar.project_key")

// AskReadColumns names the constant.
var AskReadColumns = "a.id, " + AskedOfPersonExpression + " as waiting_on_person" // allowed: a read that names the constant

// myRepliesNotOpenAsk names the constant in a value.
var myRepliesNotOpenAsk = " and " + AskedOfPersonExpression + " = $1" // allowed: a read that names the constant
