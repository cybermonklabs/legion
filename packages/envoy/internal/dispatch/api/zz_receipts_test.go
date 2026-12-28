package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type zzRoute struct{ name, target string }

type zzReader struct {
	w     *zzWorld
	turns int
	base  map[string]string
	serve func(target string, at time.Time) (time.Duration, string)
	plans func(target string, at time.Time) []zzPlan
	out   *os.File
}

func newZZReader(w *zzWorld) *zzReader {
	w.t.Helper()
	turns, _ := strconv.Atoi(os.Getenv("ZZ_TURNS"))
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		w.t.Fatal(err)
	}
	serve, _, _, _ := newRegisteredTestServer(w.t, testServerOptions{store: w.database, cutStatementBound: pastTheRun})
	record, capture := w.capturing()
	conn, err := pgx.ConnectConfig(w.t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = conn.Close(context.Background()); _ = out.Close() })
	return &zzReader{
		w: w, turns: turns, base: map[string]string{}, out: out,
		serve: func(target string, at time.Time) (time.Duration, string) { return w.ask(serve, target, at) },
		plans: func(target string, at time.Time) []zzPlan {
			capture.take()
			w.ask(record, target, at)
			return w.explain(conn, capture.take())
		},
	}
}

func (r *zzReader) slow(variant string, first bool, at zzTimes, route zzRoute) {
	const long = 5 * time.Second
	var took []float64
	different, size := 0, 0
	id := at.name + " " + route.target
	for turn := range r.turns + 1 {
		one, answer := r.serve(route.target, at.at)
		size = len(answer)
		if turn > 0 || one > long {
			took = append(took, float64(one.Microseconds())/1000)
		}
		if first && turn == 0 {
			r.base[id] = answer
		} else if r.base[id] != answer {
			different++
		}
		if one > long {
			break
		}
	}
	now, _ := r.serve(route.target, time.Time{})
	fmt.Printf("ZZREAD %-28s %-6s %-26s median %.1f ms max %.1f of %d | now %.1f ms | %d bytes, %d different\n", variant, at.name, route.name, zzMedian(took), slices.Max(took), len(took), float64(now.Microseconds())/1000, size, different)
	plans := r.plans(route.target, at.at)
	var planning, execution, buffers, events, attempts float64
	for _, plan := range plans {
		planning, execution, buffers = planning+plan.planning, execution+plan.execution, buffers+plan.buffers
		events, attempts = events+plan.eventRows, attempts+plan.attemptRows
	}
	fmt.Printf("ZZPLAN %-28s %-6s %-26s planning %.1f execution %.1f ms buffers %.0f | rows of events %.0f, of attempts %.0f | %d statements\n", variant, at.name, route.name, planning, execution, buffers, events, attempts, len(plans))
	if zzStatements {
		for index, plan := range plans {
			fmt.Printf("ZZSTMT %-28s %-6s %-26s %2d planning %.1f execution %.1f ms buffers %.0f sql %d | %.90s ... %.90s\n", variant, at.name, route.name, index, plan.planning, plan.execution, plan.buffers, len(plan.text), zzHead(plan.text), plan.text[max(0, len(plan.text)-90):])
		}
	}
	slices.SortFunc(plans, func(a, b zzPlan) int { return int(1000 * (b.execution - a.execution)) })
	for _, plan := range plans[:min(2, len(plans))] {
		fmt.Printf("ZZTOP %-28s %-6s %-26s %.1f ms, rows of events %.0f, of attempts %.0f, buffers %.0f | ... %.70s\n", variant, at.name, route.name, plan.execution, plan.eventRows, plan.attemptRows, plan.buffers, plan.text[max(0, len(plan.text)-70):])
		line, _ := json.Marshal(map[string]any{"variant": variant, "at": at.name, "route": route.name, "plan": json.RawMessage(plan.raw), "sql": plan.text})
		fmt.Fprintln(r.out, string(line))
	}
}

func (r *zzReader) same(variant string, first bool, at zzTimes, targets []string) {
	different, compared := 0, 0
	for _, target := range targets {
		id := at.name + " " + target
		if _, held := r.base[id]; !held && !first {
			continue
		}
		took, answer := r.serve(target, at.at)
		if first {
			r.base[id] = answer
			if took > 5*time.Second && strings.HasSuffix(target, "/answers") && r.base["answers "+at.name] == "" {
				r.base["answers "+at.name] = "slow"
			}
			continue
		}
		compared++
		if r.base[id] != answer {
			different++
			fmt.Printf("ZZDIFFERENT %s %s %s\n", variant, at.name, target)
		}
	}
	if !first {
		fmt.Printf("ZZSAME %-28s %-6s %d other answers, %d different\n", variant, at.name, compared, different)
	}
}

func (w *zzWorld) index(statement string) {
	begun := time.Now()
	w.exec(statement)
	took := time.Since(begun).Round(time.Millisecond)
	w.exec("analyze public.events")
	name := strings.Fields(statement)[2]
	fmt.Printf("ZZINDEX %s: built in %v, %s\n", statement, took, w.texts(`select format('%s bytes, %s entries', pg_relation_size(c.oid), c.reltuples) from pg_class c where relname = $1`, name)[0])
}

func TestZZReceipts(t *testing.T) {
	w := newZZWorld(t)
	r := newZZReader(w)
	keys := w.texts(`select i.key from public.issues i where exists (select from public.comment_deliveries d join public.comments c on c.id = d.comment_id where c.issue_key = i.key) order by md5(i.key) limit 40`)
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 6) n`)
	posts := w.texts(`select id::text from public.messages where target is not null order by md5(id::text) limit 40`)
	routes := []zzRoute{
		{"the large issue's comments", "/api/v1/issues/" + w.key + "/comments"},
		{"an agent's answers", "/api/v1/agents/" + w.session + "/answers"},
	}
	others := slices.Concat(zzEach("/api/v1/issues/", keys, "/comments"), zzEach("/api/v1/agents/", sessions, "/answers"),
		zzEach("/api/v1/messages/", posts, ""), []string{"/api/v1/issues/" + w.key + "/messages"})
	read := func(variant string, first, compare bool) {
		for _, at := range w.times {
			for _, route := range routes {
				r.slow(variant, first, at, route)
			}
			if compare {
				r.same(variant, first, at, others)
			}
		}
		w.stage(variant + " measured")
	}
	asof.ZZSet(0)
	read("today", true, true)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	asof.ZZSet(asof.ZZReceipts)
	read("comment receipts", false, true)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages)
	read("both receipts", false, true)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZSession)
	read("both, one session's", false, true)
	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	receipt := func(kind, post string) string {
		return `insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select 900000000 + g, null, 0, '` + kind + `', '{"kind": "session", "id": "zz"}', jsonb_build_object('` + post + `', gen_random_uuid(), 'target', 'session:' || g, 'attempt', 1, 'delivery', 'steer', 'state', 'sent', 'session_id', g::text), false, now(), now() from generate_series(1, 5000) g`
	}
	w.writeCost(conn, "comment receipts", receipt("comment.delivery", "comment_id"), "events_comment_receipts")
	w.writeCost(conn, "message receipts", receipt("message.delivery", "message_id"), "events_message_receipts")
	w.writeCost(conn, "other events, comment index", receipt("result.recorded", "x"), "events_comment_receipts")
	w.writeCost(conn, "other events, message index", receipt("result.recorded", "x"), "events_message_receipts")
	w.exec(`insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
		select (select max(id) from public.events) + g, $1::text, 2000000 + g, 'result.recorded', '{"kind": "session", "id": "zz"}', '{}', false, now(), $2::timestamptz - g * interval '1 second' from generate_series(1, 20000) g`, w.key, w.times[0].at)
	w.exec("analyze public.events")
	w.stage("20,000 more events on the large issue")
	w.times = w.times[:1]
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages)
	read("both, 20,000 more", false, false)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZSession)
	read("one session's, 20,000 more", false, false)
	asof.ZZSet(0)
	read("today's text, 20,000 more", false, false)
}

func (w *zzWorld) writeCost(conn *pgx.Conn, name, statement, index string) {
	w.t.Helper()
	ctx := w.t.Context()
	took, wal := map[bool][]float64{}, map[bool][]float64{}
	for turn := range 14 {
		with := turn%2 == 0
		tx, err := conn.Begin(ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if !with {
			if _, err := tx.Exec(ctx, "drop index public."+index); err != nil {
				w.t.Fatal(err)
			}
		}
		var text []byte
		if err := tx.QueryRow(ctx, "explain (analyze, wal, timing off, summary, format json) "+statement).Scan(&text); err != nil {
			w.t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			w.t.Fatal(err)
		}
		var explained []struct {
			Plan      map[string]any `json:"Plan"`
			Execution float64        `json:"Execution Time"`
		}
		if err := json.Unmarshal(text, &explained); err != nil {
			w.t.Fatal(err)
		}
		if turn > 1 {
			bytes, _ := explained[0].Plan["WAL Bytes"].(float64)
			took[with], wal[with] = append(took[with], explained[0].Execution), append(wal[with], bytes)
		}
	}
	fmt.Printf("ZZWRITE 5,000 %-28s with %.1f ms, without %.1f ms: %.2f us and %.0f WAL bytes more for each\n", name, zzMedian(took[true]), zzMedian(took[false]),
		(zzMedian(took[true])-zzMedian(took[false]))/5, (slices.Min(wal[true])-slices.Min(wal[false]))/5000)
}

var zzStatements bool

func zzHead(text string) string {
	if at := strings.LastIndex(text, "::timestamptz) select "); at >= 0 {
		return text[at+len("::timestamptz) "):]
	}
	return text
}
