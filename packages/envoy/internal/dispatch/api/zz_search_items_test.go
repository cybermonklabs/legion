package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var zzTook = regexp.MustCompile(`"took_ms":[0-9]+|"search_id":"[^"]*"`)

func TestZZSearchItems(t *testing.T) {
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
	var oldest, newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select min(created_at), max(created_at) from public.events`).Scan(&oldest, &newest); err != nil {
		t.Fatal(err)
	}
	span := newest.Sub(oldest)
	w.times = []zzTimes{{"recent", newest.Add(-time.Hour)}, {"half", oldest.Add(span * 3 / 4)}, {"early", oldest.Add(span / 3)}}
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{2, 3, 5, 8} {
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
	server := func(database *store.Store) http.Handler {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun})
		return handler
	}
	serve, record := server(database), server(captured)
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	w.settings = searchMeaningScan
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s asks, %s comments, %s messages, %s text versions, %s windows', (select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.search_text_versions), (select count(*) from public.embeddings))`)[0])
	projects := w.texts(`select project_key from public.issues group by 1 order by count(*) desc, 1`)
	author := func(order string) string {
		return w.texts(`select id from (select author->>'id' as id from public.asks union all select author->>'id' from public.messages) a where id ~ '^[^ ]+$' group by 1 order by count(*) ` + order + `, 1 limit 1`)[0]
	}
	fmt.Printf("ZZSCOPE projects %s and %s, of %d; authors %s and %s\n", projects[0], projects[len(projects)-1], len(projects), author("desc"), author("asc"))
	shapes := []struct{ name, filter string }{
		{"no filter", ""},
		{"the largest project", "&project=" + projects[0]},
		{"the smallest project", "&project=" + projects[len(projects)-1]},
		{"the busiest author", "&author=" + url.QueryEscape(author("desc"))},
		{"the rarest author", "&author=" + url.QueryEscape(author("asc"))},
		{"one status", "&status=" + w.texts(`select status from public.issues group by 1 order by count(*), 1 limit 1`)[0]},
		{"changed in the last day", ""},
		{"asks alone, rarest author", "&kind=ask&author=" + url.QueryEscape(author("asc"))},
		{"largest project, rarest author", "&project=" + projects[0] + "&author=" + url.QueryEscape(author("asc"))},
	}
	pairs, different := 0, 0
	for _, at := range w.times {
		for _, shape := range shapes {
			if shape.name == "changed in the last day" {
				shape.filter = "&updated_since=" + url.QueryEscape(at.at.Add(-24*time.Hour).UTC().Format(time.RFC3339))
			}
			took := map[bool][]float64{}
			slowest, blocks, walked := map[bool]float64{}, map[bool][]float64{}, map[bool][]float64{}
			hits := 0
			for number, query := range queries {
				target := "/api/v1/search?limit=50&q=" + url.QueryEscape(query) + shape.filter
				held := map[bool]string{}
				for turn := range 4 {
					for _, items := range []bool{false, true} {
						zzSearchPerItem.Store(items)
						spent, answer := w.ask(serve, target, at.at)
						ms := float64(spent.Microseconds()) / 1000
						if turn > 0 {
							took[items] = append(took[items], ms)
							slowest[items] = max(slowest[items], ms)
						}
						held[items] = zzTook.ReplaceAllString(answer, "")
					}
				}
				hits += strings.Count(held[false], `"kind":`)
				pairs++
				if held[false] != held[true] {
					different++
					first := 0
					for first < min(len(held[false]), len(held[true])) && held[false][first] == held[true][first] {
						first++
					}
					fmt.Printf("ZZDIFFERENT %s %s %d: %d and %d bytes, from %d: %.160q and %.160q\n", at.name, shape.name, number, len(held[false]), len(held[true]), first, held[false][max(0, first-60):], held[true][max(0, first-60):])
				}
				for _, items := range []bool{false, true} {
					zzSearchPerItem.Store(items)
					capture.take()
					w.ask(record, target, at.at)
					for _, plan := range w.explain(conn.Conn(), capture.take()) {
						if !strings.Contains(plan.text, "meaning_message_candidates") && !strings.Contains(plan.text, "meaning_ask_candidates") {
							continue
						}
						blocks[items] = append(blocks[items], plan.buffers)
						walked[items] = append(walked[items], zzWindows(plan.raw))
						if number == 0 {
							line, _ := json.Marshal(map[string]any{"variant": shape.name, "at": at.name, "route": fmt.Sprint(items), "plan": json.RawMessage(plan.raw), "sql": plan.text})
							fmt.Fprintln(out, string(line))
						}
					}
				}
			}
			fmt.Printf("ZZITEMS %-6s %-31s %3d hits | map %5.0f ms median %5.0f slowest %7.0f blocks | per item %5.0f ms median %5.0f slowest %7.0f blocks | windows tested %.0f\n",
				at.name, shape.name, hits, zzMedian(took[false]), slowest[false], zzMedian(blocks[false]), zzMedian(took[true]), slowest[true], zzMedian(blocks[true]), walked[true])
		}
	}
	zzSearchPerItem.Store(false)
	fmt.Printf("ZZPAIRS %d answers compared, %d differ\n", pairs, different)
	w.stage("searches measured")
}

func zzWindows(raw []byte) float64 {
	var explained []struct {
		Plan map[string]any `json:"Plan"`
	}
	if json.Unmarshal(raw, &explained) != nil {
		return -1
	}
	var tested float64
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		number := func(name string) float64 { value, _ := node[name].(float64); return value }
		alias, _ := node["Alias"].(string)
		if node["Node Type"] == "Subquery Scan" && (alias == "e" || strings.HasPrefix(alias, "e_")) {
			tested += number("Actual Rows") * number("Actual Loops")
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(explained[0].Plan)
	return tested
}
