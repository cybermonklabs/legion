package api

import "strings"

// ZZSettings are the settings of a page's transaction (the tester's, never merged).
const ZZSettings = plainReadSettings + ", " + preferIndexReads

// ZZStreamSettings are the plan settings of a stream's transaction.
const ZZStreamSettings = "select " + issueStreamPlanSettings

// ZZTexts are the facts of a block: whole, without the cancelled closes, and with these looked up for each key.
func ZZTexts() map[string]string {
	read := issueFactReads[issueFactCancelledClose].from
	if strings.Count(issueFactsQuery, read) != 1 {
		panic("the part stands not once")
	}
	return map[string]string{
		"1 as it is":            issueFactsQuery,
		"2 no cancelled closes": strings.Replace(issueFactsQuery, read, `listed k cross join (select 0::bigint as seq) c where false`, 1),
		"3 looked up for each key": strings.Replace(issueFactsQuery, read, `listed k cross join lateral (
				select c.seq from events c
				where c.issue_key = k.key and c.type = 'issue.closed' and c.payload #>> '{close,disposition}' = 'cancelled'
				order by c.seq desc limit 1
			) c
			where not exists (
				select from events later where later.issue_key = k.key and later.type = 'issue.closed' and later.seq > c.seq
			)`, 1),
	}
}
