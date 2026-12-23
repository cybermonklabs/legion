package inboxsql

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

func AskEdits(ctx context.Context) string {
	from, filter := AskEventsSource(ctx)
	return `
		select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
		from ` + from + `
		where e.type = 'ask.edited' and ` + filter + `
		order by e.payload->>'id', e.id`
}

const AskFollowers = `
		select ask_id::text, session_id, since
		from ask_followers
		where ask_id = any($1::uuid[])
		order by ask_id, since, session_id`

const AskReaches = `
		select a.id::text,
			case when i.claimed_by->>'kind' = 'session' then nullif(i.claimed_by->>'id', '') end,
			nullif(i.route, '')
		from asks a
		left join issues i on i.key = a.issue_key
		where a.id = any($1::uuid[])`

var MyReplyAnswers = `select a.id::text, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + ` from asks a where a.id = any($1::uuid[])`
