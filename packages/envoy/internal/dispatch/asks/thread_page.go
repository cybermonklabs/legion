package asks

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
)

// ThreadPageStatements select a page of the asks on an issue by the last activity in their threads,
// for each state that the page takes.
var ThreadPageStatements = map[string]string{
	StateAll:           threadPageStatement(``),
	rows.StateOpen:     threadPageStatement(` and a.node_open`),
	rows.StateAnswered: threadPageStatement(` and a.state = 'answered'`),
	rows.StateResolved: threadPageStatement(` and a.state = 'resolved'`),
}

func lastActivity(replied string) string {
	return `greatest(a.created_at, ` + replied + `,
   regexp_replace(a.answered_at_text, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(a.resolution->>'at', '(\.\d{6})\d+', '\1')::timestamptz)`
}

func wroteIn(who string) string {
	return `(` + threadpage.WrittenBy("a.author", who) + `
    or exists (select 1 from comments c where c.ask_id = a.id and ` + threadpage.WrittenBy("c.author", who) + `)
    or user_threads_login(a.answered_by) = user_threads_login(` + who + `)
    or ` + threadpage.WrittenBy("(a.resolution->'actor')", who) + `)`
}

func threadPageStatement(inState string) string {
	return `
 with threads as (
  select a.id, ` + lastActivity(`c.last_at`) + ` as last_activity_at
  from ` + rows.Judged(rows.ID, rows.IssueKey, rows.Author, rows.CreatedAt, rows.State, rows.NodeOpen,
		rows.AnsweredBy, rows.AnsweredAtText, rows.Resolution) + ` a
  left join lateral (
   select max(c.created_at) as last_at, bool_or(` + threadpage.AuthorMatches("c.author") + `) as replied
   from comments c where c.ask_id = a.id
  ) c on true
  where a.issue_key = $1` + inState + `
   and ($2 = '' or ` + threadpage.AuthorMatches("a.author") + `
    or c.replied
    or user_threads_login(a.answered_by) = user_threads_login($2)
    or ` + threadpage.AuthorMatches("(a.resolution->'actor')") + `)
 )` + threadpage.Select
}

// ThreadPageUnchecked selects a page of the asks on an issue, by the last activity in their threads. Picked
// reads them.
func (r *Reads) ThreadPageUnchecked(ctx context.Context, key, state string, page threadpage.Page) (threadpage.Selected, error) {
	return threadpage.Read(ctx, r.db, ThreadPageStatements[state], page.Args(key)...)
}
