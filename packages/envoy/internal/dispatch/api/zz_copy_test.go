package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const zzBusyMessage = `
create table public.zz_busy as select m.id, m.issue_key, m.target, m.created_at, $1::text as session from public.messages m
	join public.message_deliveries d on d.message_id = m.id where d.session_id = $1 and m.issue_key is not null
	and m.created_at < $2::timestamptz - interval '1 day' order by m.created_at desc limit 1;
insert into public.message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, created_at)
	select id, 1 + g, 'steer', session, md5(id::text || g), 'sent', created_at + g * interval '20 seconds' from public.zz_busy cross join generate_series(1, 300) g;
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select (select max(id) from public.events) + row_number() over (order by g), issue_key, 7000000 + g,
		case when g <= 300 then 'message.delivery' else 'message.edited' end, '{"kind": "user", "id": "alice"}',
		case when g <= 300 then jsonb_build_object('message_id', id, 'target', target, 'attempt', 1 + g, 'delivery', 'steer', 'session_id', session, 'state', 'sent', 'duplicate', false, 'reply_id', null)
			else jsonb_build_object('id', id, 'issue_key', issue_key, 'author', '{"kind": "user", "id": "alice"}'::jsonb, 'body', repeat('Edit ' || g || ' ', 60), 'target', target, 'in_reply_to', null, 'edited_at', created_at + g * interval '20 seconds') end,
		false, created_at + g * interval '20 seconds', created_at + g * interval '20 seconds'
	from public.zz_busy cross join generate_series(1, 1300) g;`

const zzUnrelated = `
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select (select max(id) from public.events) + g, b.issue_key, 8000000 + g, 'result.recorded', '{"kind": "session", "id": "zz"}', jsonb_build_object('n', g, 'text', repeat('x', 400)),
		false, b.created_at + g * interval '100 milliseconds', b.created_at + g * interval '100 milliseconds'
	from (select issue_key, created_at from public.messages where id = $1::uuid) b cross join generate_series(1, 20000) g;`

func (r *zzReader) uses(variant string, routes []zzRoute) {
	for _, at := range r.w.times {
		for _, route := range routes {
			rows := map[string]float64{}
			var walk func(node map[string]any)
			walk = func(node map[string]any) {
				index, _ := node["Index Name"].(string)
				relation, _ := node["Relation Name"].(string)
				if strings.HasPrefix(index, "events") || relation == "events" {
					actual, _ := node["Actual Rows"].(float64)
					removed, _ := node["Rows Removed by Filter"].(float64)
					loops, _ := node["Actual Loops"].(float64)
					rows[index+" "+node["Node Type"].(string)] += (actual + removed) * loops
				}
				children, _ := node["Plans"].([]any)
				for _, child := range children {
					walk(child.(map[string]any))
				}
			}
			for _, plan := range r.plans(route.target, at.at) {
				var explained []struct{ Plan map[string]any }
				if err := json.Unmarshal(plan.raw, &explained); err != nil {
					var one struct{ Plan map[string]any }
					if err := json.Unmarshal(plan.raw, &one); err != nil {
						r.w.t.Fatal(err)
					}
					explained = append(explained, one)
				}
				for _, each := range explained {
					walk(each.Plan)
				}
			}
			var parts []string
			for _, name := range slices.Sorted(maps.Keys(rows)) {
				if rows[name] > 0 || strings.Contains(name, "message") {
					parts = append(parts, fmt.Sprintf("%s %.0f", name, rows[name]))
				}
			}
			fmt.Printf("ZZUSES %-26s %-6s %-26s %s\n", variant, at.name, route.name, strings.Join(parts, "; "))
		}
	}
}

func TestZZCopyIndex(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(zzManySends)
	w.exec(zzBusyMessage, w.session, w.times[2].at)
	busy := w.texts(`select id::text from public.zz_busy`)
	if len(busy) == 0 {
		t.Fatal("no message to make busy")
	}
	fmt.Printf("ZZCORPUS messages: %v\n", w.texts(`select format('%s attempts, %s to the read agent, %s receipts, %s of direct messages; %s events of no owner', (select count(*) from public.message_deliveries), (select count(*) from public.message_deliveries where session_id = $1), count(*) filter (where type = 'message.delivery'), count(*) filter (where type = 'message.delivery' and issue_key is null), count(*) filter (where issue_key is null and artifact_id is null and project_key is null)) from public.events`, w.session))
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type in ('comment.delivery')`)
	const own = `create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type in ('message.delivery')`
	const shared = `create index events_message_copy on public.events ((coalesce(payload ->> 'message_id', payload ->> 'id'))) where type like 'message.%'`
	w.index(own)
	for _, table := range []string{"events", "messages", "message_deliveries", "comment_deliveries"} {
		w.exec("vacuum analyze public." + table)
	}
	r := newZZReader(w)
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 40) n`)
	routes := []zzRoute{
		{"an agent's answers", "/api/v1/agents/" + w.session + "/answers"},
		{"answers since the busy one", "/api/v1/agents/" + w.session + "/answers?since=" + w.texts(`select to_char(created_at at time zone 'UTC' - interval '1 hour', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') from public.messages where id = $1::uuid`, busy[0])[0]},
		{"another agent's answers", "/api/v1/agents/" + sessions[0] + "/answers"},
		{"the large issue's messages", "/api/v1/issues/" + w.key + "/messages"},
		{"the busy message", "/api/v1/messages/" + busy[0]},
	}
	others := zzEach("/api/v1/agents/", sessions, "/answers")
	const common = asof.ZZReceipts | asof.ZZSession
	one, two, three := func(name string) {
		asof.ZZSet(common)
		r.compare("1 "+name, false, routes, others)
		r.uses("1 "+name, routes)
	}, func(name string) {
		asof.ZZSet(common | asof.ZZMessageCopy)
		r.compare("2 "+name, false, routes, others)
		r.uses("2 "+name, routes)
	}, func(name string, first bool) {
		asof.ZZSet(common | asof.ZZMessages)
		r.compare("3 "+name, first, routes, others)
		r.uses("3 "+name, routes)
	}
	three("own index", true)
	w.exec("drop index public.events_message_receipts")
	one("no index")
	w.index(shared)
	two("shared index")
	w.exec(strings.NewReplacer("corpus.session(1 + g * 17)", "md5('other ' || g)::uuid::text", "4000000 + 2", "5000000 + 2").Replace(zzManySends))
	w.exec(zzUnrelated, busy[0])
	w.exec("vacuum analyze public.events")
	w.exec("vacuum analyze public.messages")
	w.exec("vacuum analyze public.message_deliveries")
	w.stage("8,500 more sends to other agents and 20,000 unrelated events")
	two("shared, more")
	w.exec("drop index public.events_message_copy")
	one("no index, more")
}
