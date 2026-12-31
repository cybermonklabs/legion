package inboxsql

import (
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
)

// MyReplyAnswers reads the answer of each of the asks $1 names as its row and its node hold it
// (asks.ReadAnswer reads the pair), for a thread row whose newest write by somebody else is its
// ask's answer.
var MyReplyAnswers = `
		select a.id::text, a.row_state, a.row_answer, a.node_answer
		from ` + askrows.Judged(askrows.ID, askrows.RowState, askrows.RowAnswer, askrows.NodeAnswer) + ` a where a.id = any($1::uuid[])`
