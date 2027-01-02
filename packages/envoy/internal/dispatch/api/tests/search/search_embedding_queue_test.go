//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector: an edit made while the model embeds the item's older
// text keeps that older text's vector out of embeddings, and the stored vector stays the one of the first text until
// the vector of the newest text replaces it. While a newer text waits in the queue, no search by meaning finds the item
// by the vector of an older text.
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
		middle, final = apitest.IssueEmbeddingText(middleTitle, oldSpec), apitest.IssueEmbeddingText(finalTitle, oldSpec)
	} else {
		middle, final = apitest.IssueEmbeddingText(oldTitle, middleSpec), apitest.IssueEmbeddingText(oldTitle, finalSpec)
	}
	basis := func(axis int) []float32 {
		v := make([]float32, embed.Dimension)
		v[axis] = 1
		return v
	}
	queries := []string{"qxoriginal", "qxoutstanding", "qxfinal"}
	model := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(oldTitle, oldSpec): basis(0), middle: basis(2), final: basis(3),
		queries[0]: basis(0), queries[1]: basis(2), queries[2]: basis(3),
	}, DocumentsHeld: make(chan struct{}, 1), ReleaseDocuments: make(chan struct{})}
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: model}})
	if schema == "contract" {
		if _, err := db.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
			t.Fatal(err)
		}
	}
	issue := apitest.CreateInteractionIssue(t, handler, "EDIT", oldTitle, oldSpec)
	apitest.ProcessAllPending(t, db, model)
	const none = -1
	requireOnly := func(stage string, expected int) {
		t.Helper()
		for i, query := range queries {
			answer := apitest.SearchResponse(t, handler, "q="+query)
			matched := slices.ContainsFunc(answer.Results, func(r displaymodel.SearchResult) bool { return r.ID == issue.Key })
			if answer.Degraded != "" || matched != (i == expected) {
				t.Fatalf("%s: query %q found issue=%t, degraded=%q; want issue=%t", stage, query, matched, answer.Degraded, i == expected)
			}
		}
	}
	queued := func() string { return queuedHash(t, db, "issue", issue.Key) }
	stored := func() string {
		t.Helper()
		var hash string
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select embedded_hash from embeddings
			where kind = 'issue' and id = $1 and embedding is not null), '')`, issue.Key).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	requireStored := func(stage, want string) {
		t.Helper()
		if got := stored(); got != want {
			t.Fatalf("%s: the issue's stored vector is of %q, want the initial text's %q still", stage, got, want)
		}
	}
	change := func(title, from, to string, version int) {
		t.Helper()
		if edit == "spec" {
			apitest.EditToVersion(t, handler, issue.PrimaryArtifactID, version, map[string]any{"op": "replace", "find": from, "with": to})
			return
		}
		if result := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": title}, "alice"); result.Code != http.StatusOK {
			t.Fatalf("edit title: %d %s", result.Code, result.Body.String())
		}
	}
	requireOnly("before the edit", 0)
	initial := stored()
	if initial == "" {
		t.Fatal("the initial text has no stored vector")
	}
	change(middleTitle, oldSpec, middleSpec, 2)
	apitest.ApplySearchUpkeep(t, db)
	older := queued()
	if older == "" {
		t.Fatal("the intermediate text is not queued")
	}
	deps, release := apitest.HeldSearchQueue(t, db, model)
	defer release()
	model.HoldDocuments.Store(true)
	finished := make(chan heldStore, 1)
	go func() {
		for {
			if err := awaitOwnerFree(t.Context(), db, issue.Key); err != nil {
				finished <- heldStore{err: err}
				return
			}
			n, _, _, _, err := embedqueue.ProcessBatch(t.Context(), deps)
			select {
			case <-model.ReleaseDocuments:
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
	testwait.Receive(t, "the intermediate text's model call", model.DocumentsHeld)
	change(finalTitle, middleSpec, finalSpec, 3)
	requireOnly("after the edit, before its enqueue", none)
	requireStored("after the edit, before its enqueue", initial)
	current := older
	if enqueued {
		apitest.ApplySearchUpkeep(t, db)
		requireOnly("after the edit's enqueue, before the older result returns", none)
		if current = queued(); current == "" || current == older {
			t.Fatalf("after the edit's enqueue the queue holds %q, want the final text's hash, not the intermediate %q", current, older)
		}
	} else if got := queued(); got != older {
		t.Fatalf("before the edit's enqueue the queue holds %q, want the intermediate text's %q", got, older)
	}
	close(model.ReleaseDocuments)
	if got := testwait.Receive(t, "the older text's result to return", finished); got != (heldStore{}) {
		t.Fatalf("the older result returned %+v, want no store", got)
	}
	if got := queued(); got != current {
		t.Fatalf("after the older result returned the queue holds %q, want %q still", got, current)
	}
	requireStored("after the older result returned", initial)
	requireOnly("after the older result returned", none)
	release()
	apitest.ProcessAllPending(t, db, model)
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
	model := &apitest.FakeEmbedder{Vectors: map[string][]float32{}, DocumentsHeld: make(chan struct{}, 1), ReleaseDocuments: make(chan struct{})}
	_, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: model}})
	ctx := t.Context()
	if schema == "contract" {
		if _, err := db.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
			t.Fatal(err)
		}
	}
	apitest.ApplySearchUpkeep(t, db)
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
	apitest.ProcessAllPending(t, db, model)
	if got := storedHash(); initial == "" || got != initial {
		t.Fatalf("the initial window stored %q, want %q", got, initial)
	}
	older := enqueue(`[{"suffix":"1","text":"The intermediate window.","covers":["b1"]}]`)
	if older == "" || older == initial {
		t.Fatalf("the intermediate window queued %q, want a hash of its own", older)
	}
	deps, release := apitest.HeldSearchQueue(t, db, model)
	defer release()
	model.HoldDocuments.Store(true)
	finished := make(chan heldStore, 1)
	go func() {
		n, _, _, _, err := embedqueue.ProcessBatch(ctx, deps)
		finished <- heldStore{n, err}
	}()
	testwait.Receive(t, "the intermediate window's model call", model.DocumentsHeld)
	current := enqueue(`[{"suffix":"1","text":"The final window.","covers":["b1"]}]`)
	if current == "" || current == older {
		t.Fatalf("after the edit's enqueue the queue holds %q, want the final window's hash, not the intermediate %q", current, older)
	}
	close(model.ReleaseDocuments)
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
	apitest.ProcessAllPending(t, db, model)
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

func TestCoverageKeepsTheAgeOfAStoreWithTriggersOff(t *testing.T) {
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
	apitest.ApplySearchUpkeep(t, db)
	written := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	exec(`select embedding_windows_enqueue('document_block','recount','[{"suffix":"1","text":"A stored window","covers":["b1"]}]')`)
	exec(`update embedding_queue set pending_since=$1 where id='recount#1'`, written)
	exec(`alter table embeddings disable trigger user; alter table embedding_queue disable trigger user`)
	deps, release := apitest.HeldSearchQueue(t, db, &apitest.FakeEmbedder{})
	if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != 1 || failed != 0 || blocked {
		t.Fatalf("the store with triggers off stored %d, failed %d, blocked %t: %v", n, failed, blocked, err)
	}
	release()
	exec(`alter table embeddings enable trigger user; alter table embedding_queue enable trigger user`)
	recountCtx, cancel := context.WithCancel(ctx)
	serving, done := make(chan struct{}), make(chan struct{})
	close(serving)
	clock := clocktest.New(time.Now())
	logger := apitest.TestServerLogger(t)
	go func() {
		defer close(done)
		embedqueue.RunUpkeepRecount(recountCtx, embedqueue.CountsDeps{Store: db, Serving: serving, Clock: clock, Logger: logger})
	}()
	defer func() { cancel(); testwait.Receive(t, "the recount to stop", done) }()
	testwait.Eventually(t, "the recount to recreate the stored window age", func() bool {
		armed := clock.Armed()
		attemptRuns := slices.ContainsFunc(armed, clock.Now().Add(upkeep.WholeInputTimeout).Equal)
		var fixed bool
		if err := db.Pool.QueryRow(ctx, `select exists(select from search_upkeep_window_ages
			where id='recount#1' and written_at=$1)`, written).Scan(&fixed); err != nil {
			t.Fatal(err)
		}
		if !fixed && !attemptRuns && len(armed) > 0 {
			clock.Set(armed[0])
		}
		return fixed
	})
	for _, embedder := range []embed.Embedder{embed.NewDev(), nil} {
		api, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: db, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
		counts := apitest.SearchCoverageResponse(t, api).Kinds.DocumentBlock
		var age int64
		if err := db.Pool.QueryRow(ctx, `select floor(extract(epoch from now() - $1::timestamptz))::bigint`, written).Scan(&age); err != nil {
			t.Fatal(err)
		}
		if counts.Items != 1 || counts.Lacking != 1 || counts.Current != 0 || counts.Failed != 0 ||
			counts.OldestLackingSeconds == nil || *counts.OldestLackingSeconds < age-1 || *counts.OldestLackingSeconds > age {
			t.Fatalf("the coverage is %+v, want one window lacking since %v (age %d s)", counts, written, age)
		}
	}
}
