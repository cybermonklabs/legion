package inboxsql

import (
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

// MyReplyAnswers reads the answer of each of the asks $1 names for asks.ReadAnswer, for a thread row
// whose newest write by somebody else is its ask's answer.
var MyReplyAnswers = `
		select a.id::text, a.row_state, a.node_answer
		from ` + askrows.Judged(askrows.ID, askrows.RowState, askrows.NodeAnswer) + ` a where a.id = any($1::uuid[])`
