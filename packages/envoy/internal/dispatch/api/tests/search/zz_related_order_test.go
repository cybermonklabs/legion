//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZRelatedOrder(t *testing.T) {
	ctx := context.Background()
	trace := &zzTrace{}
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace, Clock: clock.Real()})
	zzSeed(t, ctx, database)
	apitest.SeedExec(t, database, "comments on documents", `insert into comments (artifact_id, author, body, created_at, edited_at)
		select a.id, jsonb_build_object('kind','user','id','alice'), 'On the sheet ' || case when n % 2 = 0 and split_part(a.slug, '-', 2)::int % 50 = 0 then ' zymurgy ' else ' harbour ' end || 'remark ' || a.slug, now() - (row_number() over (order by a.slug)) * interval '35 seconds', case when n % 3 = 0 then now() end
		  from artifacts a cross join generate_series(1, 2) n where a.project_key = 'BIG' and a.slug like 'sheet-%' and split_part(a.slug, '-', 2)::int % 5 = 0`)
	apitest.SeedExec(t, database, "asks on documents", `insert into asks (artifact_id, author, question, created_at, edited_at)
		select a.id, jsonb_build_object('kind','user','id','alice'), 'Should the sheet ' || ' harbour ' || a.slug || ' stand?', now() - (row_number() over (order by a.slug)) * interval '45 seconds', case when split_part(a.slug, '-', 2)::int % 3 = 0 then now() end
		  from artifacts a where a.project_key = 'BIG' and a.slug like 'sheet-%' and split_part(a.slug, '-', 2)::int % 7 = 0`)
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze")
	var document string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where slug = 'sheet-35'`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	all := apitest.EveryProjectViewer
	some := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"BIG"}}
	few := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"SIDE1"}}
	type half struct {
		name  string
		match func(context.Context, core.Queryer, string, model.Viewer, searchkit.RelatedTerms, []string) (searchkit.RelatedMatches, error)
	}
	halves := []half{
		{"old", func(ctx context.Context, q core.Queryer, project string, viewer model.Viewer, picked searchkit.RelatedTerms, _ []string) (searchkit.RelatedMatches, error) {
			return searchkit.ZZOldMatchKeywords(ctx, q, project, viewer, picked)
		}},
		{"new", searchkit.RelatedMatchKeywordsForTest},
	}
	run := func(held *store.Store, h half, project, text string, viewer model.Viewer, excluded []string) (page []string, matched int, match, whole time.Duration) {
		t.Helper()
		mine := deps
		mine.Store, mine.Requests = held, held
		served := testserver.DirectServer(mine)
		seen := store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), store.Viewer{Person: "alice", Sees: viewer.Sees})
		if viewer.Sees == nil {
			seen = store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), store.Viewer{Person: "alice", Sees: []string{"BIG"}})
		}
		tx, err := held.Pool.Snapshot(seen)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		with, viewer, err := core.SnapshotViewerOf(seen, tx)
		if err != nil {
			t.Fatal(err)
		}
		picked, err := api.ServerPickRelatedTermsForTest(served, with, tx, project, text, text, searchkit.RelatedExclusion{}, viewer, searchkit.DropUnheldTermsForTest)
		if err != nil {
			t.Fatal(err)
		}
		if len(picked.Terms) == 0 {
			return nil, 0, 0, 0
		}
		start := time.Now()
		matches, err := h.match(with, tx, project, viewer, picked, excluded)
		if err != nil {
			t.Fatalf("%s match: %v", h.name, err)
		}
		match = time.Since(start)
		response, err := api.ServerRelatedSearchForTest(served, with, tx, searchkit.RelatedKeywordStatementForTest, project, viewer, picked, matches, excluded, false, nil)
		if err != nil {
			t.Fatalf("%s page: %v", h.name, err)
		}
		whole = time.Since(start)
		for _, result := range response.Results {
			page = append(page, fmt.Sprintf("%s:%s:%v:%s", result.Kind, result.ID, core.DerefForTest(result.BlockID), result.Snippet))
		}
		return page, len(*searchkit.RelatedMatchesIdsForTest(&matches)), match, whole
	}
	mid := func(list []time.Duration) string {
		slices.Sort(list)
		return fmt.Sprintf("%.1f (%.1f to %.1f)", float64(list[len(list)/2].Microseconds())/1000, float64(list[0].Microseconds())/1000, float64(list[len(list)-1].Microseconds())/1000)
	}
	words := []string{"zymurgy", "ledgerbook", "harbour", "sextant", "astrolabe", "sheet", "remark"}
	compare := func(held *store.Store, name string, rounds int) {
		t.Helper()
		random, same, filled := rand.New(rand.NewPCG(7, 11)), 0, 0
		for round := range rounds {
			count := 1 + random.IntN(4)
			var chosen []string
			for range count {
				chosen = append(chosen, words[random.IntN(len(words))])
			}
			for range random.IntN(4) {
				chosen = append(chosen, fmt.Sprintf("lorem%d", random.IntN(4096)))
			}
			viewer := []model.Viewer{all, some}[round%2]
			excluded := [][]string{nil, {"issue:BIG-13", "issue:BIG-25", "issue:BIG-1"}, {"document:" + document}}[round%3]
			text := strings.Join(chosen, " ")
			old, _, _, _ := run(held, halves[0], "BIG", text, viewer, excluded)
			now, _, _, _ := run(held, halves[1], "BIG", text, viewer, excluded)
			if !slices.Equal(old, now) {
				t.Errorf("DIFFERENT %s %q excluded %v\nold %v\nnew %v", name, text, excluded, old, now)
				continue
			}
			same++
			if len(old) > 0 {
				filled++
			}
		}
		t.Logf("RESULT %s | %d of %d pages equal, %d of them with items", name, same, rounds, filled)
	}
	timed := func(held *store.Store, name, project, text string, viewer model.Viewer) {
		t.Helper()
		match, whole := [2][]time.Duration{}, [2][]time.Duration{}
		var rows [2]int
		for round := range 14 {
			for step := range halves {
				at := (step + round) % 2
				_, n, m, w := run(held, halves[at], project, text, viewer, nil)
				rows[at] = n
				if round >= 2 {
					match[at], whole[at] = append(match[at], m), append(whole[at], w)
				}
			}
		}
		if len(match[0]) == 0 {
			return
		}
		t.Logf("RESULT %s | %s | old: %d rows, match %s, match and page %s | new: %d rows, match %s, match and page %s", name, text, rows[0], mid(match[0]), mid(whole[0]), rows[1], mid(match[1]), mid(whole[1]))
	}
	texts := []string{"zymurgy", "zymurgy sextant astrolabe", "ledgerbook sextant", "harbour ledgerbook", "sextant astrolabe"}
	stores := []struct {
		name string
		of   *store.Store
	}{{"owner", database}, {"requests, no policies", storetest.RequestAsReleased(t, database)}, {"requests, policies", nil}}
	for index := range stores {
		if stores[index].of == nil {
			stores[index].of = storetest.Request(t, database)
		}
		held, name := stores[index].of, stores[index].name
		compare(held, name, 120)
		for _, text := range texts {
			timed(held, name+", reads all", "BIG", text, all)
			timed(held, name+", reads BIG", "BIG", text, some)
		}
		timed(held, name+", reads SIDE1", "SIDE1", "zymurgy harbour", few)
	}
	apitest.SeedExec(t, database, "delete each matched comment but one, behind the index", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}', body = '' where body like '%zymurgy%' and id <> (select id from comments where body like '%zymurgy%' order by created_at limit 1)`)
	apitest.SeedExec(t, database, "analyze", "analyze comments")
	for index := range stores {
		timed(stores[index].of, stores[index].name+", comments hidden", "BIG", "zymurgy", all)
		compare(stores[index].of, stores[index].name+", comments hidden", 30)
	}
	plans := &zzTrace{on: true}
	_ = plans
	trace.take()
	trace.mu.Lock()
	trace.on = true
	trace.mu.Unlock()
	for index := range stores {
		run(stores[index].of, halves[1], "BIG", "zymurgy", all, nil)
		for _, sent := range trace.take() {
			if sent.sql == searchkit.RelatedKeywordMatchesQueryForTest {
				seen := store.WithViewer(core.WithHeldViewerForTest(ctx, all), store.Viewer{Person: "alice", Sees: []string{"BIG"}})
				zzPlan(t, seen, stores[index].of.Pool, "new "+stores[index].name, sent)
			}
		}
	}
}
