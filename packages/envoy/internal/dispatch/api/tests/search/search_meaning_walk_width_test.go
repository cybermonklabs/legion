//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestASearchFindsTheNearestQuestionsThatANarrowWalkMisses holds a search that walks the graph of
// questions to the 100 that the exact read of every piece gives, in the same order, over all projects
// and in one.
//
// The two nearest questions lie apart from the 450 pieces that come next, four to a question. Every
// link from those pieces to the two runs over pieces that are farther from the query than all 450.
// A walk that looks for no more copies than the 400 it takes fills up before it follows them, and
// so does one that looks for 150. The two are written before the 450, and all into the project's own
// partition, so that the graph's build takes them in this order and links none of the 450 to them.
// A build draws its levels at random and can still leave the two without a link that leads to them,
// so the test builds the graph again until a scan of all its copies reaches both.
//
// The 100 questions, all that a search lists of a kind, also show that the 400 pieces hold as many.
func TestASearchFindsTheNearestQuestionsThatANarrowWalkMisses(t *testing.T) {
	t.Parallel()
	const project, query, pieces, perQuestion, steps = "HOME", "brontalwick", 450, 4, 150
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, project, "Buoy survey", "").Key
	const writers, perWriter = 4, 29
	asks := make([]string, writers*perWriter)
	var writes []func(n int)
	for writer := range writers {
		writes = append(writes, func(n int) {
			at := writer*perWriter + n - 1
			asks[at] = apitest.CreateSearchAsk(t, handler, issue, fmt.Sprintf("Which buoy is number %d?", at))
		})
	}
	writeWalkTwinKindsTogether(t, perWriter, writes...)
	apitest.ProcessAllPending(t, database, embedder)

	var owners, vectors []string
	add := func(ask string, similarity, turn float64) {
		across := math.Sqrt(1 - similarity*similarity)
		vector := make([]float32, embed.Dimension)
		vector[0], vector[2], vector[3] = float32(similarity), float32(across*math.Cos(turn)), float32(across*math.Sin(turn))
		owners, vectors = append(owners, ask), append(vectors, embed.Literal(vector))
	}
	nearest, between, next := asks[:2], asks[2], asks[3:]
	sides := []float64{math.Pi / 2, -math.Pi / 2}
	for _, side := range sides {
		for step := 1; step <= steps; step++ {
			part := float64(step) / steps
			add(between, 0.34-0.04*part, side*part)
		}
	}
	for at, side := range sides {
		add(nearest[at], 0.8+float64(at)/100, side)
	}
	for n := range pieces {
		add(next[n/perQuestion], 0.5+float64(n)/2048, 0)
	}
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make %s's partition of meaning_vectors: %v", project, err)
	}
	setTableTriggers(t, t.Context(), database, "embeddings", "disable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the questions' pieces", `insert into embeddings
		  (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'ask_part', 'ask/' || p.ask || '#w' || p.n, 'Piece ' || p.n, md5('w' || p.n), md5('w' || p.n), $1, p.vector::vector, now(),
		       (select covers from embeddings where kind = 'ask_part' and id like 'ask/' || p.ask || '#%' limit 1)
		  from unnest($2::text[], $3::text[]) with ordinality as p(ask, vector, n)`, embedder.Identity(), owners, vectors)
	setTableTriggers(t, t.Context(), database, "embeddings", "enable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the copies of the questions' pieces", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select $1, e.kind, e.id, p.ask, 'user', e.model, e.embedding::halfvec(1536)
		  from unnest($2::text[]) with ordinality as p(ask, n)
		  join embeddings e on e.kind = 'ask_part' and e.id = 'ask/' || p.ask || '#w' || p.n
		 order by p.n`, project, owners)
	buildWalkTwinGraphs(t, database, project)
	reached := func() bool {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the scan of the graph: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		for _, setting := range []string{"hnsw.ef_search = 1000", "enable_sort = off", "enable_seqscan = off", "enable_bitmapscan = off"} {
			if _, err := tx.Exec(t.Context(), "set local "+setting); err != nil {
				t.Fatalf("set %s for the scan of the graph: %v", setting, err)
			}
		}
		rows, err := tx.Query(t.Context(), `select owner_id from meaning_vectors where project_key = $1 and kind = 'ask_part'
			order by embedding_prefix <=> $2::halfvec(1024) limit 1000`, project, embed.Literal(apitest.QueryVector()[:1024]))
		if err != nil {
			t.Fatalf("scan the graph: %v", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the scan of the graph: %v", err)
		}
		return slices.Contains(found, nearest[0]) && slices.Contains(found, nearest[1])
	}
	builds := 1
	for ; !reached(); builds++ {
		if builds == 5 {
			t.Fatalf("none of %d builds of %s's graph of questions links to both of the nearest, so no walk can find them", builds, project)
		}
		apitest.SeedExec(t, database, "another build of the graph of questions", `do $$ begin
			execute format('reindex index public.%I', public.meaning_vectors_partition_name('`+project+`') || '`+store.MeaningGraphName("", "ask")+`');
		end $$`)
		markMeaningVectorGraphsResident(t, database)
	}
	t.Logf("build %d of the graph links to both of the nearest questions", builds)

	walking, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Embedder: embedder, ForceMeaningVectorWalk: true, Clock: clocktest.Held(),
	})
	exact, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Embedder: embedder, MeaningVectorExactWindows: 1 << 30, Clock: clocktest.Held(),
	})
	var walks, exactReads atomic.Int32
	served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
		switch kind := core.MeaningItemSeenKindForTest(&item); {
		case kind == searchkit.MeaningWalkItemForTest:
			walks.Add(1)
		case kind == searchkit.MeaningExactItemForTest && slices.Contains(core.MeaningItemSeenProjectsForTest(&item), project):
			exactReads.Add(1)
		}
		return nil
	}
	list := func(server http.Handler, scope string) (found []string) {
		t.Helper()
		for _, offset := range []string{"0", "50"} {
			target := "/api/v1/search/results?q=" + query + "&kind=ask&limit=50&offset=" + offset + scope
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
			request.Header.Set(searchkit.MeaningVectorArmsHeader, "on")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, apitest.WantStatus(t, "GET "+target, response, http.StatusOK))
			if answer.Degraded != "" {
				t.Fatalf("GET %s is marked %q, want no mark", target, answer.Degraded)
			}
			for _, result := range answer.Results {
				found = append(found, result.ID)
			}
		}
		return found
	}
	for _, scope := range []string{"", "&project=" + project} {
		want := list(exact, scope)
		if len(want) != 100 || !slices.Equal(want[:2], []string{nearest[1], nearest[0]}) {
			t.Fatalf("with %q the exact read lists the %d questions %v, want 100 with %s and %s first", scope, len(want), want, nearest[1], nearest[0])
		}
		walks.Store(0)
		exactReads.Store(0)
		got := list(walking, scope)
		if walked, read := walks.Load(), exactReads.Load(); walked != 2 || read != 0 {
			t.Errorf("with %q the two pages walked %d graphs and read %s exactly %d times, want the graph of questions for each and no exact read", scope, walked, project, read)
		}
		if !slices.Equal(got, want) {
			t.Errorf("with %q the walk lists %d questions, the two nearest among them: %t and %t; want the 100 of the exact read in their order\ngot  %v\nwant %v",
				scope, len(got), slices.Contains(got, nearest[1]), slices.Contains(got, nearest[0]), got, want)
		}
	}
}
