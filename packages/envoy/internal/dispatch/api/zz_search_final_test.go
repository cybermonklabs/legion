package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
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

func TestZZSearchFinal(t *testing.T) {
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
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"middle", middle}, {"early", early}}
	fmt.Printf("ZZSHARE %.4f of the documents changed after %s, twice that after %s, %s before the newest event\n", share, day.UTC().Format(time.RFC3339), twoDays.UTC().Format(time.RFC3339), newest.Sub(day))
	for _, at := range w.times {
		fmt.Printf("ZZAFTER %s: %s\n", at.name, w.texts(`select format('%s documents and %s issues changed after it, %s events', (select count(*) from public.document_search where created_at > $1),
			count(distinct issue_key), count(*)) from public.events where created_at > $1`, at.at)[0])
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	type zzQuery struct {
		group, text       string
		documents, issues int
	}
	count := func(text string) (documents, issues int) {
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from public.document_search d where d.search @@ websearch_to_tsquery('english', $1)),
			(select count(*) from public.issues i where i.search @@ websearch_to_tsquery('english', $1))`, text).Scan(&documents, &issues); err != nil {
			t.Fatal(err)
		}
		return documents, issues
	}
	type held struct {
		word  string
		found int
	}
	var words []held
	for _, word := range w.texts(`select word from (select distinct lower(word) as word from (select body from public.comments order by md5(id::text) limit 3000) c, regexp_split_to_table(c.body, '[^A-Za-z]+') word where length(word) > 3) d order by md5(word) limit 500`) {
		documents, issues := count(word)
		words = append(words, held{word, documents + issues})
	}
	slices.SortFunc(words, func(a, b held) int { return a.found - b.found })
	fmt.Printf("ZZWORDS %d words, texts that hold one: least %d, tenth %d, median %d, ninetieth %d, most %d\n", len(words), words[0].found, words[len(words)/10].found, words[len(words)/2].found, words[len(words)*9/10].found, words[len(words)-1].found)
	random := rand.New(rand.NewPCG(7, 7))
	var searches []zzQuery
	var queries []string
	for index, want := range []struct {
		group string
		words int
		found float64
	}{
		{"few", 1, 100}, {"few", 3, 200},
		{"usual", 1, 400}, {"usual", 1, 3400}, {"usual", 2, 500}, {"usual", 2, 3000}, {"usual", 3, 1100},
		{"many", 2, 17000}, {"many", 2, 24000},
	} {
		target := max(want.found*zzScale(t), 3)
		best, miss := zzQuery{}, math.Inf(1)
		for number := want.words; number <= 14 && miss > 0.35; number++ {
			for range 60 {
				picked := make([]string, number)
				for i := range picked {
					near := words[len(words)-1-random.IntN(len(words))]
					for try := 0; try < 20 && float64(near.found) < target; try++ {
						near = words[len(words)-1-random.IntN(len(words))]
					}
					picked[i] = near.word
				}
				if number == 1 {
					picked[0] = slices.MinFunc(words, func(a, b held) int {
						return cmp.Compare(math.Abs(math.Log(float64(max(a.found, 1))/target)), math.Abs(math.Log(float64(max(b.found, 1))/target)))
					}).word
				}
				text := strings.Join(picked, " ")
				documents, issues := count(text)
				if off := math.Abs(math.Log(float64(max(documents+issues, 1)) / target)); off < miss {
					best, miss = zzQuery{want.group, text, documents, issues}, off
				}
				if miss < 0.1 || number == 1 {
					break
				}
			}
		}
		fmt.Printf("ZZQUERY %-5s | %d words | %d documents and %d issues hold them now, wanted %.0f | %s\n", best.group, len(strings.Fields(best.text)), best.documents, best.issues, target, best.text)
		searches = append(searches, best)
		queries = append(queries, best.text)
		embedder.vectors[best.text] = zzVector(t, database, index)
	}
	issueWords := map[string]int{}
	for _, word := range w.texts(`select word from (select distinct lower(word) as word from (select title from public.issues order by md5(key) limit 3000) c, regexp_split_to_table(c.title, '[^A-Za-z]+') word where length(word) > 3) d order by md5(word) limit 300`) {
		_, issues := count(word)
		issueWords[word] = issues
	}
	for index, want := range []float64{1000, 4000, 12000} {
		target := max(want*zzScale(t), 3)
		best := slices.MinFunc(slices.Sorted(maps.Keys(issueWords)), func(a, b string) int {
			return cmp.Compare(math.Abs(math.Log(float64(max(issueWords[a], 1))/target)), math.Abs(math.Log(float64(max(issueWords[b], 1))/target)))
		})
		documents, issues := count(best)
		fmt.Printf("ZZQUERY issue | 1 words | %d documents and %d issues hold them now, wanted %.0f issues | %s\n", documents, issues, target, best)
		searches = append(searches, zzQuery{"issue", best, documents, issues})
		embedder.vectors[best] = zzVector(t, database, 20+index)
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
	middling := w.texts(`select p.project_key from (
		select e.project_key, count(*) as held, row_number() over (order by count(*) desc) as place, count(*) over () as places
		from public.embeddings e where e.kind in ('ask_part', 'message_block') and e.project_key is not null group by 1) p order by abs(p.place - (p.places + 1) / 2), p.place limit 1`)[0]
	fmt.Printf("ZZPROJECTS %s\n", w.texts(`select string_agg(format('%s %s asks and %s messages embedded', project_key, asks, messages), '; ' order by asks + messages desc) from (
		select project_key, count(*) filter (where kind = 'ask_part') as asks, count(*) filter (where kind = 'message_block') as messages from public.embeddings
		where kind in ('ask_part', 'message_block') group by 1) held`)[0])
	author := w.texts(`select author->>'id' from public.comments where created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	status := w.texts(`select payload->>'status' from public.events where type like 'issue.%' and payload ? 'status' and created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	since := func(at time.Time) string {
		return "&updated_since=" + url.QueryEscape(at.UTC().Add(-24*time.Hour).Format(time.RFC3339))
	}
	narrowed := []struct {
		name   string
		filter func(time.Time) string
	}{
		{"one status", func(time.Time) string { return "&status=" + status }}, {"one author", func(time.Time) string { return "&author=" + url.QueryEscape(author) }},
		{"changed in a day", since}, {"the largest, changed in a day", func(at time.Time) string { return "&project=" + project + since(at) }},
		{"a middle one, changed in a day", func(at time.Time) string { return "&project=" + middling + since(at) }},
	}
	shapes := []struct{ name, filter string }{{"no filter", ""}, {"the largest project", "&project=" + project}, {"documents alone", "&kind=document"}, {"issues alone", "&kind=issue"}}
	forms := []struct {
		name string
		form int32
	}{{"main", zzMain}, {"before", zzBefore}, {"docs", zzDocs}, {"rowed", zzRowed}, {"ranked", zzHead}}
	degraded := regexp.MustCompile(`"degraded":"[^"]+"`)
	pairs, different, marked := 0, 0, 0
	for _, at := range w.times {
		for _, shape := range shapes {
			took := map[string]map[string][]float64{}
			for _, search := range searches {
				answers := map[string]string{}
				one := map[string][]float64{}
				for turn := range 6 {
					for _, form := range forms {
						if form.form == zzMain && turn > 2 {
							continue
						}
						zzForm.Store(form.form)
						*last = zzRequest{server: -1}
						_, answer := w.ask(serve, "/api/v1/search/results?limit=50&q="+url.QueryEscape(search.text)+shape.filter, at.at)
						if last.server < 0 {
							t.Fatal("the search wrote no request line")
						}
						if turn > 0 {
							one[form.name] = append(one[form.name], float64(last.server.Microseconds())/1000)
						}
						answers[form.name] = zzTook.ReplaceAllString(answer, "")
					}
				}
				total := regexp.MustCompile(`"total":[0-9]+`).FindString(answers["main"])
				line := fmt.Sprintf("ZZONE %-9s | %-19s | %-5s | %2d words | %s | %d results", at.name, shape.name, search.group, len(strings.Fields(search.text)), total, strings.Count(answers["main"], `"kind":`))
				for _, form := range forms {
					spent := slices.Sorted(slices.Values(one[form.name]))
					line += fmt.Sprintf(" | %s %.0f (%.0f)", form.name, spent[len(spent)/2], spent[len(spent)-1])
					if took[search.group] == nil {
						took[search.group] = map[string][]float64{}
					}
					took[search.group][form.name] = append(took[search.group][form.name], spent...)
					if form.name == "main" {
						continue
					}
					pairs++
					if degraded.MatchString(answers["main"]) || degraded.MatchString(answers[form.name]) {
						marked++
					}
					if answers[form.name] != answers["main"] {
						different++
						fmt.Printf("ZZDIFFERENT %s | %s | %s | %q: %d and %d bytes\n", at.name, shape.name, form.name, search.text, len(answers["main"]), len(answers[form.name]))
						if different < 4 {
							x, y := answers["main"], answers[form.name]
							k := 0
							for k < min(len(x), len(y)) && x[k] == y[k] {
								k++
							}
							fmt.Printf("ZZDIFFERENT   main ...%.300s\nZZDIFFERENT   %s ...%.300s\n", x[max(0, k-150):], form.name, y[max(0, k-150):])
						}
					}
				}
				fmt.Println(line)
			}
			for _, group := range []string{"few", "usual", "many", "issue"} {
				line := fmt.Sprintf("ZZGROUP %-9s | %-19s | %-5s", at.name, shape.name, group)
				for _, form := range forms {
					spent := slices.Sorted(slices.Values(took[group][form.name]))
					line += fmt.Sprintf(" | %s median %.0f, 95th %.0f, slowest %.0f", form.name, spent[len(spent)/2], spent[len(spent)*19/20-1], spent[len(spent)-1])
				}
				fmt.Println(line)
			}
		}
		w.stage(at.name + " read")
	}
	for _, at := range w.times {
		for _, shape := range narrowed {
			took := map[string][]float64{}
			for _, search := range []zzQuery{searches[2], searches[5], searches[7], searches[len(searches)-2]} {
				answers := map[string]string{}
				for turn := range 4 {
					for _, form := range forms {
						if form.form == zzDocs || form.form == zzRowed || form.form == zzMain && turn > 1 {
							continue
						}
						zzForm.Store(form.form)
						*last = zzRequest{server: -1}
						_, answer := w.ask(serve, "/api/v1/search/results?limit=50&q="+url.QueryEscape(search.text)+shape.filter(at.at), at.at)
						if turn > 0 {
							took[form.name] = append(took[form.name], float64(last.server.Microseconds())/1000)
						}
						answers[form.name] = zzTook.ReplaceAllString(answer, "")
					}
				}
				for _, name := range []string{"before", "ranked"} {
					pairs++
					if answers[name] != answers["main"] {
						different++
						fmt.Printf("ZZDIFFERENT %s | %s | %s | %q: %d and %d bytes\n", at.name, shape.name, name, search.text, len(answers["main"]), len(answers[name]))
					}
				}
			}
			line := fmt.Sprintf("ZZNARROW %-9s | %-30s", at.name, shape.name)
			for _, name := range []string{"main", "before", "ranked"} {
				spent := slices.Sorted(slices.Values(took[name]))
				line += fmt.Sprintf(" | %s median %.0f, slowest %.0f", name, spent[len(spent)/2], spent[len(spent)-1])
			}
			fmt.Println(line)
		}
	}
	w.stage("filters read")
	fmt.Printf("ZZPAIRS %d answers compared, %d differ, %d marked degraded\n", pairs, different, marked)
	names := map[int32]string{zzMain: "main", zzHead: "head", zzBefore: "before"}
	compared, unlike := 0, map[string]int{}
	for _, at := range w.times {
		cut := asof.CutAt(at.at)
		for _, held := range w.texts(`select distinct project_key from public.embeddings where kind in ('ask_part', 'message_block') and project_key is not null order by 1`) {
			one := struct{ project, author, status string }{held, "", ""}
			for _, author := range w.texts(`select m.author->>'id' from public.messages m join public.issues i on i.key = m.issue_key where i.project_key = $1 group by 1 order by count(*) desc, 1 limit 1`, held) {
				one.author = author
			}
			for _, status := range w.texts(`select status from public.issues where project_key = $1 group by 1 order by count(*) desc, 1 limit 1`, held) {
				one.status = status
			}
			day := at.at.Add(-24 * time.Hour)
			for _, filter := range []struct {
				name string
				set  func(*searchParameters)
			}{
				{"no filter", func(*searchParameters) {}}, {"one author", func(p *searchParameters) { p.author = one.author }},
				{"one status", func(p *searchParameters) { p.status = one.status }}, {"changed in 24 hours", func(p *searchParameters) { p.since = &day }},
			} {
				parameters := searchParameters{text: searches[1].text, project: held, limit: 50, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
				filter.set(&parameters)
				args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), parameters, embedder.vectors[searches[1].text], embedder.Identity())
				walks := map[int32]map[string]string{}
				for form := range names {
					zzForm.Store(form)
					bound, err := asof.Bind(searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, parameters.ranksFirstAtACut(), 0), cut)
					if err != nil {
						t.Fatal(err)
					}
					walks[form] = searchWalksAtTheCut(t, database, explaintest.Statement{SQL: bound, Args: args})
				}
				for _, kind := range []string{"ask", "message"} {
					compared++
					way := func(form int32) string {
						return map[bool]string{true: "sorts", false: "walks the index"}[walks[form][kind] == ""]
					}
					for _, form := range []int32{zzHead, zzBefore} {
						if way(form) != way(zzMain) {
							unlike[names[form]+" "+way(form)+" where main "+way(zzMain)]++
							fmt.Printf("ZZUNLIKE %s | %s, %s | the %s arm: main %s, %s %s\n", at.name, held, filter.name, kind, way(zzMain), names[form], way(form))
						}
					}
					if held == project || held == middling {
						fmt.Printf("ZZWALK %-9s | %s, %-19s | %-7s | main %s, head %s, before %s\n", at.name, held, filter.name, kind, way(zzMain), way(zzHead), way(zzBefore))
					}
				}
			}
		}
	}
	fmt.Printf("ZZWALKS %d arms planned under each statement; unlike main: %v\n", compared, unlike)
	w.stage("walks planned")
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	plans := json.NewEncoder(out)
	w.settings, w.timing = searchMeaningScan, true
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
	for _, search := range []zzQuery{searches[5], searches[7], searches[len(searches)-1]} {
		for _, form := range forms {
			zzForm.Store(form.form)
			capture.take()
			w.ask(record, "/api/v1/search/results?limit=50&q="+url.QueryEscape(search.text), w.times[0].at)
			for _, plan := range w.explain(conn, []zzStatement{zzLongest(capture.take())}) {
				fmt.Printf("ZZPLAN %s | %s | planning %.0f execution %.0f ms\n", search.group, form.name, plan.planning, plan.execution)
				if err := plans.Encode(map[string]any{"group": search.group, "form": form.name, "plan": json.RawMessage(plan.raw)}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	zzForm.Store(zzHead)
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
