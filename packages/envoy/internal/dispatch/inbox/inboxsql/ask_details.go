package inboxsql

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// AskEdits reads every rewording of the asks $1 (text[]) names from their ask.edited events,
// oldest first within an ask, from the events AskEventsSource gives under ctx: at a cut, each ask's
// own events at the cut.
func AskEdits(ctx context.Context) string {
	from, filter := AskEventsSource(ctx)
	return `
		select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
		from ` + from + `
		where e.type = 'ask.edited' and ` + filter + `
		order by e.payload->>'id', e.id`
}

// AskFollowers reads the sessions following each of the asks $1 (uuid[]) names, at the cut where ctx has one.
func AskFollowers(ctx context.Context) string {
	from := `ask_followers where ask_id = any($1::uuid[])`
	if cut, atCut := asof.CutFrom(ctx); atCut {
		from = `(` + asof.AskFollowersAt(`$1::uuid[]`, cut.Literal()) + `) followed`
	}
	return `
		select ask_id::text, session_id, since
		from ` + from + `
		order by ask_id, since, session_id`
}

// AskReaches reads, for each of the asks $1 names, the actor holding the claim on its issue,
// only while a session holds it (the outbox's claimant route), and its issue's route; a project
// document's ask joins no issue, so both are null. It reads the whole actor, because an id alone does
// not tell who may see the session. A caller names asks that it has read, and an ask keeps its issue, so
// the asks come from their own table at a cut too: their shadow would work out the past of each.
const AskReaches = `
		select a.id::text,
			case when i.claimed_by->>'kind' = 'session' then i.claimed_by end,
			nullif(i.route, '')
		from public.asks a
		left join issues i on i.key = a.issue_key
		where a.id = any($1::uuid[])`

// MyReplyAnswers reads the answer of each of the asks $1 names as its row and its node hold it
// (asks.ReadAnswer reads the pair), for a thread row whose newest write by somebody else is its
// ask's answer.
var MyReplyAnswers = `select a.id::text, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + ` from asks a where a.id = any($1::uuid[])`
