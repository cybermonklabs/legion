package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestZZProbeTriggers times an agent's comment and an agent's new title of an issue on three databases of one server with the same content:
// both kinds of search upkeep triggers, the old ones alone, and the new ones alone (kepttriggers/drop.sql applied).
func TestZZProbeTriggers(t *testing.T) {
	size := func(name string, value int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return value
	}
	rounds, each, bulk := size("TRIGGERS_ROUNDS", 66), 5, size("TRIGGERS_BULK", 300000)
	const warm = 6
	actor := map[string]any{"kind": "session", "id": "01a25e83-ca7b-7729-95b5-3befc28d5691"}
	type arm struct {
		name   string
		f      *fixture
		issues []model.Issue
		batch  func()
		times  map[string][][]float64
	}
	dev := embed.NewDev()
	words := func(seed uint64, n int) string {
		r := rand.New(rand.NewPCG(seed, 7))
		var b strings.Builder
		for i := range n {
			if i > 0 && i%60 == 0 {
				b.WriteString("\n\n")
			} else if i > 0 {
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "word%d", r.IntN(9000))
		}
		return b.String()
	}
	var arms []*arm
	for _, name := range []string{"both", "old alone", "new alone"} {
		a := &arm{name: name, f: openFixture(t, name == "new alone"), times: map[string][][]float64{}}
		a.f.api(t, func(input *api.DepsInput) { input.Embedder = dev })
		for i := range 24 {
			a.issues = append(a.issues, a.f.create(t, fmt.Sprintf("Issue %d with a title of usual length", i), words(uint64(i), 250*(1+i%12))))
		}
		for i := range 24 * 20 {
			a.f.request(t, http.MethodPost, "/api/v1/issues/"+a.issues[i%24].Key+"/comments", map[string]any{"body": words(uint64(1000+i), 130), "actor": actor}, http.StatusCreated)
		}
		w, _ := a.f.worker(t)
		must(t, w.Activate(t.Context()))
		grow(t, a.f, bulk)
		if name == "old alone" {
			exec(t, a.f.Pool, `do $$ declare r record; begin
				for r in select tgrelid::regclass as rel, tgname from pg_trigger where not tgisinternal and tgname like 'search\_upkeep\_%' loop
					execute format('alter table %s disable trigger %I', r.rel, r.tgname);
				end loop; end $$`)
			a.batch = func() {}
		} else {
			a.batch = func() {
				for range 200 {
					more, err := w.Batch(t.Context())
					must(t, err)
					if !more {
						return
					}
				}
			}
		}
		t.Logf("RESULT %s: issues %d, comments %d, documents %d, versions %d, embeddings %d; enabled search_upkeep_* triggers %d, enabled old ones %d", name,
			number(t, a.f, `select count(*) from issues`), number(t, a.f, `select count(*) from comments`), number(t, a.f, `select count(*) from artifacts`), number(t, a.f, `select count(*) from artifact_versions`), number(t, a.f, `select count(*) from embeddings`),
			number(t, a.f, `select count(*) from pg_trigger where not tgisinternal and tgname like 'search\_upkeep\_%' and tgenabled <> 'D'`),
			number(t, a.f, `select count(*) from pg_trigger where not tgisinternal and (tgname like 'search\_coverage\_%' or tgname like '%embeddings\_enqueue') and tgenabled <> 'D'`))
		arms = append(arms, a)
	}
	pick := rand.New(rand.NewPCG(3, 5))
	comment := func(a *arm, i int, body string) {
		a.f.request(t, http.MethodPost, "/api/v1/issues/"+a.issues[i].Key+"/comments", map[string]any{"body": body, "actor": actor}, http.StatusCreated)
	}
	title := func(a *arm, i int, body string) {
		a.f.request(t, http.MethodPatch, "/api/v1/issues/"+a.issues[i].Key, map[string]any{"title": body, "actor": actor}, http.StatusOK)
	}
	saves := []struct {
		name string
		do   func(*arm, int, string)
		text func(int) string
	}{
		{"comment", comment, func(n int) string { return words(uint64(50000+n), 130) }},
		{"title", title, func(n int) string { return fmt.Sprintf("Issue with new title %d of usual length", n) }},
	}
	n := 0
	for round := range rounds {
		order := []int{0, 1, 2}
		pick.Shuffle(3, func(i, j int) { order[i], order[j] = order[j], order[i] })
		for _, save := range saves {
			var at []int
			var texts []string
			for range each {
				n++
				at, texts = append(at, pick.IntN(24)), append(texts, save.text(n))
			}
			for _, k := range order {
				a := arms[k]
				var took []float64
				for i := range each {
					begun := time.Now()
					save.do(a, at[i], texts[i])
					took = append(took, float64(time.Since(begun).Microseconds())/1000)
				}
				a.batch()
				if round >= warm {
					a.times[save.name] = append(a.times[save.name], took)
				}
			}
		}
	}
	for _, save := range saves {
		for _, a := range arms {
			all := slices.Sorted(slices.Values(slices.Concat(a.times[save.name]...)))
			raw, err := json.Marshal(a.times[save.name])
			must(t, err)
			t.Logf("RESULT %s, %s: %d saves, middle %.2f ms, 95 %% %.2f ms", save.name, a.name, len(all), all[len(all)/2], all[int(0.95*float64(len(all)))])
			t.Logf("RAW %s|%s|%s", save.name, a.name, raw)
		}
	}
	for _, a := range arms {
		exec(t, a.f.Pool, `do $$ begin execute format('alter database %I set track_functions = ''all''', current_database()); end $$`)
		a.f.Pool.Reset()
		for _, save := range saves {
			exec(t, a.f.Pool, `select pg_stat_reset()`)
			time.Sleep(200 * time.Millisecond)
			for i := range 100 {
				n++
				save.do(a, i%24, save.text(n))
			}
			a.f.Pool.Reset()
			time.Sleep(1500 * time.Millisecond)
			rows, err := a.f.Pool.Query(t.Context(), `select funcname, calls, total_time, self_time, sum(self_time) over () from pg_stat_user_functions where schemaname = 'public' and calls > 0 order by self_time desc limit 16`)
			must(t, err)
			for rows.Next() {
				var name string
				var calls int
				var total, self, sum float64
				must(t, rows.Scan(&name, &calls, &total, &self, &sum))
				t.Logf("FUNCTION %s|%s|%s|calls per save %.2f|total ms per save %.3f|self ms per save %.3f|all functions %.3f", save.name, a.name, name, float64(calls)/100, total/100, self/100, sum/100)
			}
			must(t, rows.Err())
			var ours, old float64
			must(t, a.f.Pool.QueryRow(t.Context(), `select coalesce(sum(self_time) filter (where funcname like 'search\_upkeep%'), 0), coalesce(sum(self_time) filter (where funcname like 'search\_coverage%' or funcname like 'embeddings\_enqueue%'), 0) from pg_stat_user_functions`).Scan(&ours, &old))
			t.Logf("RESULT %s, %s: functions of the new upkeep %.3f ms a save, of the old upkeep %.3f ms a save", save.name, a.name, ours/100, old/100)
			a.batch()
		}
	}
}

// grow copies the fixture's rows, without their triggers, until the tables have a size like production's: issues 38,000, bulk comments and versions, and four times as many windows.
func grow(t *testing.T, f *fixture, bulk int) {
	t.Helper()
	begun := time.Now()
	conn, err := f.Pool.Acquire(context.Background())
	must(t, err)
	defer conn.Release()
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%.90s: %v", statement, err)
		}
	}
	run(`set session_replication_role = replica`)
	run(`set statement_timeout = 0`)
	issues := min(38000, bulk/3)
	run(`insert into issues select (jsonb_populate_record(i, jsonb_build_object('key', 'UP-' || (100000 + n), 'number', 100000 + n, 'rank', i.rank || n))).*
		from generate_series(1, $1::int) n join issues i on i.number = 1 + n % 24`, issues)
	run(`create temp table grown as select n, gen_random_uuid() as id, 'UP-' || (100000 + n % $2::int + 1) as key from generate_series(1, $1::int) n`, bulk, issues)
	run(`create index on grown (n)`)
	run(`create temp table some_comments as select row_number() over () - 1 as place, c as row from comments c limit 200`)
	run(`insert into comments select (jsonb_populate_record(s.row, jsonb_build_object('id', g.id, 'issue_key', g.key))).* from grown g join some_comments s on s.place = g.n % 200`)
	run(`create temp table some_artifacts as select row_number() over () - 1 as place, a as row, v as version from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1 where a.issue_key in (select key from issues where number <= 6)`)
	run(`insert into artifacts select (jsonb_populate_record(s.row, jsonb_build_object('id', g.id, 'issue_key', g.key, 'slug', 'doc-' || g.n, 'is_primary', false, 'ref_key', 'UP-' || g.n || '/doc'))).*
		from grown g join some_artifacts s on s.place = g.n % (select count(*) from some_artifacts) where g.n <= $1::int / 10`, bulk)
	run(`insert into artifact_versions select (jsonb_populate_record(s.version, jsonb_build_object('id', gen_random_uuid(), 'artifact_id', g.id))).*
		from grown g join some_artifacts s on s.place = g.n % (select count(*) from some_artifacts) where g.n <= $1::int / 10`, bulk)
	run(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, covers, project_key)
		select case when k < 2 then 'comment_block' else 'document_block' end, g.id || '#g' || k, repeat('text of a window ', 20), md5(g.n || '/' || k), md5(g.n || '/' || k), 'dev', now(), array['g' || k], 'UP' from grown g, generate_series(0, 3) k`)
	run(`set session_replication_role = origin`)
	for _, table := range []string{"issues", "comments", "artifacts", "artifact_versions", "embeddings"} {
		run(`vacuum analyze ` + table)
	}
	t.Logf("grown in %s", time.Since(begun).Round(time.Second))
}
