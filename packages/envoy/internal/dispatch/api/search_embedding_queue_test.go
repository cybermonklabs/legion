package api

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	searchmodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector holds the store's guard on the result
// (embedqueue's currentQueueHash) to refusing a result for text an edit replaced while the model
// call for it was out, in each window that guard has. Its two parts are the result's hash against
// the one queued, and, for an issue alone, the queued hash against the issue's current text.
//   - before-enqueue: the older result returns before upkeep enqueues the edit, so the queue still
//     holds the result's hash and only the issue's current text refuses it;
//   - after-enqueue: upkeep enqueues the edit before the older result returns, so the queue holds
//     the current text and only the comparison with the result's hash refuses it;
//   - document-block: a window edited in after-enqueue's window, where no issue clause applies.
func TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		for _, edit := range []string{"title", "spec"} {
			for _, enqueued := range []bool{false, true} {
				window := "before-enqueue"
				if enqueued {
					window = "after-enqueue"
				}
				t.Run(schema+"/"+edit+"/"+window, func(t *testing.T) {
					editWhileOlderTextEmbeds(t, schema, edit, enqueued)
				})
			}
		}
		t.Run(schema+"/document-block", func(t *testing.T) {
			windowEditWhileOlderTextEmbeds(t, schema)
		})
	}
}

type heldStore struct {
	stored int
	err    error
}

// editWhileOlderTextEmbeds edits an issue's title or spec while the model call for its previous
// text is held, then returns that call's result before or after upkeep enqueues the edit.
func editWhileOlderTextEmbeds(t *testing.T, schema, edit string, enqueued bool) {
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
			matched := slices.ContainsFunc(answer.Results, func(r displaymodel.SearchResult) bool { return r.ID == issue.Key })
			if answer.Degraded != "" || matched != (i == expected) {
				t.Fatalf("%s: query %q found issue=%t, degraded=%q; want issue=%t", stage, query, matched, answer.Degraded, i == expected)
			}
		}
	}
	queued := func() string { return queuedHash(t, db, "issue", issue.Key) }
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
	older := queued()
	if older == "" {
		t.Fatal("the intermediate text is not queued")
	}
	deps, release := heldSearchQueue(t, db, model)
	defer release()
	model.holdDocuments.Store(true)
	finished := make(chan heldStore, 1)
	go func() {
		n, _, _, _, err := embedqueue.ProcessBatch(t.Context(), deps)
		finished <- heldStore{n, err}
	}()
	testwait.Receive(t, "the intermediate text's model call", model.documentsHeld)
	change(finalTitle, middleSpec, finalSpec, 3)
	requireOnly("after the edit, before its enqueue", 0)
	current := older
	if enqueued {
		applySearchUpkeep(t, db)
		requireOnly("after the edit's enqueue, before the older result returns", 0)
		if current = queued(); current == "" || current == older {
			t.Fatalf("after the edit's enqueue the queue holds %q, want the final text's hash, not the intermediate %q", current, older)
		}
	} else if got := queued(); got != older {
		t.Fatalf("before the edit's enqueue the queue holds %q, want the intermediate text's %q", got, older)
	}
	close(model.releaseDocuments)
	if got := testwait.Receive(t, "the older text's result to return", finished); got != (heldStore{}) {
		t.Fatalf("the older result returned %+v, want no store", got)
	}
	if got := queued(); got != current {
		t.Fatalf("after the older result returned the queue holds %q, want %q still", got, current)
	}
	requireOnly("after the older result returned", 0)
	release()
	processAllPending(t, db, model)
	requireOnly("after the new vector was stored", 2)
}

// windowEditWhileOlderTextEmbeds edits a document window while the model call for its previous
// text is held, and enqueues the edit before that call's result returns. The window enqueues as
// a window writer enqueues it (embedding_windows_enqueue), not through upkeep, and search upkeep's
// issue clause does not apply to it, so only the comparison with the result's hash refuses it.
func windowEditWhileOlderTextEmbeds(t *testing.T, schema string) {
	model := &fakeEmbedder{vectors: map[string][]float32{}, documentsHeld: make(chan struct{}, 1), releaseDocuments: make(chan struct{})}
	_, db, _ := newTestServer(t, testServerOptions{embedder: model})
	ctx := t.Context()
	if schema == "contract" {
		if _, err := db.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
			t.Fatal(err)
		}
	}
	applySearchUpkeep(t, db)
	const owner, id = "edited-window", "edited-window#1"
	enqueue := func(windows string) string {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `select embedding_windows_enqueue('document_block', $1, $2::jsonb)`, owner, windows); err != nil {
			t.Fatalf("enqueue the window: %v", err)
		}
		return queuedHash(t, db, "document_block", id)
	}
	storedHash := func() string {
		t.Helper()
		var hash string
		if err := db.Pool.QueryRow(ctx, `select coalesce((select embedded_hash from embeddings
			where kind = 'document_block' and id = $1 and embedding is not null), '')`, id).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	initial := enqueue(`[{"suffix":"1","text":"The initial window.","covers":["b1"]}]`)
	processAllPending(t, db, model)
	if got := storedHash(); initial == "" || got != initial {
		t.Fatalf("the initial window stored %q, want %q", got, initial)
	}
	older := enqueue(`[{"suffix":"1","text":"The intermediate window.","covers":["b1"]}]`)
	if older == "" || older == initial {
		t.Fatalf("the intermediate window queued %q, want a hash of its own", older)
	}
	deps, release := heldSearchQueue(t, db, model)
	defer release()
	model.holdDocuments.Store(true)
	finished := make(chan heldStore, 1)
	go func() {
		n, _, _, _, err := embedqueue.ProcessBatch(ctx, deps)
		finished <- heldStore{n, err}
	}()
	testwait.Receive(t, "the intermediate window's model call", model.documentsHeld)
	current := enqueue(`[{"suffix":"1","text":"The final window.","covers":["b1"]}]`)
	if current == "" || current == older {
		t.Fatalf("after the edit's enqueue the queue holds %q, want the final window's hash, not the intermediate %q", current, older)
	}
	close(model.releaseDocuments)
	if got := testwait.Receive(t, "the older window's result to return", finished); got != (heldStore{}) {
		t.Fatalf("the older window's result returned %+v, want no store", got)
	}
	if got := queuedHash(t, db, "document_block", id); got != current {
		t.Fatalf("after the older result returned the queue holds %q, want the final window's %q still", got, current)
	}
	if got := storedHash(); got != initial {
		t.Fatalf("after the older result returned the window's vector is of %q, want the initial window's %q still", got, initial)
	}
	release()
	processAllPending(t, db, model)
	if got, waiting := storedHash(), queuedHash(t, db, "document_block", id); got != current || waiting != "" {
		t.Fatalf("after the final window was processed it stored %q with %q queued, want %q stored and nothing queued", got, waiting, current)
	}
}

// queuedHash is the hash the embedding queue holds for the item, or "" where it holds none.
func queuedHash(t *testing.T, db *store.Store, kind, id string) string {
	t.Helper()
	var hash string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce((select content_hash from embedding_queue
		where kind = $1 and id = $2), '')`, kind, id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestARestoredDumpServesTheSameReads(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			ctx := t.Context()
			source := storetest.Open(t)
			// The pg_dump and pg_restore of the server's major or later: PATH alone can give an
			// older client first, as on CI's runner (requireR3RestoreTools).
			tools := requireR3RestoreTools(t, source)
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

// A dump restored into another cluster brings its waiting marks with the transaction ids of the
// cluster that wrote them, which can be above the restoring cluster's counter. Search upkeep
// applies them all the same: no mark is left waiting, and the renamed issue reaches its new
// vector. This restore is into a database of the same server, whose counter has passed every id
// the dump holds, so the test moves the restored marks' ids above that counter, as the ids of a
// cluster ahead of the restoring one are. On the contract schema only upkeep's applying of the
// rename's mark queues the new text.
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
			renamed := issueEmbeddingText("Renamed title", "One body.")
			embedder := &fakeEmbedder{vectors: map[string][]float32{renamed: angledVector(0.77, 3)}}
			writer, _, _ := newTestServer(t, testServerOptions{store: source, embedder: embedder, documentClock: clocktest.Held()})
			issue := createInteractionIssue(t, writer, "RCTR", "First title", "One body.")
			processAllPending(t, source, embedder)
			// With upkeep stopped, a rename's issue text, a second issue's document version and a
			// window's text wait as marks.
			if _, err := source.Pool.Exec(ctx, `update issues set title = 'Renamed title' where key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			createInteractionIssue(t, writer, "RCTS", "Second title", "Two body.")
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
			var raised []int64
			if err := restored.Pool.QueryRow(ctx, `with raised as (
					update search_upkeep_marks set xid = (pg_current_xact_id()::text::numeric + 1000000 + id)::text::xid8
					where source = any($1) returning id, source)
				select coalesce(array_agg(distinct source order by source), '{}'), coalesce(array_agg(id), '{}') from raised`,
				upkeep.OwnSources).Scan(&sources, &raised); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"count", "issue_text", "window"} {
				if !slices.Contains(sources, want) {
					t.Fatalf("the restored database waits with marks of %v, want %q among them", sources, want)
				}
			}

			// The embedding queue's own writes leave marks of their own after upkeep stops, so the
			// check is on the restored marks alone.
			processAllPending(t, restored, embedder)
			var waiting int
			var stored bool
			if err := restored.Pool.QueryRow(ctx, `select (select count(*) from search_upkeep_marks where id = any($1)),
				coalesce((select embedded_hash = content_hash and content_hash = encode(sha256(convert_to($3, 'UTF8')), 'hex')
					from embeddings where kind = 'issue' and id = $2 and embedding is not null), false)`,
				raised, issue.Key, renamed).Scan(&waiting, &stored); err != nil || waiting != 0 || !stored {
				t.Fatalf("after the restore %d of its %d marks wait and the renamed issue's vector is stored: %t, %v",
					waiting, len(raised), stored, err)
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
