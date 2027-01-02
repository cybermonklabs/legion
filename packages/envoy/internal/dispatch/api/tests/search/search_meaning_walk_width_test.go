//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// TestASearchFindsTheNearestQuestionsThatANarrowWalkMisses holds a search that walks the graph of
// questions to the 100 that the exact read of every piece gives, in the same order, over all projects
// and in one.
//
// The two nearest questions lie apart from the 450 pieces that come next, four to a question. Every
// link from those pieces to the two runs over pieces that are farther from the query than all 450, so a
// walk that looks for no more copies than the 400 it takes fills up before it follows them, as the walk
// of the control does. The 100 questions, all that a search lists of a kind, also show that the 400
// pieces hold as many.
//
// Each piece but the two is turned in a direction of its own, so that no few of them link only among
// themselves. A piece that no link leads to is lost to a walk of any width, so a scan of the graph has to
// give every piece before the search is asked.
func TestASearchFindsTheNearestQuestionsThatANarrowWalkMisses(t *testing.T) {
	for _, old := range []bool{true, false} {
		t.Run(fmt.Sprintf("old data %t", old), func(t *testing.T) {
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
			random := rand.New(rand.NewPCG(1, 2))
			add := func(ask string, similarity, turn, spread float64) {
				across, length := math.Sqrt(1-similarity*similarity), 0.0
				ahead := across * math.Sqrt(1-spread*spread)
				vector := make([]float32, embed.Dimension)
				vector[0], vector[2], vector[3] = float32(similarity), float32(ahead*math.Cos(turn)), float32(ahead*math.Sin(turn))
				var direction [16]float64
				for axis := range direction {
					direction[axis] = random.NormFloat64()
					length += direction[axis] * direction[axis]
				}
				for axis, part := range direction {
					vector[4+axis] = float32(across * spread * part / math.Sqrt(length))
				}
				owners, vectors = append(owners, ask), append(vectors, embed.Literal(vector))
			}
			nearest, between, next := asks[:2], asks[2], asks[3:]
			sides := []float64{math.Pi / 2, -math.Pi / 2}
			spread := 0.5
			if old {
				spread = 0
			}
			for _, side := range sides {
				for step := 1; step <= steps; step++ {
					part := float64(step) / steps
					add(between, 0.34-0.04*part, side*part, spread)
				}
			}
			for at, side := range sides {
				add(nearest[at], 0.8+float64(at)/100, side, 0)
			}
			for n := range pieces {
				add(next[n/perQuestion], 0.5+float64(n)/2048, 0, spread)
			}
			if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
				t.Fatalf("make %s's partition of meaning_vectors: %v", project, err)
			}
			if !old {
				apitest.SeedExec(t, database, "no copy of the questions' own pieces, which all have one vector", `delete from meaning_vectors where kind = 'ask_part'`)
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
			var reached int
			if err := tx.QueryRow(t.Context(), `select count(*) from (select from meaning_vectors where project_key = $1 and kind = 'ask_part'
		order by embedding_prefix <=> $2::halfvec(1024) limit 1000) scanned`, project, embed.Literal(apitest.QueryVector()[:1024])).Scan(&reached); err != nil {
				t.Fatalf("scan the graph: %v", err)
			}
			var all int
			if err := tx.QueryRow(t.Context(), `select count(*) from meaning_vectors where project_key = $1 and kind = 'ask_part'`, project).Scan(&all); err != nil {
				t.Fatal(err)
			}
			plan, err := tx.Query(t.Context(), `explain select from meaning_vectors where project_key = $1 and kind = 'ask_part'
		order by embedding_prefix <=> $2::halfvec(1024) limit 1000`, project, embed.Literal(apitest.QueryVector()[:1024]))
			if err != nil {
				t.Fatal(err)
			}
			for plan.Next() {
				var line string
				if err := plan.Scan(&line); err != nil {
					t.Fatal(err)
				}
				t.Logf("PLAN old=%t %.110s", old, line)
			}
			t.Errorf("SCAN old=%t reaches %d of %d pieces", old, reached, all)
			if reached != len(owners) {
				t.Fatalf("the graph of %s's questions leads to %d of its %d pieces, want all of them before a search is asked", project, reached, len(owners))
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatalf("end the scan of the graph: %v", err)
			}
			holdsBoth := func(found []string) bool {
				return slices.Contains(found, nearest[0]) && slices.Contains(found, nearest[1])
			}

			walking, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: database, Embedder: embedder, ForceMeaningVectorWalk: true, Clock: clocktest.Held(),
			})
			narrow, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: database, Embedder: embedder, ForceMeaningVectorWalk: true, Clock: clocktest.Held(),
				MeaningWalkSettings: []core.MeaningSetting{{Name: "hnsw.ef_search", Value: "400", Restore: "400"}},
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
				if missed := list(narrow, scope); holdsBoth(missed) {
					t.Errorf("control: with %q a walk that looks for 400 copies finds both of the nearest questions", scope)
				}
			}
		})
	}
}
