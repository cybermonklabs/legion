//go:build testhooks

package documents_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	searchmodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func serveSearch(t *testing.T, db *store.Store, embedder embed.Embedder) http.Handler {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: db, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
	return handler
}

func restoreDumpOf(t *testing.T, source *store.Store) *store.Store {
	t.Helper()
	clients := storetest.RequireClients(t, source)
	restored, err := store.Open(t.Context(), clients.Restore(t, clients.Dump(t, source)))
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
	ctx := t.Context()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText("First title", "One body."):  apitest.AngledVector(0.97, 2),
		apitest.IssueEmbeddingText("Second title", "Two body."): apitest.AngledVector(0.77, 3),
		"querysuffix": apitest.QueryVector(),
	}}
	source := storetest.Open(t)
	writer := serveSearch(t, source, embedder)
	first := apitest.CreateInteractionIssue(t, writer, "DFST", "First title", "One body.")
	second := apitest.CreateInteractionIssue(t, writer, "DSND", "Second title", "Two body.")
	apitest.ProcessAllPending(t, source, embedder)
	pending := apitest.CreateInteractionIssue(t, writer, "DUMP", "Pending title", "Still waiting.")
	enqueueWaitingWindow(t, source)
	apitest.ApplySearchUpkeep(t, source)
	if _, err := source.Pool.Exec(ctx, `create function public.now() returns timestamptz
		language sql stable as $$select timestamptz '2100-01-01 00:00:00Z'$$`); err != nil {
		t.Fatal(err)
	}
	restored := restoreDumpOf(t, source)
	if err := restored.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the restored copy: %v", err)
	}
	read := func(db *store.Store) ([]string, searchmodel.SearchCoverage, []string) {
		t.Helper()
		reader := &store.Store{Pool: storetest.Traced(t, db.Pool, nil, map[string]string{
			"search_path": "public, pg_catalog", "enable_indexscan": "off", "enable_bitmapscan": "off",
		})}
		var now time.Time
		if err := reader.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil || now.Year() != 2100 {
			t.Fatalf("coverage clock = %v: %v", now, err)
		}
		handler := serveSearch(t, reader, embedder)
		result := apitest.SearchResponse(t, handler, "q=querysuffix")
		var ranked []string
		for _, hit := range result.Results {
			ranked = append(ranked, hit.ID)
		}
		if result.Degraded != "" {
			t.Fatalf("restored search degraded: %q", result.Degraded)
		}
		return ranked, apitest.SearchCoverageResponse(t, handler), queuedItems(t, db)
	}
	wantRank, wantCoverage, wantQueue := read(source)
	gotRank, gotCoverage, gotQueue := read(restored)
	if !slices.Equal(wantRank, []string{first.Key, second.Key}) || !slices.Equal(gotRank, wantRank) {
		t.Errorf("ranked ids before dump %v, after restore %v; want [%s %s] in both", wantRank, gotRank, first.Key, second.Key)
	}
	if !reflect.DeepEqual(gotCoverage, wantCoverage) || wantCoverage.Kinds.Issue.OldestLackingSeconds == nil ||
		wantCoverage.Kinds.DocumentBlock.OldestLackingSeconds == nil {
		t.Errorf("restored coverage differs: before %+v, after %+v", wantCoverage, gotCoverage)
	}
	waiting := []string{"document_block/" + waitingWindow, "issue/" + pending.Key}
	if !slices.Equal(wantQueue, waiting) || !slices.Equal(gotQueue, wantQueue) {
		t.Errorf("waiting before dump %v, after restore %v, want %v in both", wantQueue, gotQueue, waiting)
	}
	deps, release := apitest.HeldSearchQueue(t, restored, embedder)
	defer release()
	if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != len(waiting) || failed != 0 || blocked {
		t.Errorf("the restored queue stored %d, failed %d, blocked %t: %v; want %d stored", n, failed, blocked, err, len(waiting))
	}
	requireWaitingTextsStored(t, restored, pending.Key, apitest.IssueEmbeddingText("Pending title", "Still waiting."))
}

func TestARestoreWhoseMarksAreAboveItsTransactionCounterAppliesThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	renamed := apitest.IssueEmbeddingText("Renamed title", "One body.")
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{renamed: apitest.AngledVector(0.77, 3)}}
	source := storetest.Open(t)
	writer := serveSearch(t, source, embedder)
	issue := apitest.CreateInteractionIssue(t, writer, "RCTR", "First title", "One body.")
	apitest.ProcessAllPending(t, source, embedder)
	if _, err := source.Pool.Exec(ctx, `update issues set title = 'Renamed title' where key = $1`, issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.CreateInteractionIssue(t, writer, "RCTS", "Second title", "Two body.")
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
	if err := restored.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the restored copy: %v", err)
	}

	apitest.ProcessAllPending(t, restored, embedder)
	requireWaitingTextsStored(t, restored, issue.Key, renamed)
}
