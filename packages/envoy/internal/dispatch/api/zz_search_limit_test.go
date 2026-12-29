package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var zzTook = regexp.MustCompile(`"took_ms":[0-9]+|"search_id":"[^"]*"`)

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

func zzLongest(statements []zzStatement) zzStatement {
	return slices.MaxFunc(statements, func(a, b zzStatement) int { return len(a.sql) - len(b.sql) })
}

func TestZZSearchLimit(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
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
	var middle, early time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1),
		(select created_at from public.events order by id offset (select count(*) / 4 from public.events) limit 1)`).Scan(&middle, &early); err != nil {
		t.Fatal(err)
	}
	share, err := strconv.ParseFloat(os.Getenv("ZZ_SHARE"), 64)
	if err != nil {
		t.Fatal(err)
	}
	back := func(part float64) time.Time {
		var at time.Time
		if err := database.Pool.QueryRow(t.Context(), `select created_at from public.document_search order by created_at desc offset (select (count(*) * $1::float8)::int from public.document_search) limit 1`, part).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	day, twoDays := back(share), back(2*share)
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"an hour", newest.Add(-time.Hour)}}
	for _, part := range []int{90, 85, 80, 75, 70, 60, 50} {
		var at time.Time
		if err := database.Pool.QueryRow(t.Context(), `select created_at from public.events order by id offset (select count(*) * $1 / 100 from public.events) limit 1`, part).Scan(&at); err != nil {
			t.Fatal(err)
		}
		w.times = append(w.times, zzTimes{fmt.Sprintf("%d%% of the log", part), at})
	}
	_, _ = middle, early
	fmt.Printf("ZZSHARE %.4f of the documents changed after %s, twice that after %s, %s before the newest event\n", share, day.UTC().Format(time.RFC3339), twoDays.UTC().Format(time.RFC3339), newest.Sub(day))

	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{2, 3, 5, 8, 2, 3} {
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint(index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		query := strings.Join(strings.Fields(body)[3:3+words], " ")
		queries = append(queries, query)
		embedder.vectors[query] = zzVector(t, database, index)
	}
	last := &zzRequest{}
	server := func(database *store.Store, embedder *fakeEmbedder) http.Handler {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun, logger: slog.New(zzClock{slog.NewTextHandler(t.Output(), nil), last})})
		return handler
	}
	serve := server(database, embedder)
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s asks, %s comments, %s messages, %s documents, %s windows, %s GB', (select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.artifacts), (select count(*) from public.embeddings), pg_database_size(current_database()) / 1000000000)`)[0])
	project := w.texts(`select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`)[0]
	fmt.Printf("ZZPROJECTS %s\n", w.texts(`select string_agg(format('%s %s asks and %s messages embedded', project_key, asks, messages), '; ' order by asks + messages desc) from (
		select project_key, count(*) filter (where kind = 'ask_part') as asks, count(*) filter (where kind = 'message_block') as messages from public.embeddings
		where kind in ('ask_part', 'message_block') group by 1) held`)[0])
	author := w.texts(`select author from (
		select k.author->>'id' as author from public.asks k join public.issues i on i.key = k.issue_key where i.project_key = $1
		union all select m.author->>'id' from public.messages m join public.issues i on i.key = m.issue_key where i.project_key = $1) wrote group by 1 order by count(*) desc, 1 limit 1`, project)[0]
	status := w.texts(`select status from public.issues where project_key = $1 group by 1 having count(*) > 200 order by count(*), 1 limit 1`, project)[0]
	fmt.Printf("ZZFILTERS author %s, status %s\n", author, status)
	forms := []struct {
		name string
		form int32
	}{{"main", zzMain}, {"walk", zzBefore}, {"limit", zzHead}}
	filters := []struct {
		name   string
		filter func(time.Time) string
	}{{"no filter", func(time.Time) string { return "" }}, {"changed in a day", func(at time.Time) string {
		return "&updated_since=" + url.QueryEscape(at.UTC().Add(-24*time.Hour).Format(time.RFC3339))
	}}, {"one author", func(time.Time) string { return "&author=" + url.QueryEscape(author) }}, {"a status", func(time.Time) string { return "&status=" + status }}}
	target := func(query, filter string) string {
		return "/api/v1/search/results?limit=50&project=" + project + "&q=" + url.QueryEscape(query) + filter
	}
	const counted = `select kind, count(*) from (select 'ask_part' as kind from (select from public.embeddings x where x.kind = 'ask_part' and x.embedding is not null and x.model = $2 and x.embedded_at <= $3 and x.project_key = $1 limit 40001) a
		union all select 'message_block' from (select from public.embeddings x where x.kind = 'message_block' and x.embedding is not null and x.model = $2 and x.embedded_at <= $3 and x.project_key = $1 limit 40001) m
		union all select 'issue' from (select from public.embeddings x where x.kind = 'issue' and x.embedding is not null and x.model = $2 and x.embedded_at <= $3 and x.project_key = $1 limit 40001) i) held group by 1 order by 1`
	fmt.Printf("ZZHEAP %s\n", w.texts(`select format('embeddings %s heap pages for %s rows, its TOAST table %s pages', c.relpages, c.reltuples::bigint, (select t.relpages from pg_class t where t.oid = c.reltoastrelid)) from pg_class c where c.oid = 'public.embeddings'::regclass`)[0])
	for _, at := range w.times {
		started := time.Now()
		found := w.texts(`select string_agg(format('%s %s', kind, count), ', ') from (`+counted+`) c`, project, embedder.Identity(), at.at)[0]
		fmt.Printf("ZZTEXTS %-14s | %s | counted in %d ms\n", at.name, found, time.Since(started).Milliseconds())
	}
	capture := &zzCapture{}
	captured := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 8, 0, 0
		config.ConnConfig.Tracer = capture
	})
	captured.TextVersionsReachMargin = asOfReachMargin
	record := server(captured, embedder)
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	held := func() string {
		var text string
		if err := conn.QueryRow(t.Context(), `select format('embeddings %s, its TOAST table %s, its vector indexes %s, its other indexes and TOAST index %s, all the rest %s',
			count(*) filter (where c.oid = e.oid), count(*) filter (where c.oid = e.reltoastrelid), count(*) filter (where c.relname like 'embeddings_cosine%'),
			count(*) filter (where c.relname not like 'embeddings_cosine%' and c.relkind = 'i' and (c.relname like 'embeddings%' or c.oid in (select indexrelid from pg_index where indrelid = e.reltoastrelid))),
			count(*) filter (where c.oid is null or c.oid <> e.oid and c.oid <> e.reltoastrelid and not (c.relkind = 'i' and (c.relname like 'embeddings%' or c.oid in (select indexrelid from pg_index where indrelid = e.reltoastrelid)))))
			from pg_buffercache b left join pg_class c on b.relfilenode = pg_relation_filenode(c.oid) and c.relkind in ('r', 'i', 't', 'm'), pg_class e
			where e.oid = 'public.embeddings'::regclass and b.relfilenode is not null`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	cold := func(at zzTimes, filter int, asked []string) {
		for number, query := range asked {
			for _, form := range forms {
				zzForm.Store(form.form)
				capture.take()
				w.ask(record, target(query, filters[filter].filter(at.at)), at.at)
				statement := zzLongest(capture.take())
				w.emptyCaches()
				read := w.fromDisk(searchMeaningScan, statement)
				fmt.Printf("ZZBLOCKS %-14s | %-16s | query %d | %-4s | %.0f blocks read, %.0f for the planning, %.0f found, %.0f MB, %.0f ms of which %.0f reading | %s\n",
					at.name, filters[filter].name, number, form.name, read.blocks, read.planningBlocks, read.hit, read.diskMB, read.ms, read.readMS, held())
			}
		}
		few := searchAsOfFewTexts(asof.CutAt(at.at).Literal(), 0)
		w.emptyCaches()
		read := w.fromDisk(nil, zzStatement{sql: few, args: []any{project, searchWholeTexts, embedder.Identity()}})
		again := w.fromDisk(nil, zzStatement{sql: few, args: []any{project, searchWholeTexts, embedder.Identity()}})
		fmt.Printf("ZZBLOCKS %-14s | the count | %.0f blocks read, %.0f MB, %.0f ms, and %.0f ms from memory\n", at.name, read.blocks, read.diskMB, read.ms, again.ms)
	}
	cold(w.times[0], 0, queries[:2])
	cold(w.times[1], 0, queries[:2])
	w.stage("recent times read from an empty cache")
	degraded := 0
	warm := func(at zzTimes, filter int) {
		took, answers, unlike := map[string][]float64{}, map[string]string{}, map[string]int{}
		for _, query := range queries {
			for turn := range 4 {
				for _, form := range forms {
					zzForm.Store(form.form)
					*last = zzRequest{server: -1}
					_, answer := w.ask(serve, target(query, filters[filter].filter(at.at)), at.at)
					if turn > 0 {
						took[form.name] = append(took[form.name], float64(last.server.Microseconds())/1000)
					}
					answers[form.name] = zzTook.ReplaceAllString(answer, `"took":0`)
				}
			}
			for _, form := range forms[1:] {
				if answers[form.name] != answers["main"] {
					unlike[form.name]++
					mine, mains := zzHits(answers[form.name]), zzHits(answers["main"])
					more := slices.DeleteFunc(slices.Clone(mine), func(id string) bool { return slices.Contains(mains, id) })
					less := slices.DeleteFunc(slices.Clone(mains), func(id string) bool { return slices.Contains(mine, id) })
					fmt.Printf("ZZDIFFERS %-14s | %-16s | %q | %s has %d hits and main %d; only it has %d, only main %d: %.200v\n", at.name, filters[filter].name, query, form.name, len(mine), len(mains), len(more), len(less), less)
				}
			}
			if strings.Contains(answers["main"], `"degraded":"`) {
				degraded++
			}
		}
		line := fmt.Sprintf("ZZWARM %-14s | %-16s", at.name, filters[filter].name)
		for _, form := range forms {
			spent := slices.Sorted(slices.Values(took[form.name]))
			line += fmt.Sprintf(" | %s median %.0f, slowest %.0f, other answers %d of %d", form.name, spent[len(spent)/2], spent[len(spent)-1], unlike[form.name], len(queries))
		}
		fmt.Println(line)
	}
	for filter := range filters {
		for _, at := range w.times {
			warm(at, filter)
		}
	}
	w.stage("times from memory")
	for _, at := range w.times {
		cut := asof.CutAt(at.at)
		day := at.at.Add(-24 * time.Hour)
		for filter := range filters {
			parameters := searchParameters{text: queries[1], project: project, limit: 50, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
			switch filter {
			case 1:
				parameters.since = &day
			case 2:
				parameters.author = author
			case 3:
				parameters.status = status
			}
			var few searchKinds
			if err := database.Pool.QueryRow(t.Context(), searchAsOfFewTexts(cut.Literal(), 0), project, searchWholeTexts, embedder.Identity()).Scan(&few); err != nil {
				t.Fatal(err)
			}
			args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), parameters, embedder.vectors[queries[1]], embedder.Identity())
			line := fmt.Sprintf("ZZWAY %-14s | %-16s", at.name, filters[filter].name)
			for _, form := range forms {
				zzForm.Store(form.form)
				bound, err := asof.Bind(searchAsOfMeaningQueryComparing(store.TextVersions{Cut: cut.Time()}, parameters.ranksFirstAtACut(), meaningOneProject, few, 0), cut)
				if err != nil {
					t.Fatal(err)
				}
				walks := searchWalksAtTheCut(t, database, explaintest.Statement{SQL: bound, Args: args})
				for _, kind := range []string{"ask", "message"} {
					way := "sorts"
					if walks[kind] != "" {
						way = "walks"
					}
					line += fmt.Sprintf(" | %s %s %s", form.name, kind, way)
				}
			}
			fmt.Println(line)
		}
	}
	w.stage("ways planned")
	for _, at := range w.times {
		if slices.Contains([]string{"85% of the log", "70% of the log", "50% of the log"}, at.name) {
			cold(at, 0, queries[:1])
		}
	}
	cold(w.times[0], 1, queries[:1])
	fmt.Printf("ZZDONE %d answers of main degraded\n", degraded)
	zzForm.Store(zzHead)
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

func searchWalksAtTheCut(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]string {
	t.Helper()
	plan := explainSearch(t, database, statement, searchMeaningScan, "costs", "search at the cut", 1)
	tree, catalog := newSearchPlanTree(t, plan), newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	walks := map[string]string{}
	for _, kind := range []string{"ask", "message"} {
		for _, at := range arms[searchMeaningArmKinds[kind]] {
			if node := tree.nodes[at]; node.Relation == "embeddings" {
				walks[kind] = ""
				if strings.HasPrefix(node.Index, "embeddings_cosine") {
					walks[kind] = node.Index
				}
			}
		}
		if _, read := walks[kind]; !read {
			t.Fatalf("the %s arm's plan reads no text:\n%s", kind, explaintest.Outline(t, plan))
		}
	}
	return walks
}

func zzHits(answer string) []string {
	var found struct {
		Results []struct{ Kind, ID string }
	}
	if err := json.Unmarshal([]byte(answer), &found); err != nil {
		panic(err)
	}
	var hits []string
	for _, hit := range found.Results {
		hits = append(hits, hit.Kind+"/"+hit.ID)
	}
	return hits
}
