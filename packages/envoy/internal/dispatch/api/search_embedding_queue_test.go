package api

import (
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	searchmodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		for _, edit := range []string{"title", "spec"} {
			t.Run(schema+"/"+edit, func(t *testing.T) {
				const oldTitle, oldSpec = "Initial title", "Initial body."
				const middleTitle, middleSpec = "Intermediate title", "Intermediate body."
				const finalTitle, finalSpec = "Final title", "Final body."
				var middle, final string
				if edit == "title" {
					middle, final = issueEmbeddingText(middleTitle, oldSpec), issueEmbeddingText(finalTitle, oldSpec)
				} else {
					middle, final = issueEmbeddingText(oldTitle, middleSpec), issueEmbeddingText(oldTitle, finalSpec)
				}
				basis := func(axis int) []float32 {
					v := make([]float32, embed.Dimension)
					v[axis] = 1
					return v
				}
				queries := []string{"qxoriginal", "qxoutstanding", "qxfinal"}
				model := &fakeEmbedder{vectors: map[string][]float32{
					issueEmbeddingText(oldTitle, oldSpec): basis(0), middle: basis(2), final: basis(3),
					queries[0]: basis(0), queries[1]: basis(2), queries[2]: basis(3),
				}, documentsHeld: make(chan struct{}, 1), releaseDocuments: make(chan struct{})}
				handler, db, _ := newTestServer(t, testServerOptions{embedder: model})
				if schema == "contract" {
					if _, err := db.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
						t.Fatal(err)
					}
				}
				issue := createInteractionIssue(t, handler, "EDIT", oldTitle, oldSpec)
				processAllPending(t, db, model)
				requireOnly := func(stage string, expected int) {
					t.Helper()
					for i, query := range queries {
						answer := searchResponse(t, handler, "q="+query)
						matched := slices.ContainsFunc(answer.Results, func(r searchmodel.SearchResult) bool { return r.ID == issue.Key })
						if answer.Degraded != "" || matched != (i == expected) {
							t.Fatalf("%s: query %q found issue=%t, degraded=%q; want issue=%t", stage, query, matched, answer.Degraded, i == expected)
						}
					}
				}
				change := func(title, from, to string, version int) {
					t.Helper()
					if edit == "spec" {
						editToVersion(t, handler, issue.PrimaryArtifactID, version, map[string]any{"op": "replace", "find": from, "with": to})
						return
					}
					if result := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": title}, "alice"); result.Code != http.StatusOK {
						t.Fatalf("edit title: %d %s", result.Code, result.Body.String())
					}
				}
				requireOnly("before the edit", 0)
				change(middleTitle, oldSpec, middleSpec, 2)
				applySearchUpkeep(t, db)
				deps, release := heldSearchQueue(t, db, model)
				defer release()
				model.holdDocuments.Store(true)
				type result struct {
					stored int
					err    error
				}
				finished := make(chan result, 1)
				go func() {
					n, _, _, _, err := embedqueue.ProcessBatch(t.Context(), deps)
					finished <- result{n, err}
				}()
				testwait.Receive(t, "the intermediate text's model call", model.documentsHeld)
				change(finalTitle, middleSpec, finalSpec, 3)
				requireOnly("after the edit, before its enqueue", 0)
				close(model.releaseDocuments)
				if got := testwait.Receive(t, "the older text's result to return", finished); got != (result{}) {
					t.Fatalf("the older result returned %+v, want no store", got)
				}
				requireOnly("after the older result returned", 0)
				release()
				processAllPending(t, db, model)
				requireOnly("after the new vector was stored", 2)
			})
		}
	}
}

func TestARestoredDumpServesTheSameReads(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("the restore test needs %s from PostgreSQL 18 or later on PATH: %v", name, err)
		}
	}
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			ctx := t.Context()
			source := storetest.Open(t)
			if schema == "contract" {
				if _, err := source.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
					t.Fatal(err)
				}
			}
			embedder := &fakeEmbedder{vectors: map[string][]float32{
				issueEmbeddingText("First title", "One body."):  angledVector(0.97, 2),
				issueEmbeddingText("Second title", "Two body."): angledVector(0.77, 3),
				"querysuffix": queryVector(),
			}}
			writer, _, _ := newTestServer(t, testServerOptions{store: source, embedder: embedder, documentClock: clocktest.Held()})
			first := createInteractionIssue(t, writer, "DFST", "First title", "One body.")
			second := createInteractionIssue(t, writer, "DSND", "Second title", "Two body.")
			processAllPending(t, source, embedder)
			pending := createInteractionIssue(t, writer, "DUMP", "Pending title", "Still waiting.")
			applySearchUpkeep(t, source)
			// Bind both coverage snapshots to the same clock. The test-only function
			// is part of the dump, but only the read pools search public before pg_catalog.
			if _, err := source.Pool.Exec(ctx, `create function public.now() returns timestamptz
				language sql stable as $$select timestamptz '2100-01-01 00:00:00Z'$$`); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(testtmp.Dir(t, "dispatch.dump"), "dispatch.dump")
			if output, err := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--no-comments",
				"--no-privileges", "--file="+archive, "--dbname="+source.Pool.Config().ConnString()).CombinedOutput(); err != nil {
				t.Fatalf("pg_dump: %v\n%s", err, output)
			}
			dsn := storetest.Empty(t)
			if output, err := exec.CommandContext(ctx, "pg_restore", "--no-owner", "--no-privileges",
				"--exit-on-error", "--dbname="+dsn, archive).CombinedOutput(); err != nil {
				t.Fatalf("pg_restore: %v\n%s", err, output)
			}
			restored, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restored.Pool.Close)
			read := func(db *store.Store) ([]string, []searchmodel.SearchCoverage, []string) {
				t.Helper()
				reader := &store.Store{Pool: storetest.Traced(t, db.Pool, nil, map[string]string{
					"search_path": "public, pg_catalog", "enable_indexscan": "off", "enable_bitmapscan": "off",
				})}
				var now time.Time
				if err := reader.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil || now.Year() != 2100 {
					t.Fatalf("coverage clock = %v: %v", now, err)
				}
				handler, _, _ := newTestServer(t, testServerOptions{store: reader, embedder: embedder, documentClock: clocktest.Held()})
				result := searchResponse(t, handler, "q=querysuffix")
				var ranked []string
				for _, hit := range result.Results {
					ranked = append(ranked, hit.ID)
				}
				if result.Degraded != "" {
					t.Fatalf("restored search degraded: %q", result.Degraded)
				}
				var coverage []searchmodel.SearchCoverage
				for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
					response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
					}
					coverage = append(coverage, decodeBody[searchmodel.SearchCoverage](t, response))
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
			deps, release := heldSearchQueue(t, restored, embedder)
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

// The SQL-level test in embedqueue also runs the replica role and the control
// that omits the write time. Here both HTTP routes must keep the recovered age.
func TestBothCoverageRoutesKeepTheAgeOfAStoreWithTriggersOff(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(kepttriggers.DropSQL)
	applySearchUpkeep(t, db)
	written := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	exec(`select embedding_windows_enqueue('document_block','recount','[{"suffix":"1","text":"A stored window","covers":["b1"]}]')`)
	exec(`update embedding_queue set pending_since=$1 where id='recount#1'`, written)
	exec(`alter table embeddings disable trigger user; alter table embedding_queue disable trigger user`)
	deps, release := heldSearchQueue(t, db, &fakeEmbedder{})
	if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != 1 || failed != 0 || blocked {
		t.Fatalf("the store with triggers off stored %d, failed %d, blocked %t: %v", n, failed, blocked, err)
	}
	release()
	exec(`alter table embeddings enable trigger user; alter table embedding_queue enable trigger user`)
	recountCtx, cancel := context.WithCancel(ctx)
	serving, done := make(chan struct{}), make(chan struct{})
	close(serving)
	go func() {
		defer close(done)
		embedqueue.RunUpkeepRecount(recountCtx, embedqueue.CountsDeps{Store: db, Serving: serving})
	}()
	defer func() { cancel(); testwait.Receive(t, "the recount to stop", done) }()
	testwait.Eventually(t, "the recount to recreate the stored window age", func() bool {
		var fixed bool
		if err := db.Pool.QueryRow(ctx, `select exists(select from search_upkeep_window_ages
			where id='recount#1' and written_at=$1)`, written).Scan(&fixed); err != nil {
			t.Fatal(err)
		}
		return fixed
	})
	for _, embedder := range []embed.Embedder{embed.NewDev(), nil} {
		api, _, _ := newTestServer(t, testServerOptions{store: db, embedder: embedder})
		for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			response := dispatchRequest(t, api, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
			}
			counts := decodeBody[searchmodel.SearchCoverage](t, response).Kinds.DocumentBlock
			var age int64
			if err := db.Pool.QueryRow(ctx, `select floor(extract(epoch from now() - $1::timestamptz))::bigint`, written).Scan(&age); err != nil {
				t.Fatal(err)
			}
			if counts.Items != 1 || counts.Lacking != 1 || counts.Current != 0 || counts.Failed != 0 ||
				counts.OldestLackingSeconds == nil || *counts.OldestLackingSeconds < age-1 || *counts.OldestLackingSeconds > age {
				t.Fatalf("%s answered %+v, want one window lacking since %v (age %d s)", path, counts, written, age)
			}
		}
	}
}
