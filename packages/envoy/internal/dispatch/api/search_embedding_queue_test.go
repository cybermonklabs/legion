package api

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

func TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector(t *testing.T) {
	t.Parallel()
	editsWhileOlderTextsEmbed(t, "expand")
}

func TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVectorWithoutTheKeptTriggers(t *testing.T) {
	t.Parallel()
	editsWhileOlderTextsEmbed(t, "contract")
}

func editsWhileOlderTextsEmbed(t *testing.T, schema string) {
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

type heldStore struct {
	stored int
	err    error
}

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
		for {
			if err := awaitOwnerFree(t.Context(), db, issue.Key); err != nil {
				finished <- heldStore{err: err}
				return
			}
			n, _, _, _, err := embedqueue.ProcessBatch(t.Context(), deps)
			select {
			case <-model.releaseDocuments:
				finished <- heldStore{n, err}
				return
			default:
			}
			if err != nil || n != 0 {
				finished <- heldStore{n, err}
				return
			}
		}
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

func awaitOwnerFree(ctx context.Context, database *store.Store, key string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return store.LockOwners(ctx, tx, store.IssueOwner(key))
}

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

func queuedHash(t *testing.T, db *store.Store, kind, id string) string {
	t.Helper()
	var hash string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce((select content_hash from embedding_queue
		where kind = $1 and id = $2), '')`, kind, id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

type upkeepStage struct {
	name         string
	before, last int
	complete     func(*testing.T, *store.Store, *docs.Service)
	retire       func(*testing.T, *store.Store)
}

var upkeepStages = []upkeepStage{{
	name: "schema-preparation", before: 20261229015639, last: 20261229174720, complete: completeSchemaPreparation,
}}

func completeSchemaPreparation(t *testing.T, db *store.Store, documents *docs.Service) {
	t.Helper()
	applySearchUpkeep(t, db)
	testwait.Eventually(t, "the window membership repair to complete", func() bool {
		if _, err := documents.ReconcileWindowMembership(t.Context()); err != nil {
			t.Fatal(err)
		}
		var complete bool
		if err := db.Pool.QueryRow(t.Context(), `select completed_at is not null
			from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
			t.Fatal(err)
		}
		return complete
	})
	var switched bool
	if err := db.Pool.QueryRow(t.Context(), `select search_upkeep_has_switched()`).Scan(&switched); err != nil || !switched {
		t.Fatalf("the activated source records its permanent switch: %t, %v", switched, err)
	}
}

type upkeepSource struct {
	name     string
	open     func(*testing.T) *store.Store
	complete func(*testing.T, *store.Store, *docs.Service)
	retire   func(*testing.T, *store.Store)
}

func upkeepSources() []upkeepSource {
	sources := []upkeepSource{
		{name: "expand", open: func(t *testing.T) *store.Store { return storetest.Open(t) }},
		{name: "contract", open: func(t *testing.T) *store.Store {
			db := storetest.Open(t)
			if _, err := db.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
				t.Fatal(err)
			}
			return db
		}},
	}
	for _, stage := range upkeepStages {
		sources = append(sources, upkeepSource{
			name:   stage.name + "/before",
			open:   func(t *testing.T) *store.Store { return openMigratedThrough(t, stage.before) },
			retire: stage.retire,
		}, upkeepSource{
			name:     stage.name + "/after",
			open:     func(t *testing.T) *store.Store { return openMigratedThrough(t, stage.last) },
			complete: stage.complete,
		})
	}
	return sources
}

func openMigratedThrough(t *testing.T, version int) *store.Store {
	t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if migrations[len(migrations)-1].Version == version {
		return storetest.Open(t)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d, with the search indexes", version),
		func(databaseURL string) error {
			ctx := context.Background()
			earlier, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			storetest.WithBuildDeadline(earlier)
			defer earlier.Pool.Close()
			if err := earlier.MigrateThrough(ctx, version); err != nil {
				return err
			}
			_, err = earlier.BuildSearchIndexes(ctx)
			return err
		})
}

func (s upkeepSource) serve(t *testing.T, embedder embed.Embedder) (*store.Store, http.Handler) {
	t.Helper()
	db := s.open(t)
	handler, _, deps := newTestServer(t, testServerOptions{store: db, embedder: embedder, documentClock: clocktest.Held()})
	if s.complete != nil {
		s.complete(t, db, documentServiceIn(t, deps.Docs))
	}
	return db, handler
}

func (s upkeepSource) migrateCopy(t *testing.T, restored *store.Store) {
	t.Helper()
	if err := restored.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the restored copy: %v", err)
	}
	if s.retire != nil {
		s.retire(t, restored)
	}
}

func restoreDumpOf(t *testing.T, source *store.Store) *store.Store {
	t.Helper()
	tools := requireR3RestoreTools(t, source)
	archive := filepath.Join(testtmp.Dir(t, "dispatch.dump"), "dispatch.dump")
	r3RunTool(t, tools.dump, source.Pool.Config().ConnString(), "--format=custom", "--no-owner", "--no-comments",
		"--no-privileges", "--exclude-table-data=public.embedding_queue", "--file="+archive)
	dsn := storetest.Empty(t)
	r3RunTool(t, tools.restore, dsn, "--no-owner", "--no-privileges", "--exit-on-error", archive)
	restored, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restored.Pool.Close)
	return storetest.WithTestDeadline(t, restored)
}

const waitingWindow, waitingWindowText = "restored#1", "A waiting window"

func enqueueWaitingWindow(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `select embedding_windows_enqueue('document_block', 'restored', $1::jsonb)`,
		`[{"suffix":"1","text":"`+waitingWindowText+`","covers":["b1"]}]`); err != nil {
		t.Fatalf("enqueue the waiting window: %v", err)
	}
}

func queuedItems(t *testing.T, db *store.Store) []string {
	t.Helper()
	var items []string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(kind||'/'||id order by kind,id), '{}')
		from embedding_queue`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	return items
}

func requireWaitingTextsStored(t *testing.T, db *store.Store, issue, issueText string) {
	t.Helper()
	for _, waited := range []struct{ kind, id, text string }{
		{"issue", issue, issueText},
		{"document_block", waitingWindow, waitingWindowText},
	} {
		var stored bool
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select embedded_hash = content_hash
				and content_hash = encode(sha256(convert_to($3, 'UTF8')), 'hex')
			from embeddings where kind = $1 and id = $2 and embedding is not null), false)`,
			waited.kind, waited.id, waited.text).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !stored {
			t.Errorf("the restored database stores no vector of %s/%s's waiting text %q", waited.kind, waited.id, waited.text)
		}
	}
	if left := queuedItems(t, db); len(left) != 0 {
		t.Errorf("the restored queue still holds %v, want it empty", left)
	}
}

func TestARestoredDumpServesTheSameReads(t *testing.T) {
	t.Parallel()
	for _, dumped := range upkeepSources() {
		t.Run(dumped.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			embedder := &fakeEmbedder{vectors: map[string][]float32{
				issueEmbeddingText("First title", "One body."):  angledVector(0.97, 2),
				issueEmbeddingText("Second title", "Two body."): angledVector(0.77, 3),
				"querysuffix": queryVector(),
			}}
			source, writer := dumped.serve(t, embedder)
			first := createInteractionIssue(t, writer, "DFST", "First title", "One body.")
			second := createInteractionIssue(t, writer, "DSND", "Second title", "Two body.")
			processAllPending(t, source, embedder)
			pending := createInteractionIssue(t, writer, "DUMP", "Pending title", "Still waiting.")
			enqueueWaitingWindow(t, source)
			applySearchUpkeep(t, source)
			if _, err := source.Pool.Exec(ctx, `create function public.now() returns timestamptz
				language sql stable as $$select timestamptz '2100-01-01 00:00:00Z'$$`); err != nil {
				t.Fatal(err)
			}
			restored := restoreDumpOf(t, source)
			dumped.migrateCopy(t, restored)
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
				return ranked, coverage, queuedItems(t, db)
			}
			wantRank, wantCoverage, wantQueue := read(source)
			gotRank, gotCoverage, gotQueue := read(restored)
			if !slices.Equal(wantRank, []string{first.Key, second.Key}) || !slices.Equal(gotRank, wantRank) {
				t.Errorf("ranked ids before dump %v, after restore %v; want [%s %s] in both", wantRank, gotRank, first.Key, second.Key)
			}
			if !reflect.DeepEqual(gotCoverage, wantCoverage) || wantCoverage[0].Kinds.Issue.OldestLackingSeconds == nil ||
				wantCoverage[0].Kinds.DocumentBlock.OldestLackingSeconds == nil {
				t.Errorf("restored coverage differs: before %+v, after %+v", wantCoverage, gotCoverage)
			}
			waiting := []string{"document_block/" + waitingWindow, "issue/" + pending.Key}
			if !slices.Equal(wantQueue, waiting) || !slices.Equal(gotQueue, wantQueue) {
				t.Errorf("waiting before dump %v, after restore %v, want %v in both", wantQueue, gotQueue, waiting)
			}
			deps, release := heldSearchQueue(t, restored, embedder)
			defer release()
			if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != len(waiting) || failed != 0 || blocked {
				t.Errorf("the restored queue stored %d, failed %d, blocked %t: %v; want %d stored", n, failed, blocked, err, len(waiting))
			}
			requireWaitingTextsStored(t, restored, pending.Key, issueEmbeddingText("Pending title", "Still waiting."))
		})
	}
}

func TestARestoreWhoseMarksAreAboveItsTransactionCounterAppliesThem(t *testing.T) {
	t.Parallel()
	for _, dumped := range upkeepSources() {
		t.Run(dumped.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			renamed := issueEmbeddingText("Renamed title", "One body.")
			embedder := &fakeEmbedder{vectors: map[string][]float32{renamed: angledVector(0.77, 3)}}
			source, writer := dumped.serve(t, embedder)
			issue := createInteractionIssue(t, writer, "RCTR", "First title", "One body.")
			processAllPending(t, source, embedder)
			if _, err := source.Pool.Exec(ctx, `update issues set title = 'Renamed title' where key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			createInteractionIssue(t, writer, "RCTS", "Second title", "Two body.")
			enqueueWaitingWindow(t, source)

			restored := restoreDumpOf(t, source)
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
			dumped.migrateCopy(t, restored)

			processAllPending(t, restored, embedder)
			requireWaitingTextsStored(t, restored, issue.Key, renamed)
		})
	}
}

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
	clock := clocktest.New(time.Now())
	go func() {
		defer close(done)
		embedqueue.RunUpkeepRecount(recountCtx, embedqueue.CountsDeps{Store: db, Serving: serving, Clock: clock})
	}()
	defer func() { cancel(); testwait.Receive(t, "the recount to stop", done) }()
	clock.AwaitArmed(t, "the wait before the first recount", 1)
	clock.Advance(24 * time.Hour)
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
