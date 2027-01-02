//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// threeSizes are the vectors of issues, ask parts and message parts of each project.
var threeSizes = [][3]int{{6000, 7000, 12500}, {4263, 6268, 12281}, {0, 0, 12273}, {2761, 3327, 7985}, {1450, 4282, 5288}, {2878, 457, 4116}, {1207, 1151, 1257}, {6772, 389, 1214},
	{340, 56, 388}, {23, 435, 181}, {53, 68, 100}, {113, 944, 87}, {43, 198, 42}, {78, 286, 37}, {25, 209, 27}, {47, 207, 19}, {26, 24, 19}, {9, 51, 15}, {14, 350, 14}, {12, 0, 11}, {23, 4, 7}, {5, 0, 7}, {22, 1, 5}, {6, 56, 1}}

func TestTheThreeKindsAtSize(t *testing.T) {
	tracer := &wholeTracer{}
	w := buildVectorArmWorld(t, "VMONE", testserver.TestServerOptions{Tracer: tracer, EmbedBudget: apitest.PastTheRun})
	started := time.Now()
	step := func(what, statement string, arguments ...any) {
		t.Helper()
		apitest.SeedExec(t, w.database, what, statement, arguments...)
		t.Logf("%s after %v", what, time.Since(started))
	}
	var issues, asks, messages []int
	for _, size := range threeSizes {
		issues, asks, messages = append(issues, size[0]), append(asks, size[1]), append(messages, size[2])
	}
	step("sizes", `create table zz_sizes as select 'VMORE' || chr((64 + n)::int) as key, i, a, m from unnest($1::int[], $2::int[], $3::int[]) with ordinality u(i, a, m, n)`, issues, asks, messages)
	step("projects", `insert into projects (key, name, default_assignee) select key, 'More', 'alice' from zz_sizes`)
	step("issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
		select key || '-' || n, key, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', 'U' from zz_sizes cross join lateral generate_series(1, greatest(i, 1)) n`)
	step("asks", `insert into asks (issue_key, author, question) select key || '-' || 1 + n % greatest(i, 1), '{"kind":"user","id":"alice"}', 'question ' || n from zz_sizes cross join lateral generate_series(1, (a + 1) / 2) n`)
	step("messages", `insert into messages (issue_key, author, body) select key || '-' || 1 + n % greatest(i, 1), '{"kind":"user","id":"alice"}', 'message ' || n from zz_sizes cross join lateral generate_series(1, (m + 1) / 2) n`)
	step("base vectors", `create table zz_base as select n, (select array_agg((random() - 0.5)::real + 0 * n order by i) from generate_series(1, 1536) i)::vector(1536) as v from generate_series(0, 2999) n`)
	step("base key", `alter table zz_base add primary key (n)`)
	if err := w.database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	var filling sync.WaitGroup
	slots := make(chan struct{}, 11)
	failed := make(chan error, 12*len(threeSizes))
	for part := range 12 * len(threeSizes) {
		n, kind, half := part/12, []string{"issue", "ask_part", "message_block"}[part%3], part/3%4
		filling.Add(1)
		go func() {
			defer filling.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			_, err := w.database.Pool.Exec(context.Background(), `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select o.kind, o.id, 'window', 'h', 'h', (subvector(a.v, 1, 768)::vector || subvector(b.v, 769, 768)::vector)::vector(1536), $1, now(), '{}', o.project_key
		  from (select 'issue' as kind, i.key as id, i.project_key, i.number::bigint + $3 as n from issues i join zz_sizes z on z.key = i.project_key and z.i > 0 where i.project_key = $2
		        union all select 'ask_part', 'ask/' || k.id || '#w' || g, i.project_key, row_number() over (order by k.id) * 2 + g + $3 from asks k join issues i on i.key = k.issue_key cross join generate_series(1, 2) g where i.project_key = $2 and k.question like 'question %'
		        union all select 'message_block', 'message/' || m.id || '#w' || g, i.project_key, row_number() over (order by m.id) * 2 + g + $3 from messages m join issues i on i.key = m.issue_key cross join generate_series(1, 2) g where i.project_key = $2 and m.body like 'message %') o
		  join zz_base a on a.n = (o.n * 7 + length(o.kind)) % 3000 join zz_base b on b.n = (o.n * 11 + o.n / 3000) % 3000
		 where o.kind = $4 and o.n % 4 = $5`, w.embedder.Identity(), "VMORE"+string(rune('A'+n)), int64(n)*31337, kind, half)
			if err != nil {
				failed <- err
			}
		}()
	}
	filling.Wait()
	select {
	case err := <-failed:
		t.Fatalf("fill the texts: %v", err)
	default:
	}
	t.Logf("texts after %v", time.Since(started))
	step("graphs", `analyze`)
	if _, err := w.database.BuildMeaningVectorIndexes(t.Context(), store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	step("statistics", `vacuum analyze`)
	searchkit.NewMeaningVectorResidency().Prewarm(t.Context(), w.database, 5*time.Minute)
	t.Logf("warm after %v", time.Since(started))
	source := rand.New(rand.NewPCG(7302, 7284))
	var vectors [][]float32
	for range 46 {
		vector := make([]float32, 1536)
		for index := range vector {
			vector[index] = float32(source.NormFloat64())
		}
		vectors = append(vectors, vector)
	}
	wholeSearches(t, w, tracer, vectors)
	if err := searchkit.ThreeKinds(t.Context(), w.database.Pool.Config().ConnString(), vectors, t.Logf); err != nil {
		t.Fatal(err)
	}
}

type wholeTracer struct {
	mu   sync.Mutex
	took time.Duration
}

type wholeKey struct{}

func (w *wholeTracer) add(d time.Duration) {
	w.mu.Lock()
	w.took += d
	w.mu.Unlock()
}

func (w *wholeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, wholeKey{}, time.Now())
}
func (w *wholeTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.add(time.Since(ctx.Value(wholeKey{}).(time.Time)))
}
func (w *wholeTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, wholeKey{}, time.Now())
}
func (w *wholeTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (w *wholeTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	w.add(time.Since(ctx.Value(wholeKey{}).(time.Time)))
}

func wholeSearches(t *testing.T, w *vectorArmWorld, tracer *wholeTracer, vectors [][]float32) {
	t.Helper()
	testserver.EndSearchStatementsAt(t, w.served, time.Minute)
	embedding := strings.NewReplacer("coalesce(v.item_vector, v.embedding)", "v.embedding", "coalesce(m.item_vector, m.embedding)", "m.embedding")
	before := func(sql string) string {
		return embedding.Replace(strings.ReplaceAll(sql, ", coalesce(v.item_vector, v.embedding) <=> $9::vector::halfvec(1536) as meaning_exact", ""))
	}
	forms := []string{"off", "before", "after"}
	took := map[string][]float64{}
	for _, project := range []string{"", "VMOREA"} {
		scope := "one"
		if project == "" {
			scope = "all"
		}
		for n, vector := range vectors {
			query := fmt.Sprintf("tidewrack %d", n)
			if n%2 == 1 {
				query = fmt.Sprintf("question %d", n*131)
			}
			w.embedder.Vectors[query] = vector
			for turn := range forms {
				form := forms[(n+turn)%len(forms)]
				w.served.Hooks.MeaningTestsFirst, w.served.Hooks.MeaningItemRewrite = form == "before", nil
				if form == "before" {
					w.served.Hooks.MeaningItemRewrite = before
				}
				for _, inline := range []bool{false, true} {
					w.served.Hooks.MeaningArmsInline = inline
					values := url.Values{"q": {query}, "limit": {"20"}}
					if project != "" {
						values.Set("project", project)
					}
					request := apitest.SearchAs("/api/v2/search-results?"+values.Encode(), "alice", "measure")
					if form != "off" {
						request.Header.Set(searchkit.MeaningVectorArmsHeader, "on")
					}
					tracer.mu.Lock()
					tracer.took = 0
					tracer.mu.Unlock()
					started := time.Now()
					response := apitest.ServeSearch(w.handler, request)
					elapsed := time.Since(started)
					tracer.mu.Lock()
					work := tracer.took
					tracer.mu.Unlock()
					if response.Code != http.StatusOK {
						t.Fatalf("%s: %d %s", form, response.Code, response.Body.String())
					}
					api.ServerDetachedForTest(w.served).Wait()
					if n < 6 {
						continue
					}
					if inline {
						took[scope+" "+form+" work"] = append(took[scope+" "+form+" work"], float64(work.Microseconds())/1000)
					} else {
						took[scope+" "+form+" elapsed"] = append(took[scope+" "+form+" elapsed"], float64(elapsed.Microseconds())/1000)
					}
				}
			}
		}
	}
	w.served.Hooks.MeaningTestsFirst, w.served.Hooks.MeaningItemRewrite, w.served.Hooks.MeaningArmsInline = false, nil, false
	for name, values := range took {
		sum := 0.0
		for _, value := range values {
			sum += value
		}
		sorted := slices.Sorted(slices.Values(values))
		t.Logf("WHOLE %s: mean %.1f, median %.1f, p95 %.1f ms of %d", name, sum/float64(len(values)), sorted[len(sorted)/2], sorted[len(sorted)*95/100], len(values))
	}
}
