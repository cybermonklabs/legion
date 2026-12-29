package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ZZText is one statement of a block, whole or with a part taken out.
type ZZText struct {
	Name, SQL string
	Rows      bool
}

// ZZTexts are the statements of a block for the tester's plan (never merged).
func ZZTexts() []ZZText {
	cut := func(text, old, with string) string {
		if strings.Count(text, old) != 1 {
			panic("the part stands not once: " + old[:min(80, len(old))])
		}
		return strings.Replace(text, old, with, 1)
	}
	noFunction := cut(issueFactsQuery, `cardinality(issue_unmet_blockers(jsonb_build_object(l.target_key, `+store.IssueBlockerFact("t", "t", "k.key")+`))) > 0`, `false`)
	noJoin := cut(cut(noFunction, store.IssueBlockerDecisionJoin("t"), ``), `t_delivery.integrations, t_delivery.qualified, t_delivery.owed, t_delivery.close_disposition`, `0::bigint as integrations, 0::bigint as qualified, 0::bigint as owed, null::text as close_disposition`)
	joinOnly := cut(cut(issueFactsQuery, store.IssueBlockerDecisionJoin("t"), ``), `t_delivery.integrations, t_delivery.qualified, t_delivery.owed, t_delivery.close_disposition`, `0::bigint as integrations, 0::bigint as qualified, 0::bigint as owed, null::text as close_disposition`)
	return []ZZText{
		{Name: "rows", SQL: issueRowsQuery, Rows: true},
		{Name: "rows, no look for the close", SQL: cut(issueRowsQuery, cancelledCloseSequence, `0::bigint`), Rows: true},
		{Name: "facts", SQL: issueFactsQuery},
		{Name: "facts, function not called", SQL: noFunction},
		{Name: "facts, delivery not joined", SQL: joinOnly},
		{Name: "facts, neither", SQL: noJoin},
	}
}

// ZZSettings are the settings of a block's transaction.
const ZZSettings = "select " + preferIndexReads
