package api

import (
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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestZZSearchRow(t *testing.T) {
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
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"an hour", newest.Add(-time.Hour)}, {"a day", day}, {"middle", middle}, {"early", early}}
	fmt.Printf("ZZSHARE %.4f of the documents changed after %s, twice that after %s, %s before the newest event\n", share, day.UTC().Format(time.RFC3339), twoDays.UTC().Format(time.RFC3339), newest.Sub(day))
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
	last := &zzRequest{}
	server := func(database *store.Store, embedder *fakeEmbedder) http.Handler {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun, logger: slog.New(zzClock{slog.NewTextHandler(t.Output(), nil), last})})
		return handler
	}
	serve := server(database, embedder)
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s asks, %s comments, %s messages, %s documents, %s windows, %s GB', (select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.artifacts), (select count(*) from public.embeddings), pg_database_size(current_database()) / 1000000000)`)[0])
	project := w.texts(`select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`)[0]
	small := w.texts(`select i.project_key from public.issues i join public.comments c on c.issue_key = i.key group by 1 order by count(*), 1 limit 1`)[0]
	author := w.texts(`select author->>'id' from public.comments where created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	status := w.texts(`select payload->>'status' from public.events where type like 'issue.%' and payload ? 'status' and created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	since := func(time.Time) string { return "&updated_since=" + url.QueryEscape(twoDays.UTC().Format(time.RFC3339)) }
	fixed := func(filter string) func(time.Time) string { return func(time.Time) string { return filter } }
	shapes := []struct {
		name   string
		turns  int
		filter func(time.Time) string
	}{
		{"changed the day before", 6, since},
		{"changed the day before, the largest project", 6, func(at time.Time) string { return since(at) + "&project=" + project }},
		{"no filter", 6, fixed("")}, {"the largest project", 6, fixed("&project=" + project)}, {"the smallest project", 2, fixed("&project=" + small)},
		{"asks alone", 6, fixed("&kind=ask")}, {"documents alone", 6, fixed("&kind=document")}, {"one author", 6, fixed("&author=" + url.QueryEscape(author))}, {"one status", 2, fixed("&status=" + status)},
	}
	fmt.Printf("ZZSHAPES largest %s, smallest %s, author %s, status %s\n", project, small, author, status)
	modes := []struct{ name, more string }{{"by meaning", ""}, {"by keywords", "&keywords_only=true"}}
	forms := []struct {
		name string
		form int32
	}{{"main", zzMain}, {"head", zzHead}, {"row", zzRow}}
	degraded := regexp.MustCompile(`"degraded":"[^"]+"`)
	pairs, different, marked := 0, 0, 0
	for _, at := range w.times {
		for _, mode := range modes {
			for _, shape := range shapes {
				turns := shape.turns
				if mode.more != "" {
					turns = 2
				}
				took := map[string][]float64{}
				hits := 0
				for _, query := range queries {
					held := map[string]string{}
					for turn := range turns {
						for _, form := range forms {
							zzForm.Store(form.form)
							*last = zzRequest{server: -1}
							_, answer := w.ask(serve, "/api/v1/search/results?limit=50&q="+url.QueryEscape(query)+shape.filter(at.at)+mode.more, at.at)
							spent := last.server
							if spent < 0 {
								t.Fatal("the search wrote no request line")
							}
							if turn > 0 {
								took[form.name] = append(took[form.name], float64(spent.Microseconds())/1000)
							}
							held[form.name] = zzTook.ReplaceAllString(answer, "")
						}
					}
					hits += strings.Count(held["main"], `"kind":`)
					for _, form := range forms[1:] {
						pairs++
						if degraded.MatchString(held["main"]) || degraded.MatchString(held[form.name]) {
							marked++
						}
						if held[form.name] != held["main"] {
							different++
							fmt.Printf("ZZDIFFERENT %s | %s | %s | %s | %q: %d and %d bytes\n", at.name, mode.name, shape.name, form.name, query, len(held["main"]), len(held[form.name]))
						}
					}
				}
				for _, form := range forms {
					spent := slices.Sorted(slices.Values(took[form.name]))
					fmt.Printf("ZZWARM %-9s | %-11s | %-43s | %s | %4d hits | median %5.0f, 95th %5.0f, slowest %5.0f ms of %d\n", at.name, mode.name, shape.name, form.name, hits,
						spent[len(spent)/2], spent[max(0, len(spent)*19/20-1)], spent[len(spent)-1], len(spent))
				}
			}
		}
		w.stage(at.name + " read")
	}
	fmt.Printf("ZZPAIRS %d answers compared, %d differ, %d marked degraded\n", pairs, different, marked)
	zzForm.Store(zzRow)
}
