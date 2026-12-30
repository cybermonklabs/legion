//go:build testhooks

package documents_test

import (
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue/embedqueuetest"
	searchmodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func TestARestoredDumpServesTheSameReads(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			ctx := t.Context()
			source := storetest.Open(t)
			tools := requireR3RestoreTools(t, source)
			if schema == "contract" {
				if _, err := source.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
					t.Fatal(err)
				}
			}
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				apitest.IssueEmbeddingText("First title", "One body."):  apitest.AngledVector(0.97, 2),
				apitest.IssueEmbeddingText("Second title", "Two body."): apitest.AngledVector(0.77, 3),
				"querysuffix": apitest.QueryVector(),
			}}
			writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: source, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
			first := apitest.CreateInteractionIssue(t, writer, "DFST", "First title", "One body.")
			second := apitest.CreateInteractionIssue(t, writer, "DSND", "Second title", "Two body.")
			apitest.ProcessAllPending(t, source, embedder)
			pending := apitest.CreateInteractionIssue(t, writer, "DUMP", "Pending title", "Still waiting.")
			embedqueuetest.ApplySearchUpkeep(t, source)
			if _, err := source.Pool.Exec(ctx, `create function public.now() returns timestamptz
				language sql stable as $$select timestamptz '2100-01-01 00:00:00Z'$$`); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(testtmp.Dir(t, "dispatch.dump"), "dispatch.dump")
			r3RunTool(t, tools.dump, source.Pool.Config().ConnString(), "--format=custom", "--no-owner", "--no-comments",
				"--no-privileges", "--file="+archive)
			dsn := storetest.Empty(t)
			r3RunTool(t, tools.restore, dsn, "--no-owner", "--no-privileges", "--exit-on-error", archive)
			restored, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, restored.Pool.Close)
			read := func(db *store.Store) ([]string, []searchmodel.SearchCoverage, []string) {
				t.Helper()
				reader := &store.Store{Pool: storetest.Traced(t, db.Pool, nil, map[string]string{
					"search_path": "public, pg_catalog", "enable_indexscan": "off", "enable_bitmapscan": "off",
				})}
				var now time.Time
				if err := reader.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil || now.Year() != 2100 {
					t.Fatalf("coverage clock = %v: %v", now, err)
				}
				handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: reader, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
				result := apitest.SearchResponse(t, handler, "q=querysuffix")
				var ranked []string
				for _, hit := range result.Results {
					ranked = append(ranked, hit.ID)
				}
				if result.Degraded != "" {
					t.Fatalf("restored search degraded: %q", result.Degraded)
				}
				var coverage []searchmodel.SearchCoverage
				for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
					response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
					}
					coverage = append(coverage, apitest.DecodeBody[searchmodel.SearchCoverage](t, response))
				}
				var waiting []string
				if err := db.Pool.QueryRow(ctx, `select array_agg(kind||'/'||id order by kind,id) from embedding_queue`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return ranked, coverage, waiting
			}
			wantRank, wantCoverage, wantQueue := read(source)
			gotRank, gotCoverage, gotQueue := read(restored)
			if !slices.Equal(wantRank, []string{first.Key, second.Key}) || !slices.Equal(gotRank, wantRank) {
				t.Fatalf("ranked ids before dump %v, after restore %v; want [%s %s] in both", wantRank, gotRank, first.Key, second.Key)
			}
			if !reflect.DeepEqual(gotCoverage, wantCoverage) || wantCoverage[0].Kinds.Issue.OldestLackingSeconds == nil {
				t.Fatalf("restored coverage differs: before %+v, after %+v", wantCoverage, gotCoverage)
			}
			if !slices.Equal(wantQueue, []string{"issue/" + pending.Key}) || !slices.Equal(gotQueue, wantQueue) {
				t.Fatalf("waiting before dump %v, after restore %v, want only %s in both", wantQueue, gotQueue, pending.Key)
			}
			deps, release := embedqueuetest.HeldSearchQueue(t, embedqueue.Deps{Store: restored, Embedder: embedder})
			defer release()
			if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != 1 || failed != 0 || blocked {
				t.Fatalf("the restored queue stored %d, failed %d, blocked %t: %v", n, failed, blocked, err)
			}
			var settled bool
			if err := restored.Pool.QueryRow(ctx, `select not exists(select from embedding_queue)
				and exists(select from embeddings where kind='issue' and id=$1 and embedding is not null)`,
				pending.Key).Scan(&settled); err != nil || !settled {
				t.Fatalf("restored pending item did not settle: %t, %v", settled, err)
			}
		})
	}
}

func TestARestoreWhoseMarksAreAboveItsTransactionCounterAppliesThem(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			ctx := t.Context()
			source := storetest.Open(t)
			tools := requireR3RestoreTools(t, source)
			if schema == "contract" {
				if _, err := source.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
					t.Fatal(err)
				}
			}
			renamed := apitest.IssueEmbeddingText("Renamed title", "One body.")
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{renamed: apitest.AngledVector(0.77, 3)}}
			writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: source, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
			issue := apitest.CreateInteractionIssue(t, writer, "RCTR", "First title", "One body.")
			apitest.ProcessAllPending(t, source, embedder)
			if _, err := source.Pool.Exec(ctx, `update issues set title = 'Renamed title' where key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			apitest.CreateInteractionIssue(t, writer, "RCTS", "Second title", "Two body.")
			if _, err := source.Pool.Exec(ctx, `select embedding_windows_enqueue('document_block', 'restored',
				'[{"suffix":"1","text":"A waiting window","covers":["b1"]}]')`); err != nil {
				t.Fatal(err)
			}

			archive := filepath.Join(testtmp.Dir(t, "dispatch.dump"), "dispatch.dump")
			r3RunTool(t, tools.dump, source.Pool.Config().ConnString(), "--format=custom", "--no-owner", "--no-comments",
				"--no-privileges", "--file="+archive)
			dsn := storetest.Empty(t)
			r3RunTool(t, tools.restore, dsn, "--no-owner", "--no-privileges", "--exit-on-error", archive)
			restored, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, restored.Pool.Close)
			var sources []string
			if err := restored.Pool.QueryRow(ctx, `with raised as (
					update search_upkeep_marks set xid = (pg_current_xact_id()::text::numeric + 1000000 + id)::text::xid8
					where source = any($1) returning source)
				select coalesce(array_agg(distinct source order by source), '{}') from raised`, upkeep.OwnSources).Scan(&sources); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"count", "issue_text", "window"} {
				if !slices.Contains(sources, want) {
					t.Fatalf("the restored database waits with marks of %v, want %q among them", sources, want)
				}
			}

			apitest.ProcessAllPending(t, restored, embedder)
			var stored bool
			if err := restored.Pool.QueryRow(ctx, `select coalesce((select embedded_hash = content_hash
					and content_hash = encode(sha256(convert_to($2, 'UTF8')), 'hex')
				from embeddings where kind = 'issue' and id = $1 and embedding is not null), false)`,
				issue.Key, renamed).Scan(&stored); err != nil || !stored {
				t.Fatalf("the restored database stored the renamed issue's vector: %t, %v", stored, err)
			}
		})
	}
}
