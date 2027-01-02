//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var tenBuffers = regexp.MustCompile(`shared hit=(\d+)(?: read=(\d+))?`)

// TestWalksAtTenTimesTheData times the walk of one project's questions alone, at the size of the
// largest project and at ten times it, with each width of the search.
func TestWalksAtTenTimesTheData(t *testing.T) {
	w := newVectorArmWorld(t, "VTEN")
	ctx := context.Background()
	started := time.Now()
	run := func(what, statement string, arguments ...any) {
		t.Helper()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s after %v", what, time.Since(started))
	}
	sizes := map[string]int{"VTENA": 7000, "VTENB": 25600, "VTENC": 256000}
	run("base vectors", `create table zz_base as select n, (select array_agg((random() - 0.5)::real + 0 * n order by i) from generate_series(1, 1536) i)::vector(1536) as v from generate_series(0, 2999) n`)
	run("base key", `alter table zz_base add primary key (n)`)
	for _, project := range []string{"VTENA", "VTENB", "VTENC"} {
		run("project "+project, `insert into projects (key, name, default_assignee) values ($1, 'More', 'alice')`, project)
	}
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"VTENA", "VTENB", "VTENC"} {
		for from := 0; from < sizes[project]; from += 16000 {
			run(fmt.Sprintf("copies of %s from %d", project, from), `insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
				select $1, 'ask_part', $1 || g, $1 || g, $2, (subvector(a.v, 1, 400)::vector || subvector(b.v, 401, 400)::vector || subvector(c.v, 801, 736)::vector)::halfvec(1536)
				  from generate_series($3::bigint, $4::bigint) g join zz_base a on a.n = g * 7 % 3000 join zz_base b on b.n = (g * 11 + g / 3000) % 3000 join zz_base c on c.n = (g * 13 + g / 50) % 3000`,
				project, w.embedder.Identity(), from, min(from+16000, sizes[project])-1)
		}
	}
	run("statistics", `analyze meaning_vectors`)
	if _, err := w.database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("graphs after %v", time.Since(started))
	arm := itemKindArms(t)[1]
	source := rand.New(rand.NewPCG(7302, 10))
	for _, project := range []string{"VTENA", "VTENB", "VTENC"} {
		for _, width := range []int{400, 1000} {
			var took, pages []float64
			rows := ""
			for turn := range 45 {
				vector := make([]float32, 1536)
				for index := range vector {
					vector[index] = float32(source.NormFloat64())
				}
				parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
				q := searchkit.ServerNewMeaningQueueForTest(w.served.Server, parameters, []*searchkit.MeaningVectorArmKindForTest{arm}, nil, time.Now().Add(time.Hour), w.embedder.Identity())
				searchkit.MeaningQueueSetVectorForTest(q, ctx, vector)
				item := searchkit.NewMeaningItemForTest(searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: project, Untested: true})
				statement := searchkit.MeaningQueueStatementForTest(q, item)
				tx, err := w.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				settings := append(searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, time.Minute), fmt.Sprintf("set local hnsw.ef_search = %d", width), "set local enable_sort = off")
				if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
					t.Fatal(err)
				}
				plan, err := tx.Query(ctx, "explain (analyze, buffers, timing off) "+searchkit.MeaningItemStatementSqlForTest(&statement), searchkit.MeaningQueueItemArgumentsForTest(q, statement, item)...)
				if err != nil {
					t.Fatal(err)
				}
				seen := false
				for plan.Next() {
					var line string
					if err := plan.Scan(&line); err != nil {
						t.Fatal(err)
					}
					if found := tenBuffers.FindStringSubmatch(line); found != nil && !seen && turn >= 15 {
						var hit, read float64
						fmt.Sscanf(found[1], "%f", &hit)
						fmt.Sscanf(found[2], "%f", &read)
						pages, seen = append(pages, hit+read), true
					}
					if strings.Contains(line, "Index Scan") && strings.Contains(line, "meaning_vectors") {
						rows = strings.TrimSpace(line)
					}
					if rest, ok := strings.CutPrefix(line, "Execution Time: "); ok && turn >= 15 {
						var ms float64
						fmt.Sscanf(rest, "%f ms", &ms)
						took = append(took, ms)
					}
				}
				if err := plan.Err(); err != nil {
					t.Fatal(err)
				}
				_ = tx.Rollback(ctx)
			}
			slices.Sort(took)
			slices.Sort(pages)
			t.Logf("TEN %s, %d pieces, ef_search %d: median %.1f ms, p95 %.1f ms, pages %.0f; %s", project, sizes[project], width, took[len(took)/2], took[len(took)*95/100], pages[len(pages)/2], rows[:min(len(rows), 180)])
		}
	}
	_ = core.MeaningVectorArmsAll
}
