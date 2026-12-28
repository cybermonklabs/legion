package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const zzEdits = `
create table corpus.edits as
	select c.id, c.issue_key, c.artifact_id, e.payload, c.body as old, 'edited ' || c.body as new,
		e.created_at + (1 + abs(hashtext(c.id::text)) % 259200) * interval '1 second' as at,
		(select max(id) from public.events) + row_number() over (order by e.id) as event, row_number() over (order by e.id) as n
	from public.comments c join public.events e on e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
	where abs(hashtext('e' || c.id::text)) % 1000 < 34 and c.deleted_at is null;
insert into public.post_body_history (comment_id, body, edited_by, edited_at) select id, old, '{"kind": "session", "id": "zz"}', at from corpus.edits;
update public.comments c set body = e.new, edited_at = e.at from corpus.edits e where e.id = c.id;
insert into public.events (id, issue_key, artifact_id, seq, type, actor, payload, notify, published_at, created_at)
	select event, issue_key, artifact_id, 3000000 + n, 'comment.edited', '{"kind": "session", "id": "zz"}', payload || jsonb_build_object('body', new, 'edited_at', at), false, at, at + interval '3 milliseconds' from corpus.edits;
`

func TestZZPosts(t *testing.T) {
	zzNow, zzStatements = true, true
	w := newZZWorld(t)
	w.exec(zzEdits)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	w.exec("vacuum analyze public.comments")
	r := newZZReader(w)
	fmt.Printf("ZZCORPUS edits: %v\n", w.texts(`select format('%s comments edited, %s of them on the large issue, %s after the recent time, %s after the middle', count(*), count(*) filter (where issue_key = $1), count(*) filter (where at > $2), count(*) filter (where at > $3)) from corpus.edits`, w.key, w.times[0].at, w.times[1].at))
	sized := w.texts(`select issue_key from (select issue_key, count(*) as n from public.comments where issue_key is not null group by 1) c order by abs(n - 2000), abs(n - 1000) limit 1`)
	parent := w.texts(`select parent_key from public.issues where parent_key is not null group by 1 order by count(*) desc, 1 limit 1`)
	fmt.Printf("ZZCORPUS the parent %v\n", w.texts(`select format('%s with %s children', parent_key, count(*)) from public.issues where parent_key = $1 group by parent_key`, parent[0]))
	keys := w.texts(`select i.key from public.issues i where exists (select from public.comments c where c.issue_key = i.key) order by md5(i.key) limit 60`)
	edited := w.texts(`select issue_key from corpus.edits where issue_key is not null and issue_key <> $1 group by 1 order by count(*) desc limit 20`, w.key)
	posts := w.texts(`select id::text from public.messages order by md5(id::text) limit 40`)
	comments := w.texts(`select id::text from corpus.edits order by md5(id::text) limit 40`)
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 12) n`)
	routes := []zzRoute{
		{"the large issue's comments", "/api/v1/issues/" + w.key + "/comments"},
		{"comments of " + sized[0], "/api/v1/issues/" + sized[0] + "/comments"},
		{"an agent's answers", "/api/v1/agents/" + w.session + "/answers"},
		{"the large issue", "/api/v1/issues/" + w.key},
		{"the parent of most", "/api/v1/issues/" + parent[0]},
		{"a small issue", "/api/v1/issues/" + keys[0]},
		{"the large issue's messages", "/api/v1/issues/" + w.key + "/messages"},
	}
	others := slices.Concat(zzEach("/api/v1/issues/", append(keys, edited...), "/comments"), zzEach("/api/v1/issues/", keys, ""),
		zzEach("/api/v1/messages/", posts, ""), zzEach("/api/v1/comments/", comments, ""), zzEach("/api/v1/agents/", sessions, "/answers"))
	receipts := asof.ZZReceipts | asof.ZZMessages | asof.ZZSession
	asof.ZZSet(0)
	for _, at := range w.times {
		r.same("today", true, at, others[:len(others)-len(sessions)])
	}
	w.stage("today's small answers")
	asof.ZZSet(receipts)
	for _, at := range w.times {
		r.same("receipts", false, at, others)
	}
	for _, at := range w.times {
		r.same("receipts", true, at, zzEach("/api/v1/agents/", sessions, "/answers"))
	}
	r.compare("receipts", true, routes, nil)
	asof.ZZSet(receipts | asof.ZZPostOnce)
	r.compare("receipts, one lookup", false, routes, others)
	asof.ZZSet(receipts | asof.ZZPostOnce | asof.ZZCount)
	r.compare("those and a count", false, routes[3:4], others)
	asof.ZZSet(receipts | asof.ZZPostOnce | asof.ZZCount | asof.ZZCountRow)
	r.compare("count by the row's time", false, routes[3:6], others)
}
