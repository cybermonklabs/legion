//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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
)

// TestASearchFindsTheNearestQuestionsThatANarrowWalkMisses holds a search that walks the graph of
// questions to the 100 that the exact read of every piece gives, in the same order, over all projects
// and in one.
//
// The two nearest questions lie apart from the 450 pieces that come next, four to a question. Every
// link from those pieces to the two runs over pieces that are farther from the query than all 450.
// A walk that looks for no more copies than the 400 it takes fills up before it follows them, and
// so does one that looks for 150. The two are written before the 450, so that the graph's build
// links none of the 450 to them. The 100 questions, all that a search lists of a kind, also show that
// the 400 pieces hold as many.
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

	trace := &widthTrace{}
	walking, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Embedder: embedder, ForceMeaningVectorWalk: true, Clock: clocktest.Held(), Tracer: trace,
	})
	exact, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Embedder: embedder, MeaningVectorExactWindows: 1 << 30, Clock: clocktest.Held(),
	})
	var walks atomic.Int32
	served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
		if core.MeaningItemSeenKindForTest(&item) == searchkit.MeaningWalkItemForTest {
			walks.Add(1)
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
	state := func(what string) {
		var copies, mine, sources, queued int
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from meaning_vectors where kind = 'ask_part'),
			(select count(*) from meaning_vectors where kind = 'ask_part' and owner_id = any($1::text[]) and id like '%#w%'),
			(select count(*) from embeddings where kind = 'ask_part' and id like '%#w%'), (select count(*) from embedding_queue)`, nearest).Scan(&copies, &mine, &sources, &queued); err != nil {
			t.Fatal(err)
		}
		t.Logf("DIAG %s: copies=%d of_the_two=%d sources=%d queued=%d", what, copies, mine, sources, queued)
	}
	direct := func(what string) {
		for _, width := range []string{"1000", "400", "150"} {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, setting := range []string{"hnsw.iterative_scan = off", "enable_sort = off", "enable_seqscan = off", "enable_bitmapscan = off", "hnsw.ef_search = " + width} {
				if _, err := tx.Exec(t.Context(), "set local "+setting); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := tx.Query(t.Context(), `select owner_id from meaning_vectors where project_key = $1 and kind = 'ask_part'
				order by embedding_prefix <=> $2::halfvec(1024) limit 2000`, project, embed.Literal(apitest.QueryVector()[:1024]))
			if err != nil {
				t.Fatal(err)
			}
			owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("DIAG %s: a direct scan %s wide reaches %d, of the two %t %t", what, width, len(owners), slices.Contains(owners, nearest[1]), slices.Contains(owners, nearest[0]))
			_ = tx.Rollback(t.Context())
		}
	}
	state("before")
	direct("before")
	missed := 0
	for round := range 5 {
		for _, scope := range []string{"", "&project=" + project} {
			want := list(exact, scope)
			trace.take()
			got := list(walking, scope)
			settings := trace.take()
			if slices.Equal(got, want) {
				t.Logf("DIAG round %d %q: same; %s", round, scope, strings.Join(settings, " | "))
				continue
			}
			missed++
			t.Logf("DIAG round %d %q: MISS, want has the two %t %t, got %t %t, got[2:] shifted %t; %s", round, scope, slices.Contains(want, nearest[1]), slices.Contains(want, nearest[0]),
				slices.Contains(got, nearest[1]), slices.Contains(got, nearest[0]), len(got) > 50 && slices.Equal(got[:48], want[2:50]), strings.Join(settings, " | "))
			state("after the miss")
			direct("after the miss")
		}
	}
	t.Errorf("DIAG summary: %d of 10 searches missed", missed)
}

type widthTrace struct {
	mu    sync.Mutex
	lines []string
}

func (w *widthTrace) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := w.lines
	w.lines = nil
	return lines
}

func (w *widthTrace) note(conn *pgx.Conn, sql string, args []any) {
	line := sql
	switch {
	case strings.Contains(sql, "/* meaning walk"):
		line = "WALK"
	case strings.Contains(sql, "ef_search"):
	case len(args) > 0 && args[0] == "hnsw.ef_search":
		line = fmt.Sprint(args...)
	default:
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, fmt.Sprintf("%d %.90s", conn.PgConn().PID(), line))
}

func (w *widthTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.note(conn, data.SQL, data.Args)
	return ctx
}
func (w *widthTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (w *widthTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		w.note(conn, queued.SQL, queued.Arguments)
	}
	return ctx
}
func (w *widthTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (w *widthTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}
