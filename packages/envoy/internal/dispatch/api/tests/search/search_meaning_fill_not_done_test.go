//go:build testhooks

package search_test

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const meaningVectorsFillByItselfMigration = 20270102052241

func setMeaningVectorsFill(t *testing.T, database *store.Store, served *api.ServerForTest, done bool) {
	t.Helper()
	apitest.SeedExec(t, database, "set whether the meaning vector fill is done", `update meaning_vectors_fill set done = $1`, done)
	core.FillRecordReadLastForTest(&served.MeaningVectorsFill).Store(int32(core.FillNotDone))
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
}

func (w *vectorArmWorld) embedCalls() int {
	w.embedder.CallsMu.Lock()
	defer w.embedder.CallsMu.Unlock()
	return w.embedder.Calls
}

func requireWordsAlone(t *testing.T, w *vectorArmWorld, target string, want map[string][]string) {
	t.Helper()
	answer := searchUnindexedKinds(t, w.handler, target)
	for _, kind := range []string{"issue", "document", "comment"} {
		if !slices.Equal(answer.hits[kind], want[kind]) {
			t.Errorf("%s answered the %ss %v, want %v, those that its words find", target, kind, answer.hits[kind], want[kind])
		}
	}
	if answer.degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Errorf("%s is marked %q, want %q", target, answer.degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	shape := w.recordedShape(t, answer)
	var fallback, cause string
	if err := w.database.Pool.QueryRow(t.Context(), `select coalesce(fallback_reason, ''), coalesce(degraded_cause, '') from search_records where id = $1::uuid`,
		answer.record).Scan(&fallback, &cause); err != nil {
		t.Fatalf("read the record of %s: %v", target, err)
	}
	if strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) || fallback != searchkit.SearchFallbackNoEmbedder || cause != searchkit.SearchFallbackNoEmbedder {
		t.Errorf("%s is recorded with the shape %q, the fallback %q and the cause %q; want words alone for %q", target, shape, fallback, cause, searchkit.SearchFallbackNoEmbedder)
	}
}

// TestASearchAnswersByWordsAloneUntilTheFillIsDone: while the fill of meaning_vectors is not done, a search of the
// present and the related-item check read no vector and ask for none. Each answers what its words find and says that
// it did not search by meaning. Once the fill is done, the same requests to the same server search by meaning, and the
// search finds a comment and a document that share no word with it.
func TestASearchAnswersByWordsAloneUntilTheFillIsDone(t *testing.T) {
	t.Parallel()
	const project = "VUNF"
	w := newVectorArmWorldWith(t, project, testserver.TestServerOptions{})
	var items atomic.Int64
	w.served.Hooks.BeforeMeaningItem = func(context.Context, core.MeaningItemSeen) []string {
		items.Add(1)
		return nil
	}
	targets := func(words string) []string {
		query, scoped := url.Values{"q": {words}}.Encode(), url.Values{"q": {words}, "project": {project}}.Encode()
		return []string{"/api/v1/search/results?" + query, "/api/v1/search/results?" + scoped, "/api/v2/search-results?" + scoped, "/api/v1/search?" + query}
	}
	check := func() displaymodel.Suggestions {
		t.Helper()
		return apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, "the related-item check", apitest.DispatchRequest(t, w.handler, http.MethodPost,
			"/api/v1/projects/"+project+"/related", map[string]any{"title": "Rig the schooner", "text": searchAtCutQuery}, "alice"), http.StatusOK))
	}

	setMeaningVectorsFill(t, w.database, w.served, false)
	before := w.embedCalls()
	for _, target := range targets(searchAtCutQuery) {
		requireWordsAlone(t, w, target, nil)
	}
	for _, target := range targets("schooner") {
		requireWordsAlone(t, w, target, map[string][]string{"issue": {w.issue}})
	}
	if offered := check(); offered.Search != searchkit.RelatedKeywordsOnly || offered.SearchNote != "meaning search is off on this server" {
		t.Errorf("the related-item check says %q, %q; want %q and that meaning search is off", offered.Search, offered.SearchNote, searchkit.RelatedKeywordsOnly)
	}
	apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	if calls, read := w.embedCalls()-before, items.Load(); calls != 0 || read != 0 {
		t.Errorf("with the fill not done the server asked for a vector %d times and ran %d meaning items, want none", calls, read)
	}

	setMeaningVectorsFill(t, w.database, w.served, true)
	for _, target := range targets(searchAtCutQuery) {
		comments, documents, shape, degraded := w.meaningMarked(t, target)
		if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || degraded != "" {
			t.Errorf("%s, the fill done, answered the comments %v and documents %v marked %q; want %s and %s by meaning, unmarked", target, comments, documents, degraded, w.comment, w.document)
		}
		requireMeaningQueueRan(t, target, shape)
	}
	if offered := check(); offered.Search != searchkit.RelatedMeaningAndKeywords {
		t.Errorf("the related-item check, the fill done, says %q, %q; want %q", offered.Search, offered.SearchNote, searchkit.RelatedMeaningAndKeywords)
	}
	if calls, read := w.embedCalls()-before, items.Load(); calls == 0 || read == 0 {
		t.Errorf("control: with the fill done the server asked for a vector %d times and ran %d meaning items, want both", calls, read)
	}
}

// TestASearchThatRunsNoArmReadsNoFillRecord: on a server that finds issues and asks by meaning and leaves documents
// and comments to their own windows, a search of documents and comments alone runs no arm. So while the fill of
// meaning_vectors is not done it neither reads the fill record nor answers by its words alone: it is not marked
// embedder_unavailable. The control is the same search with issues among its kinds, which reads the record and answers
// by its words alone.
func TestASearchThatRunsNoArmReadsNoFillRecord(t *testing.T) {
	t.Parallel()
	const project = "VNOA"
	w := buildVectorArmWorld(t, project, testserver.TestServerOptions{})
	fill := &w.served.MeaningVectorsFill
	setMeaningVectorsFill(t, w.database, w.served, false)
	for _, target := range []string{
		"/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "kind": {"document", "comment"}}.Encode(),
		"/api/v1/search/results?" + url.Values{"q": {"almanac"}, "kind": {"document", "comment"}, "project": {project}}.Encode(),
	} {
		if answer := searchUnindexedKinds(t, w.handler, target); answer.degraded == contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("%s ran no arm and is marked %q, want no mark for a fill it does not read", target, answer.degraded)
		}
		if at := core.FillRecordReadRereadAtForTest(fill).Load(); at != 0 {
			t.Errorf("%s ran no arm and read the fill record", target)
		}
	}
	control := "/api/v1/search/results?" + url.Values{"q": {"schooner"}, "kind": {"document", "comment", "issue"}}.Encode()
	requireWordsAlone(t, w, control, map[string][]string{"issue": {w.issue}})
	if core.FillRecordReadRereadAtForTest(fill).Load() == 0 {
		t.Errorf("control: %s ran the arm of issues and read no fill record", control)
	}
}

// TestCopiesFollowTheirItemsWhileTheFillIsNotDone: while no search reads meaning_vectors, a write that hides an item
// still deletes its copies in its own transaction, and the maintenance pass still deletes a stale copy. So a partition
// is current when the fill ends.
func TestCopiesFollowTheirItemsWhileTheFillIsNotDone(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorldWith(t, "VCOP", testserver.TestServerOptions{})
	setMeaningVectorsFill(t, w.database, w.served, false)
	copiesOf := func(owner string) (n int) {
		t.Helper()
		if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, w.project, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := copiesOf(w.comment); n == 0 {
		t.Fatal("the comment has no copy before its delete, so the delete shows nothing")
	}
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+w.comment, nil, "alice")
	if n := copiesOf(w.comment); n != 0 {
		t.Errorf("the comment's delete left %d copies in %s, want none", n, w.project)
	}
	const stale = "5c5c5c5c-5c5c-45c5-85c5-5c5c5c5c5c5c"
	apitest.SeedExec(t, w.database, "plant a stale copy", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, $2 || '#b1', $2, author_kind, model, embedding from meaning_vectors
		 where project_key = $1 and kind = 'document_block' limit 1`, w.project, stale)
	if n := copiesOf(stale); n != 1 {
		t.Fatalf("the planted stale copy stands %d times, want once", n)
	}
	usecases.MaintenancePassForTest(t.Context(), w.database.Pool)
	if n := copiesOf(stale); n != 0 {
		t.Errorf("the maintenance pass left the stale copy (%d), want it deleted", n)
	}
}

// TestADatabaseWhoseFillWaitedForABackupSearchesByMeaningAfterItsUpdate: a database that held vectors before
// meaning_vectors stood, and whose fill never began since it waited for a backup, is migrated to the head. Until the
// worker has copied its vectors, a search answers by words alone. Nobody resumes the fill: the worker runs it to its
// end, and the same search to the same server then finds the issue by meaning.
func TestADatabaseWhoseFillWaitedForABackupSearchesByMeaningAfterItsUpdate(t *testing.T) {
	t.Parallel()
	const issue, query = "WAIT-1", "pembrowdle"
	ctx := t.Context()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, meaningVectorsFillByItselfMigration))
	apitest.SeedExec(t, database, "make the project", `insert into projects (key, name, default_assignee) values ('WAIT', 'Waiting', 'alice@d.example')`)
	apitest.SeedExec(t, database, "make the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'WAIT', 1, 'Rig the schooner', '{"kind":"user","id":"alice"}', 'A')`, issue)
	apitest.SeedExec(t, database, "embed the issue", `update embeddings set embedding = $2::vector, embedded_hash = content_hash, model = $3, embedded_at = now()
		where kind = 'issue' and id = $1`, issue, embed.Literal(apitest.AngledVector(0.9, 2)), embedder.Identity())
	apitest.SeedExec(t, database, "take the copies away", `truncate meaning_vectors`)
	apitest.SeedExec(t, database, "set the fill as a database with vectors began it",
		`update meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, pause_before = 'comment_block'`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate to the head: %v", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Embedder: embedder})
	apitest.DrainSearchItems(t, ctx, database)
	searchFor := func(words string) unindexedKindsAnswer {
		t.Helper()
		return searchUnindexedKinds(t, handler, "/api/v1/search/results?q="+words)
	}
	for words, want := range map[string][]string{query: nil, "schooner": {issue}} {
		if answer := searchFor(words); !slices.Equal(answer.hits["issue"], want) || answer.degraded != contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("before the fill, the search for %q answered %v marked %q; want %v and %q", words, answer.hits, answer.degraded, want, contracts.SearchDegradedEmbedderUnavailable)
		}
	}

	filled := make(chan struct{})
	leases := apitest.SweepLeases(t, database)
	go func() {
		defer close(filled)
		search.RunMeaningVectorsFillOnForTest(ctx, clocktest.New(time.Now()), database, leases, duty.FillPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}, 0)
	}()
	testwait.Receive(t, "the fill to run to its end by itself", filled)
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	if answer := searchFor(query); !slices.Equal(answer.hits["issue"], []string{issue}) || answer.degraded != "" {
		t.Errorf("after the fill, the search for %q answered %v marked %q; want %s by meaning, unmarked", query, answer.hits, answer.degraded, issue)
	}
}
