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

func TestZZSearchSort(t *testing.T) {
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
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"an hour", newest.Add(-time.Hour)}, {"middle", middle}, {"early", early}}
	fmt.Printf("ZZSHARE %.4f of the documents changed after %s, twice that after %s, %s before the newest event\n", share, day.UTC().Format(time.RFC3339), twoDays.UTC().Format(time.RFC3339), newest.Sub(day))
	for _, at := range w.times {
		fmt.Printf("ZZAFTER %s: %s\n", at.name, w.texts(`select format('%s documents and %s issues changed after it, %s events', (select count(*) from public.document_search where created_at > $1),
			count(distinct issue_key), count(*)) from public.events where created_at > $1`, at.at)[0])
	}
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
	middling := w.texts(`select p.project_key from (
		select e.project_key, count(*) as held, row_number() over (order by count(*) desc) as place, count(*) over () as places
		from public.embeddings e where e.kind in ('ask_part', 'message_block') and e.project_key is not null group by 1) p order by abs(p.place - (p.places + 1) / 2), p.place limit 1`)[0]
	fmt.Printf("ZZPROJECTS %s\n", w.texts(`select string_agg(format('%s %s asks and %s messages embedded', project_key, asks, messages), '; ' order by asks + messages desc) from (
		select project_key, count(*) filter (where kind = 'ask_part') as asks, count(*) filter (where kind = 'message_block') as messages from public.embeddings
		where kind in ('ask_part', 'message_block') group by 1) held`)[0])
	author := w.texts(`select author->>'id' from public.comments where created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	status := w.texts(`select payload->>'status' from public.events where type like 'issue.%' and payload ? 'status' and created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early)[0]
	of := func(project string) string {
		return w.texts(`select author from (
			select k.author->>'id' as author from public.asks k join public.issues i on i.key = k.issue_key where i.project_key = $1 and k.created_at < $2
			union all select m.author->>'id' from public.messages m join public.issues i on i.key = m.issue_key where i.project_key = $1 and m.created_at < $2) wrote
			group by 1 order by count(*) desc, 1 limit 1`, project, early)[0]
	}
	stood := func(project string) string {
		return w.texts(`select e.payload->>'status' from public.events e join public.issues i on i.key = e.issue_key
			where i.project_key = $1 and e.type like 'issue.%' and e.payload ? 'status' and e.created_at < $2 group by 1 order by count(*) desc, 1 limit 1`, project, early)[0]
	}
	type narrowed struct{ project, author, status string }
	largest, mid := narrowed{project, of(project), stood(project)}, narrowed{middling, of(middling), stood(middling)}
	since := func(at time.Time) string {
		return "&updated_since=" + url.QueryEscape(at.UTC().Add(-24*time.Hour).Format(time.RFC3339))
	}
	fixed := func(filter string) func(time.Time) string { return func(time.Time) string { return filter } }
	type zzShape struct {
		name   string
		turns  int
		filter func(time.Time) string
	}
	rareIn := func(project string) string {
		for _, one := range w.texts(`select e.payload->>'status' from public.events e join public.issues i on i.key = e.issue_key
			where i.project_key = $1 and e.type like 'issue.%' and e.payload ? 'status' and e.created_at < $2 group by 1 having count(*) > 5 order by count(*), 1 limit 1`, project, early) {
			return one
		}
		return "triage"
	}
	ten := func(at time.Time) string {
		return "&updated_since=" + url.QueryEscape(at.UTC().Add(-240*time.Hour).Format(time.RFC3339))
	}
	_, _ = author, status
	var shapes []zzShape
	for _, one := range []struct {
		name string
		narrowed
	}{{"the largest", largest}, {"a middle one", mid}} {
		within := "&project=" + one.project
		shapes = append(shapes, zzShape{one.name + ", no filter", 3, fixed(within)}, zzShape{one.name + ", one author", 3, fixed(within + "&author=" + url.QueryEscape(one.author))},
			zzShape{one.name + ", one status", 3, fixed(within + "&status=" + one.status)}, zzShape{one.name + ", a rare status", 3, fixed(within + "&status=" + rareIn(one.project))},
			zzShape{one.name + ", changed in a day", 3, func(at time.Time) string { return within + since(at) }}, zzShape{one.name + ", changed in ten days", 3, func(at time.Time) string { return within + ten(at) }})
	}
	fmt.Printf("ZZSHAPES %+v %+v, author %s, status %s\n", largest, mid, author, status)
	modes := []struct{ name, more string }{{"by meaning", ""}}
	names := map[int32]string{zzMain: "main", zzHead: "head", zzListed: "listed", zzPlain: "plain"}
	type zzArm struct {
		way  string
		cost float64
	}
	arms := func(sql string, args []any, extra ...string) map[string]zzArm {
		plan := explainSearch(t, database, explaintest.Statement{SQL: sql, Args: args}, append(append([]string{}, searchMeaningScan...), extra...), "costs", "search at the cut", 1)
		var root map[string]any
		if err := json.Unmarshal(plan, &root); err != nil {
			t.Fatal(err)
		}
		found := map[string]zzArm{}
		var walk func(node map[string]any, above []map[string]any)
		walk = func(node map[string]any, above []map[string]any) {
			if node["Relation Name"] == "embeddings" {
				text, _ := json.Marshal(node)
				for _, kind := range []string{"ask", "message"} {
					if !strings.Contains(string(text), map[string]string{"ask": "ask_part", "message": "message_block"}[kind]) {
						continue
					}
					way := "sorts"
					if index, _ := node["Index Name"].(string); strings.HasPrefix(index, "embeddings_cosine") {
						way = "walks"
					}
					for at := len(above) - 1; at > 0; at-- {
						if above[at-1]["Node Type"] == "Limit" {
							found[kind] = zzArm{way, above[at]["Total Cost"].(float64)}
							break
						}
					}
				}
			}
			kids, _ := node["Plans"].([]any)
			for _, kid := range kids {
				walk(kid.(map[string]any), append(above[:len(above):len(above)], node))
			}
		}
		walk(root, nil)
		return found
	}
	compared, ways, turned, least := 0, map[string]int{}, map[string]int{}, map[string]float64{}
	for _, at := range w.times {
		cut := asof.CutAt(at.at)
		for _, held := range w.texts(`select project_key from public.embeddings where kind in ('ask_part', 'message_block') and project_key is not null group by 1 order by count(*) desc`) {
			one := narrowed{held, "", ""}
			for _, author := range w.texts(`select m.author->>'id' from public.messages m join public.issues i on i.key = m.issue_key where i.project_key = $1 group by 1 order by count(*) desc, 1 limit 1`, held) {
				one.author = author
			}
			for _, status := range w.texts(`select status from public.issues where project_key = $1 group by 1 order by count(*) desc, 1 limit 1`, held) {
				one.status = status
			}
			day, tenDays := at.at.Add(-24*time.Hour), at.at.Add(-240*time.Hour)
			for _, filter := range []struct {
				name string
				set  func(*searchParameters)
			}{
				{"no filter", func(*searchParameters) {}}, {"one author", func(p *searchParameters) { p.author = one.author }},
				{"one status", func(p *searchParameters) { p.status = one.status }}, {"a rare status", func(p *searchParameters) { p.status = rareIn(held) }},
				{"changed in a day", func(p *searchParameters) { p.since = &day }}, {"changed in ten days", func(p *searchParameters) { p.since = &tenDays }},
			} {
				parameters := searchParameters{text: queries[1], project: held, limit: 50, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
				filter.set(&parameters)
				args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), parameters, embedder.vectors[queries[1]], embedder.Identity())
				planned, indexed := map[int32]map[string]zzArm{}, map[int32]map[string]zzArm{}
				for form := range names {
					zzForm.Store(form)
					bound, err := asof.Bind(searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, parameters.ranksFirstAtACut(), 0), cut)
					if err != nil {
						t.Fatal(err)
					}
					planned[form] = arms(bound, args)
					if form == zzMain || form == zzHead {
						indexed[form] = arms(bound, args, "set local enable_sort = off")
					}
				}
				for _, kind := range []string{"ask", "message"} {
					compared++
					line := fmt.Sprintf("ZZARM %-9s | %-8s | %-19s | %-7s", at.name, held, filter.name, kind)
					for _, form := range []int32{zzMain, zzHead, zzListed, zzPlain} {
						arm := planned[form][kind]
						ways[names[form]+" "+arm.way]++
						line += fmt.Sprintf(" | %s %s %.0f", names[form], arm.way, arm.cost)
						if form != zzMain && arm.way != planned[zzMain][kind].way {
							turned[names[form]+" "+arm.way+" where main "+planned[zzMain][kind].way]++
						}
						if (form == zzMain || form == zzHead) && arm.way == "sorts" && indexed[form][kind].way == "walks" {
							room := 100 * (indexed[form][kind].cost/arm.cost - 1)
							line += fmt.Sprintf(" (room %.2f%%)", room)
							if low, seen := least[names[form]]; !seen || room < low {
								least[names[form]] = room
							}
						}
					}
					fmt.Println(line)
				}
			}
		}
	}
	fmt.Printf("ZZWALKS %d arms planned under each statement; %v; unlike main: %v; least room to the turn, which is 1%%: %v\n", compared, ways, turned, least)
	w.stage("walks planned")
	forms := []struct {
		name string
		form int32
	}{{"main", zzMain}, {"head", zzHead}, {"listed", zzListed}, {"plain", zzPlain}}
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
							ids := func(answer string) map[string]bool {
								found := map[string]bool{}
								for _, one := range regexp.MustCompile(`"id":"([^"]+)"`).FindAllStringSubmatch(answer, -1) {
									found[one[1]] = true
								}
								return found
							}
							mine, theirs, gained, lost := ids(held[form.name]), ids(held["main"]), 0, 0
							for id := range mine {
								if !theirs[id] {
									gained++
								}
							}
							for id := range theirs {
								if !mine[id] {
									lost++
								}
							}
							total := regexp.MustCompile(`"total":[0-9]+`)
							fmt.Printf("ZZDIFFERENT %s | %s | %s | %q: %d hits more and %d fewer than main's %d, %s against main's %s\n", at.name, shape.name, form.name, query, gained, lost, len(theirs), total.FindString(held[form.name]), total.FindString(held["main"]))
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
	zzForm.Store(zzHead)
}
