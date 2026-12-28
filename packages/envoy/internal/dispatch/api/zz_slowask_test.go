package api

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const zzMoreEvents = `
with span as (select min(created_at) as first, max(created_at) as last from public.events where issue_key = $1),
	held as (select count(*) as n, max(seq) as seq from public.events where issue_key = $1), top as (select max(id) as id from public.events)
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select top.id + g, $1, held.seq + g, 'check.state_changed', '{"kind": "user", "id": "alice"}', jsonb_build_object('check', md5(g::text), 'state', 'pass', 'detail', repeat(md5(g::text), 12)), false,
		span.first + (span.last - span.first) * (g::float8 / ($2::bigint - held.n)), span.first + (span.last - span.first) * (g::float8 / ($2::bigint - held.n))
	from span, held, top, generate_series(1, $2::bigint - held.n) g`

const zzThread = `
with one as (
	select a.id, a.created_at from public.asks a where a.issue_key = $1 and a.created_at < (select min(created_at) + (max(created_at) - min(created_at)) / 4 from public.comments where issue_key = $1)
		and not exists (select from public.comments c where c.ask_id = a.id) order by a.created_at limit 1),
picked as (
	select c.id, sent.has, row_number() over (partition by sent.has order by md5(c.id::text)) as n from one, public.comments c
	cross join lateral (select exists (select from public.comment_deliveries d where d.comment_id = c.id) as has) sent
	where c.issue_key = $1 and c.ask_id is null and c.created_at > one.created_at),
changed as (
	update public.comments c set ask_id = one.id from picked, one where picked.id = c.id and (picked.has and picked.n <= $3::int or not picked.has and picked.n <= $2::int - $3::int) returning c.id)
select one.id::text || ' ' || (select count(*) from changed) || ' ' || (select count(*) from public.comment_deliveries d where d.comment_id in (select id from changed)) from one`

func TestZZSlowAskShape(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	events, replies, sent, wide, wideSent := 329_061, 206, 28, 760, 34
	if os.Getenv("ZZ_SCALE") != "1" {
		events, replies, sent, wide, wideSent = 9_000, 12, 4, 40, 6
	}
	w.exec("alter table public.comments disable trigger user")
	w.exec(zzMoreEvents, place.Key, events)
	place.Finish, place.Others = nil, nil
	for _, one := range []struct {
		name          string
		replies, sent int
	}{{"the ask as the slow reads found it", replies, sent}, {"the ask as it is today", wide, wideSent}} {
		found := w.texts(zzThread, pgx.QueryExecModeSimpleProtocol, place.Key, one.replies, one.sent)
		if len(found) == 0 {
			fmt.Printf("ZZTHREAD %s: no ask without a reply is left for it\n", one.name)
			continue
		}
		made := strings.Fields(found[0])
		fmt.Printf("ZZTHREAD %s: %s replies, %s attempts\n", one.name, made[1], made[2])
		place.Finish = append(place.Finish, zzTarget{Name: one.name, Target: "/api/v1/asks/" + made[0]})
	}
	w.exec("alter table public.comments enable trigger user")
	for _, id := range w.texts(`select id::text from public.asks where issue_key = $1 order by md5(id::text) limit 20`, place.Key) {
		place.Others = append(place.Others, zzTarget{Name: "asks " + id, Target: "/api/v1/asks/" + id})
	}
	w.exec("vacuum analyze public.events")
	w.exec("vacuum analyze public.comments")
	fmt.Println("ZZSHAPE", w.texts(`select format('%s events, %s of them of the issue %s, which has %s comments and %s attempts', (select count(*) from public.events), (select count(*) from public.events where issue_key = $1), $1::text,
		(select count(*) from public.comments where issue_key = $1), (select count(*) from public.comment_deliveries d join public.comments c on c.id = d.comment_id where c.issue_key = $1))`, place.Key)[0])
	text, err := json.Marshal(place)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("ZZ_PLACE"), text, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestZZStatements(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	handler, capture := w.capturing()
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	out, err := os.Create(os.Getenv("ZZ_OUT") + "." + os.Getenv("ZZ_STEP") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	for _, target := range place.Finish {
		for _, at := range append(slices.Clone(place.Times), zzPlaceTime{Name: "now"}) {
			w.ask(handler, target.Target, at.At)
			took := []float64{}
			for range 5 {
				one, _ := w.ask(handler, target.Target, at.At)
				took = append(took, zzMS(one))
			}
			capture.take()
			w.ask(handler, target.Target, at.At)
			statements := capture.take()
			w.explain(conn, statements)
			plans := w.explain(conn, statements)
			order := make([]int, len(plans))
			var planning, execution float64
			for index, plan := range plans {
				order[index] = index
				planning, execution = planning+plan.planning, execution+plan.execution
			}
			fmt.Printf("ZZWHOLE %s | %s %s | median of 5 %.0f ms | %d statements, planning %.0f, execution %.0f ms\n", os.Getenv("ZZ_STEP"), target.Name, at.Name, zzMedian(took), len(plans), planning, execution)
			slices.SortFunc(order, func(a, b int) int {
				return int((plans[b].planning + plans[b].execution - plans[a].planning - plans[a].execution) * 1000)
			})
			for _, index := range order[:min(6, len(order))] {
				plan := plans[index]
				fmt.Printf("ZZSTATEMENT %s | %s %s | %d planning %.1f execution %.1f ms, buffers %.0f, rows of events %.0f, of attempts %.0f | %.80s ... %s\n", os.Getenv("ZZ_STEP"), target.Name, at.Name,
					index+1, plan.planning, plan.execution, plan.buffers, plan.eventRows, plan.attemptRows, plan.text, plan.text[max(0, len(plan.text)-110):])
				line, _ := json.Marshal(map[string]any{"variant": os.Getenv("ZZ_STEP") + " " + target.Name, "route": at.Name, "at": at.Name, "sql": plan.text, "plan": json.RawMessage(plan.raw)})
				_, _ = out.Write(append(line, '\n'))
			}
		}
	}
}
