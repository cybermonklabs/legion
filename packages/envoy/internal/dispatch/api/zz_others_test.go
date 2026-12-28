package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (r *zzReader) compare(variant string, first bool, routes []zzRoute, others []string) {
	for _, at := range r.w.times {
		for _, route := range routes {
			r.slow(variant, first, at, route)
		}
		r.same(variant, first, at, others)
	}
	r.w.stage(variant + " measured")
}

func TestZZOthers(t *testing.T) {
	w := newZZWorld(t)
	r := newZZReader(w)
	keys := slices.DeleteFunc(w.texts(`select i.key from public.issues i where i.created_at < $1 and exists (select from public.asks a where a.issue_key = i.key) order by md5(i.key) limit 40`, w.times[0].at), func(key string) bool { return key == w.key })
	projects := w.texts(`select key from public.projects order by key`)
	sessions := w.texts(`select author->>'id' from public.asks where author->>'kind' = 'session' group by 1 order by count(*) desc, 1 limit 12`)
	since := url.QueryEscape(w.times[1].at.UTC().Format(time.RFC3339))
	project := url.QueryEscape(w.project)
	lists := []zzRoute{
		{"the list of one project", "/api/v1/issues?project=" + project},
		{"its page of 50", "/api/v1/issues?project=" + project + "&limit=50"},
		{"the list of every project", "/api/v1/issues"},
	}
	asks := []zzRoute{{"open asks of one project", "/api/v1/asks/open?project=" + project}}
	otherLists := zzEach("/api/v1/issues?project=", projects, "")
	otherAsks := slices.Concat(zzEach("/api/v1/asks/open?project=", projects, ""), zzEach("/api/v1/asks/open?author_session=", sessions, ""),
		zzEach("/api/v1/asks/open?project=", projects, "&since="+since))
	issues := []zzRoute{{"one issue", "/api/v1/issues/" + keys[0]}, {"the large issue", "/api/v1/issues/" + w.key}}
	otherIssues := zzEach("/api/v1/issues/", keys, "")
	asof.ZZSet(0)
	r.compare("today", true, slices.Concat(lists, asks, issues), slices.Concat(otherLists, otherAsks, otherIssues))
	asof.ZZSet(asof.ZZList)
	r.compare("children by the parent index", false, lists, otherLists)
	asof.ZZSet(asof.ZZListGrouped)
	r.compare("children grouped, that index", false, lists, otherLists)
	asof.ZZSet(asof.ZZAsks)
	r.compare("open or changed since", false, asks, otherAsks)
	for _, mode := range []struct {
		name, plans string
		mask        int64
	}{{"today", "auto", 0}, {"time as a parameter", "auto", asof.ZZParam}, {"parameter, kept plan forced", "force_generic_plan", asof.ZZParam}} {
		asof.ZZSet(mode.mask)
		zzKeptPlans(w, r, mode.name, mode.plans, keys)
	}
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZSession | asof.ZZListGrouped | asof.ZZAsks)
	r.compare("all but the parameter", false, slices.Concat(lists[:1], asks, issues), slices.Concat(otherLists, otherAsks, otherIssues))
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZSession | asof.ZZListGrouped | asof.ZZAsks | asof.ZZParam)
	r.compare("all together", false, slices.Concat(lists[:1], asks, issues), slices.Concat(otherLists, otherAsks, otherIssues))
}

func zzKeptPlans(w *zzWorld, r *zzReader, name, plans string, keys []string) {
	w.t.Helper()
	ctx := w.t.Context()
	database := storetest.Reopened(w.t, w.database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = plans
	})
	handler, _, _, _ := newRegisteredTestServer(w.t, testServerOptions{store: database, cutStatementBound: pastTheRun})
	at := w.times[0].at
	fresh := 0
	read := func(key string) float64 {
		fresh++
		took, _ := w.ask(handler, "/api/v1/issues/"+url.PathEscape(key), at.Add(-time.Duration(fresh)*time.Microsecond))
		return float64(took.Microseconds()) / 1000
	}
	present := func(key string) float64 {
		took, _ := w.ask(handler, "/api/v1/issues/"+url.PathEscape(key), time.Time{})
		return float64(took.Microseconds()) / 1000
	}
	memory := func(when string) {
		held := database.Pool.AcquireAllIdle(ctx)
		line := ""
		for _, conn := range held {
			var all, cached, count int64
			if err := conn.QueryRow(ctx, `select sum(total_bytes)::bigint, coalesce(sum(total_bytes) filter (where name like 'CachedPlan%'), 0)::bigint, (select count(*) from pg_prepared_statements) from pg_backend_memory_contexts`).Scan(&all, &cached, &count); err != nil {
				w.t.Fatal(err)
			}
			line += fmt.Sprintf(" [%.1f MiB, %.1f of plans, %d statements]", float64(all)/(1<<20), float64(cached)/(1<<20), count)
		}
		for _, conn := range held {
			conn.Release()
		}
		fmt.Printf("ZZMEMORY %-28s %s, %d idle connections:%s\n", name, when, len(held), line)
	}
	settle := func() {
		for _, conn := range database.Pool.AcquireAllIdle(ctx) {
			_ = conn.Conn().Close(ctx)
			conn.Release()
		}
		if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
			w.t.Fatal(err)
		}
	}
	keys = keys[:min(20, len(keys))]
	for range 2 {
		for _, key := range keys {
			present(key)
		}
	}
	memory("after present reads")
	var cold, warm, now []float64
	for _, key := range keys {
		settle()
		cold = append(cold, read(key))
	}
	settle()
	for range 3 {
		for _, key := range keys {
			read(key)
		}
	}
	for range 3 {
		for _, key := range keys {
			warm = append(warm, read(key))
			now = append(now, present(key))
		}
	}
	memory("after past reads")
	different := 0
	for _, moment := range w.times {
		for _, key := range keys {
			if _, answer := w.ask(handler, "/api/v1/issues/"+url.PathEscape(key), moment.at); r.base[moment.name+" /api/v1/issues/"+url.PathEscape(key)] != answer {
				different++
			}
		}
	}
	fmt.Printf("ZZKEPT %-28s one issue, first read of a connection %.1f ms median, %.1f most | on a used one %.1f median, %.1f most | now %.1f | %d different of %d\n",
		name, zzMedian(cold), slices.Max(cold), zzMedian(warm), slices.Max(warm), zzMedian(now), different, 3*len(keys))
	w.stage(name + " kept plans measured")
}

func TestZZSearchNow(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 22_000, 15_600, 7_900, 5_000
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 37_500, 102_000
	zzSearches(t, counts)
}

func TestZZSearch(t *testing.T) { zzSearches(t, asOfProductionCounts) }

var zzSearchVolatile = regexp.MustCompile(`"(took_ms|search_id)":("[^"]*"|[0-9]+|null),?`)

func zzSearches(t *testing.T, counts asOfSyntheticCounts) {
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	database.TextVersionsReachMargin = asOfReachMargin
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_ = conn.Conn().Close(t.Context())
		conn.Release()
	}
	for _, step := range zzBuildSearchCorpus(t, database, counts.scaled(zzScale(t)), "4GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	w.stage("search corpus built")
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	w.times = []zzTimes{{"recent", newest.Add(-time.Hour)}}
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{1, 2, 3, 5, 8, 2, 4, 6} {
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint(index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(body)
		query := strings.Join(fields[3:3+words], " ")
		queries = append(queries, query)
		embedder.vectors[query] = zzVector(t, database, index)
	}
	capture := &zzCapture{}
	captured := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 8, 0, 0
		config.ConnConfig.Tracer = capture
	})
	captured.TextVersionsReachMargin = asOfReachMargin
	options := func(database *store.Store) testServerOptions {
		return testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun}
	}
	serve, _, _, _ := newRegisteredTestServer(t, options(database))
	record, _, _, _ := newRegisteredTestServer(t, options(captured))
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	w.timing = true
	w.settings = searchMeaningScan
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s issues, %s asks, %s comments, %s messages, %s text versions, %s windows', (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.search_text_versions), (select count(*) from public.embeddings))`)[0])
	var half time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1`).Scan(&half); err != nil {
		t.Fatal(err)
	}
	w.times = append(w.times, zzTimes{"half", half})
	project := w.texts(`select project_key from public.issues group by 1 order by count(*) desc limit 1`)[0]
	base := map[string]string{}
	for _, trial := range []struct {
		name string
		mask int64
	}{{"today", 0}, {"each window's item", asof.ZZWindowTests}, {"that, and unchanged issues", asof.ZZWindowTests | asof.ZZIssueRow}} {
		asof.ZZSet(trial.mask)
		different, compared := 0, 0
		for _, at := range w.times {
			for _, shape := range []struct{ name, filter string }{{"every kind", ""}, {"one project", "&project=" + project}, {"issue", "&kind=issue"}, {"document", "&kind=document"}, {"comment", "&kind=comment"}, {"ask", "&kind=ask"}, {"message", "&kind=message"}} {
				var past, now []float64
				for number, query := range queries {
					target := "/api/v1/search?limit=50&q=" + url.QueryEscape(query) + shape.filter
					for turn := range 3 {
						took, answer := w.ask(serve, target, at.at)
						past = append(past, float64(took.Microseconds())/1000)
						if turn == 0 {
							answer = zzSearchVolatile.ReplaceAllString(answer, "")
							if id := at.name + target; trial.mask == 0 {
								base[id] = answer
							} else if compared++; base[id] != answer {
								different++
								fmt.Printf("ZZDIFFERENT %s %s %s\n", trial.name, at.name, target)
							}
						}
						took, _ = w.ask(serve, target, time.Time{})
						now = append(now, float64(took.Microseconds())/1000)
					}
					if number > 1 {
						continue
					}
					capture.take()
					w.ask(record, target, at.at)
					for _, plan := range w.explain(conn.Conn(), capture.take()) {
						if plan.planning+plan.execution < 20 {
							continue
						}
						fmt.Printf("ZZPART %-28s %-6s %-11s %d planning %.0f execution %.0f ms buffers %.0f rows of events %.0f sql %d\n", trial.name, at.name, shape.name, number, plan.planning, plan.execution, plan.buffers, plan.eventRows, len(plan.text))
						line, _ := json.Marshal(map[string]any{"variant": trial.name + " " + shape.name, "at": at.name, "route": fmt.Sprint(number), "plan": json.RawMessage(plan.raw), "sql": plan.text})
						fmt.Fprintln(out, string(line))
					}
				}
				fmt.Printf("ZZSEARCH %-28s %-6s %-11s past median %.0f ms, max %.0f of %d | now %.0f ms\n", trial.name, at.name, shape.name, zzMedian(past), slices.Max(past), len(past), zzMedian(now))
			}
		}
		if trial.mask != 0 {
			fmt.Printf("ZZSAME %s: %d answers, %d different\n", trial.name, compared, different)
		}
	}
	w.stage("searches measured")
}

func TestZZAsks(t *testing.T) {
	w := newZZWorld(t)
	r := newZZReader(w)
	projects := w.texts(`select key from public.projects order by key`)
	sessions := w.texts(`select author->>'id' from public.asks where author->>'kind' = 'session' group by 1 order by count(*) desc, 1 limit 12`)
	since := url.QueryEscape(w.times[1].at.UTC().Format(time.RFC3339))
	open := []zzRoute{{"open asks of one project", "/api/v1/asks/open?project=" + url.QueryEscape(w.project)}}
	others := slices.Concat(zzEach("/api/v1/asks/open?project=", projects, ""), zzEach("/api/v1/asks/open?author_session=", sessions, ""),
		zzEach("/api/v1/asks/open?project=", projects, "&since="+since))
	replied := `select a.id::text from public.asks a where a.issue_key %s $1 and a.created_at < $2 order by (select count(*) from public.comments c where c.ask_id = a.id) desc, a.id limit 1`
	busy := w.texts(fmt.Sprintf(replied, "="), w.key, w.times[0].at)
	quiet := w.texts(fmt.Sprintf(replied, "<>"), w.key, w.times[0].at)
	fmt.Printf("ZZCORPUS asks of the large issue read %d, its replies %v\n", len(busy), w.texts(`select count(*)::text from public.comments where ask_id::text = any($1)`, busy))
	var single []zzRoute
	for _, id := range busy {
		single = append(single, zzRoute{"an ask of the large issue", "/api/v1/asks/" + id})
	}
	for _, id := range quiet {
		single = append(single, zzRoute{"an ask of another issue", "/api/v1/asks/" + id})
	}
	ids := w.texts(`select a.id::text from public.asks a order by md5(a.id::text) limit 60`)
	otherSingle := zzEach("/api/v1/asks/", ids, "")
	labelled := []zzRoute{
		{"open issues by a label", "/api/v1/issues?label=person-request&open=true&project=" + url.QueryEscape(w.project)},
		{"open issues, a page of 50", "/api/v1/issues?open=true&limit=50&project=" + url.QueryEscape(w.project)},
	}
	asof.ZZSet(0)
	r.compare("today", true, slices.Concat(open, single, labelled), slices.Concat(others, otherSingle))
	asof.ZZSet(asof.ZZListGrouped)
	r.compare("children grouped, that index", false, labelled, nil)
	asof.ZZSet(asof.ZZAsks)
	r.compare("found first, then built", false, open, others)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages)
	r.compare("both receipts", false, single, otherSingle)
}

func TestZZNow(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	r := newZZReader(w)
	project := url.QueryEscape(w.project)
	fmt.Printf("ZZCORPUS shape: %s\n", w.texts(`select format('%s events; %s issues, %s in the largest project %s; %s asks, %s in it, %s of them open', (select count(*) from public.events),
		(select count(*) from public.issues), (select count(*) from public.issues where project_key = $1), $1::text, (select count(*) from public.asks),
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1),
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1 and a.state = 'open'))`, w.project)[0])
	lists := []zzRoute{
		{"open issues by a label", "/api/v1/issues?label=person-request&open=true&project=" + project},
		{"in progress, page of 50", "/api/v1/issues?status=in_progress&limit=50&project=" + project},
		{"its page of 50", "/api/v1/issues?limit=50&project=" + project},
		{"every project, page of 50", "/api/v1/issues?limit=50"},
	}
	asks := []zzRoute{{"open asks of one project", "/api/v1/asks/open?project=" + project}}
	projects := w.texts(`select key from public.projects order by key`)
	otherAsks := zzEach("/api/v1/asks/open?project=", projects, "&since="+url.QueryEscape(w.times[1].at.UTC().Format(time.RFC3339)))
	otherLists := slices.Concat(zzEach("/api/v1/issues?limit=50&project=", projects, ""), zzEach("/api/v1/issues?open=true&limit=50&offset=50&project=", projects, ""))
	asof.ZZSet(0)
	r.compare("today", true, slices.Concat(lists, asks), slices.Concat(otherLists, otherAsks))
	zzAskBlocks(w, w.texts(`select a.id::text from public.artifacts a where a.kind = 'doc' and a.created_at < $1 order by md5(a.id::text) limit 1`, w.times[2].at))
	asof.ZZSet(asof.ZZList)
	r.compare("children by the parent index", false, lists, otherLists)
	asof.ZZSet(asof.ZZListGrouped)
	r.compare("children grouped, that index", false, lists, otherLists)
	asof.ZZSet(asof.ZZAsks)
	r.compare("found first, then built", false, asks, otherAsks)
}
