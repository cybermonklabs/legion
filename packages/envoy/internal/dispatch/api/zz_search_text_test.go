package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var zzTook = regexp.MustCompile(`"took_ms":[0-9]+|"search_id":"[^"]*"`)

func zzLongest(statements []zzStatement) zzStatement {
	return slices.MaxFunc(statements, func(a, b zzStatement) int { return len(a.sql) - len(b.sql) })
}

func (w *zzWorld) emptyCaches() {
	w.t.Helper()
	ctx := w.t.Context()
	conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var evicted, flushed, skipped int
	if _, err := conn.Exec(ctx, "checkpoint"); err != nil {
		w.t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select buffers_evicted, buffers_flushed, buffers_skipped from pg_buffercache_evict_all()").Scan(&evicted, &flushed, &skipped); err != nil {
		w.t.Fatal(err)
	}
	if skipped > 100 {
		fmt.Printf("ZZKEPT %d evicted %d flushed %d skipped\n", evicted, flushed, skipped)
	}
	var data string
	if err := conn.QueryRow(ctx, "select current_setting('data_directory')").Scan(&data); err != nil {
		w.t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `copy (select 1) to program 'cat > /dev/null; sync; find `+data+`/base `+data+`/global -type f -exec dd if={} of=/dev/null iflag=nocache count=0 status=none \;'`); err != nil {
		w.t.Fatal(err)
	}
}

type zzRead struct {
	blocks, planningBlocks, hit, ms, readMS, diskMB float64
}

func (w *zzWorld) fromDisk(settings []string, statement zzStatement) zzRead {
	w.t.Helper()
	ctx := w.t.Context()
	conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	disk := func() float64 {
		var text string
		if err := conn.QueryRow(ctx, "select pg_read_file('/proc/self/io')").Scan(&text); err != nil {
			fmt.Printf("ZZIO %v\n", err)
			return -1
		}
		for line := range strings.Lines(text) {
			if value, ok := strings.CutPrefix(line, "read_bytes: "); ok {
				bytes, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
				return bytes / 1e6
			}
		}
		return -1
	}
	before := disk()
	w.settings, w.timing = settings, false
	plans := w.explain(conn, []zzStatement{statement})
	after := disk()
	if len(plans) != 1 {
		w.t.Fatalf("%d plans of one statement", len(plans))
	}
	var explained []struct {
		Plan, Planning map[string]any
	}
	if err := json.Unmarshal(plans[0].raw, &explained); err != nil {
		w.t.Fatal(err)
	}
	number := func(node map[string]any, name string) float64 { value, _ := node[name].(float64); return value }
	return zzRead{
		blocks: number(explained[0].Plan, "Shared Read Blocks"), planningBlocks: number(explained[0].Planning, "Shared Read Blocks"),
		hit: number(explained[0].Plan, "Shared Hit Blocks"), ms: plans[0].planning + plans[0].execution,
		readMS: number(explained[0].Plan, "Shared I/O Read Time"), diskMB: after - before,
	}
}

func TestZZSearchText(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	database.TextVersionsReachMargin = asOfReachMargin
	w.exec(`create extension if not exists pg_buffercache`)
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_ = conn.Conn().Close(t.Context())
		conn.Release()
	}
	w.emptyCaches()
	for _, step := range zzBuildSearchCorpus(t, database, counts.scaled(zzScale(t)), "4GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	w.stage("search corpus built")
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"an hour", newest.Add(-time.Hour)}}
	for _, at := range w.times {
		fmt.Printf("ZZAFTER %s: %s\n", at.name, w.texts(`select format('%s documents and %s issues changed after it, %s events', (select count(*) from public.document_search where created_at > $1),
			count(distinct issue_key), count(*)) from public.events where created_at > $1`, at.at)[0])
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{2, 3, 5, 8, 2, 3, 5, 8} {
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint(index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		query := strings.Join(strings.Fields(body)[3:3+words], " ")
		queries = append(queries, query)
		embedder.vectors[query] = zzVector(t, database, index)
	}
	capture := &zzCapture{}
	captured := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 8, 0, 0
		config.ConnConfig.Tracer = capture
	})
	captured.TextVersionsReachMargin = asOfReachMargin
	server := func(database *store.Store, embedder *fakeEmbedder) http.Handler {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun})
		return handler
	}
	serve, record := server(database, embedder), server(captured, embedder)
	words := server(captured, &fakeEmbedder{err: errors.New("no embedding")})
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s asks, %s comments, %s messages, %s documents, %s windows, %s GB', (select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.artifacts), (select count(*) from public.embeddings), pg_database_size(current_database()) / 1000000000)`)[0])
	project := w.texts(`select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`)[0]
	shapes := []struct{ name, filter string }{{"no filter", ""}, {"the largest project", "&project=" + project}, {"asks alone", "&kind=ask"}}
	forms := []struct {
		name string
		form int32
	}{
		{"today", 0}, {"two repairs", zzPerItem | zzDocumentsLast}, {"and the text once", zzPerItem | zzDocumentsLast | zzTextOnce}, {"and access given", zzPerItem | zzDocumentsLast | zzTextOnce | zzAccessGiven},
	}
	target := func(shape, query string) string {
		return "/api/v1/search?limit=50&q=" + url.QueryEscape(query) + shape
	}
	settings := func() []string { return append(slices.Clone(searchMeaningScan), zzPlanSettings()...) }
	pairs, different := 0, 0
	for _, at := range w.times {
		for _, shape := range shapes {
			took := map[string][]float64{}
			hits := 0
			for _, query := range queries {
				held := map[string]string{}
				for turn := range 6 {
					for _, form := range forms {
						zzSearchForm.Store(form.form)
						spent, answer := w.ask(serve, target(shape.filter, query), at.at)
						if turn > 0 {
							took[form.name] = append(took[form.name], float64(spent.Microseconds())/1000)
						}
						held[form.name] = zzTook.ReplaceAllString(answer, "")
					}
				}
				hits += strings.Count(held["today"], `"kind":`)
				for _, form := range forms[1:] {
					pairs++
					if held[form.name] != held["today"] {
						different++
						fmt.Printf("ZZDIFFERENT %s | %s | %s | %q: %d and %d bytes\n", at.name, shape.name, form.name, query, len(held["today"]), len(held[form.name]))
					}
				}
			}
			for _, form := range forms {
				spent := slices.Sorted(slices.Values(took[form.name]))
				fmt.Printf("ZZWARM %s | %s | %s | %d hits | median %.0f, 38th of 40 %.0f, slowest %.0f ms\n", at.name, shape.name, form.name, hits,
					spent[len(spent)/2], spent[len(spent)*38/40-1], spent[len(spent)-1])
			}
		}
	}
	fmt.Printf("ZZPAIRS %d answers compared, %d differ\n", pairs, different)
	w.stage("warm searches timed")

	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	at := w.times[0]
	for _, shape := range shapes {
		for _, form := range forms {
			zzSearchForm.Store(form.form)
			capture.take()
			w.ask(record, target(shape.filter, queries[0]), at.at)
			statements := capture.take()
			w.settings, w.timing = settings(), false
			plans := w.explain(conn, statements)
			plans = w.explain(conn, statements)
			var planning, execution float64
			for _, plan := range plans {
				planning, execution = planning+plan.planning, execution+plan.execution
			}
			fmt.Printf("ZZWHOLE %s | %s | %d statements sent, %d explained, planning %.0f execution %.0f ms\n", shape.name, form.name, len(statements), len(plans), planning, execution)
			slices.SortFunc(plans, func(a, b zzPlan) int { return int((b.planning + b.execution - a.planning - a.execution) * 1000) })
			for _, plan := range plans[:min(5, len(plans))] {
				fmt.Printf("ZZSTATEMENT %s | %s | planning %.1f execution %.1f ms, buffers %.0f, %d characters | %.90s\n", shape.name, form.name, plan.planning, plan.execution, plan.buffers, len(plan.text), plan.text)
			}
			w.timing = true
			for _, plan := range w.explain(conn, []zzStatement{zzLongest(statements)}) {
				line, _ := json.Marshal(map[string]any{"variant": shape.name, "at": at.name, "route": form.name, "plan": json.RawMessage(plan.raw), "sql": plan.text})
				fmt.Fprintln(out, string(line))
			}
		}
	}
	w.stage("statements explained")

	show := func(shape, form, what string, reads []zzRead) {
		middle := func(value func(zzRead) float64) float64 {
			var values []float64
			for _, read := range reads {
				values = append(values, value(read))
			}
			return zzMedian(values)
		}
		fmt.Printf("ZZCOLD %s | %s | %s | median of %d: %.0f blocks read and %.0f for the planning, %.0f found, %.0f MB from the disk, %.0f ms of which %.0f reading\n", shape, form, what, len(reads),
			middle(func(r zzRead) float64 { return r.blocks }), middle(func(r zzRead) float64 { return r.planningBlocks }), middle(func(r zzRead) float64 { return r.hit }),
			middle(func(r zzRead) float64 { return r.diskMB }), middle(func(r zzRead) float64 { return r.ms }), middle(func(r zzRead) float64 { return r.readMS }))
	}
	for _, shape := range shapes {
		for _, form := range forms {
			zzSearchForm.Store(form.form)
			var mains, again, after, alone []zzRead
			for _, query := range queries[:min(4, 1+int(4*zzScale(t)))] {
				capture.take()
				w.ask(record, target(shape.filter, query), at.at)
				main := zzLongest(capture.take())
				w.ask(words, target(shape.filter, query), at.at)
				keyword := zzLongest(capture.take())
				w.emptyCaches()
				mains = append(mains, w.fromDisk(settings(), main))
				after = append(after, w.fromDisk(searchKeywordScan, keyword))
				again = append(again, w.fromDisk(settings(), main))
				w.emptyCaches()
				alone = append(alone, w.fromDisk(searchKeywordScan, keyword))
			}
			show(shape.name, form.name, "main statement", mains)
			show(shape.name, form.name, "keyword read after it", after)
			show(shape.name, form.name, "main statement again", again)
			show(shape.name, form.name, "keyword read alone", alone)
		}
	}
	w.stage("cold searches read")
	zzSearchForm.Store(0)
}
