package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const zzManySends = `
create temporary table issue_pick as select key, row_number() over (order by md5(key)) as n from public.issues;
create temporary table sends as
	select g as n, gen_random_uuid() as id, l.first + (l.last - l.first) * (g / 8500.0) as created_at,
		case when g % 5 > 0 then (select key from issue_pick p where p.n = 1 + (power(g * 7919 % 8500 / 8500.0, 3) * 5000)::int) end as issue_key,
		corpus.session(1 + g * 17) as session
	from generate_series(1, 8500) g cross join (select min(created_at) as first, max(created_at) as last from public.events) l;
insert into public.messages (id, issue_key, author, body, created_at, target)
	select id, issue_key, '{"kind": "user", "id": "alice"}', 'Send ' || n, created_at, 'session:' || session from sends;
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select (select max(id) from public.events) + row_number() over (order by s.n, k), s.issue_key, case when s.issue_key is null then 0 else 4000000 + 2 * s.n + k end,
		case k when 0 then 'message.created' else 'message.delivery' end, '{"kind": "user", "id": "alice"}',
		case k when 0 then jsonb_build_object('id', s.id, 'issue_key', s.issue_key, 'author', '{"kind": "user", "id": "alice"}'::jsonb, 'body', 'Send ' || s.n, 'target', 'session:' || s.session, 'in_reply_to', null)
			else jsonb_build_object('message_id', s.id, 'target', 'session:' || s.session, 'attempt', 1, 'delivery', 'steer', 'session_id', s.session, 'state', 'sent', 'duplicate', false, 'reply_id', null) end,
		false, s.created_at, s.created_at
	from sends s cross join generate_series(0, 1) k;
insert into public.message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, created_at)
	select id, 1, 'steer', session, md5(id::text), 'sent', created_at from sends;
drop table sends, issue_pick;`

const zzLaterAttempts = `
create temporary table later as
	select g as n, c.id as comment_id, c.issue_key, 'session:' || md5('later ' || g)::uuid::text as target, $1::timestamptz + interval '30 minutes' + g * interval '10 milliseconds' as created_at
	from generate_series(1, 20000) g join (select id, issue_key, row_number() over (order by id) as n, count(*) over () as many from public.comments
		where issue_key = (select issue_key from public.comments where issue_key <> $2 group by 1 order by count(*) desc limit 1)) c on c.n = 1 + g % c.many;
insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, created_at)
	select comment_id, target, 1, 'steer', substr(target, 9), md5(target), 'sent', created_at from later;
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select (select max(id) from public.events) + n, issue_key, 6000000 + n, 'comment.delivery', '{"kind": "session", "id": "zz"}',
		jsonb_build_object('comment_id', comment_id, 'target', target, 'attempt', 1, 'delivery', 'steer', 'state', 'sent', 'error', null, 'reply_id', null, 'duplicate', false, 'session_id', substr(target, 9), 'envelope_id', md5(target)),
		false, created_at, created_at from later;
drop table later;`

func TestZZIndexes(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(zzManySends)
	fmt.Printf("ZZCORPUS messages: %v\n", w.texts(`select format('%s attempts, %s receipts, %s of them of direct messages; %s events of no owner', (select count(*) from public.message_deliveries), count(*) filter (where type = 'message.delivery'), count(*) filter (where type = 'message.delivery' and issue_key is null), count(*) filter (where issue_key is null and artifact_id is null and project_key is null)) from public.events`))
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type in ('comment.delivery')`)
	const message = `create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type in ('message.delivery')`
	w.index(message)
	for _, table := range []string{"events", "messages", "message_deliveries", "comment_deliveries"} {
		w.exec("vacuum analyze public." + table)
	}
	r := newZZReader(w)
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 40) n`)
	answers := []zzRoute{{"an agent's answers", "/api/v1/agents/" + w.session + "/answers"}, {"another agent's answers", "/api/v1/agents/" + sessions[0] + "/answers"}}
	messages := []zzRoute{{"the large issue's messages", "/api/v1/issues/" + w.key + "/messages"}}
	others := zzEach("/api/v1/agents/", sessions, "/answers")
	comment, both := asof.ZZReceipts|asof.ZZSession, asof.ZZReceipts|asof.ZZMessages|asof.ZZSession
	asof.ZZSet(both)
	r.compare("both indexes", true, append(answers, messages...), others)
	asof.ZZSet(comment)
	r.compare("today's message lookup", false, append(answers, messages...), others)
	w.exec("drop index public.events_message_receipts")
	r.compare("no message index", false, append(answers, messages...), others)
	asof.ZZSet(both)
	r.compare("new text, no message index", false, append(answers, messages...), others)
	w.exec(zzLaterAttempts, w.times[0].at, w.key)
	w.exec("vacuum analyze public.comment_deliveries")
	w.exec("vacuum analyze public.events")
	w.stage("20,000 later attempts to other agents")
	asof.ZZSet(comment)
	r.compare("20,000 later, filter", false, answers, others)
	asof.ZZSet(asof.ZZReceipts)
	r.compare("20,000 later, no filter", false, answers, nil)
}
