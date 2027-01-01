//go:build testhooks

package search_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type waitingTextWorld struct {
	*vectorArmWorld
	items map[string][]string
}

func newWaitingTextWorld(t *testing.T, project string, walked bool) waitingTextWorld {
	t.Helper()
	w := waitingTextWorld{vectorArmWorld: newVectorArmWorldWith(t, project, testserver.TestServerOptions{ForceMeaningVectorWalk: walked})}
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 5))
	message := w.Message(t, "The mast needs new rope.")
	w.embedPost(t, "message", message, apitest.AngledVector(0.9, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	apitest.SeedExec(t, w.database, "drop the triggers that write a changed text into embeddings", kepttriggers.DropSQL)
	w.items = map[string][]string{"issue": {w.issue}, "comment": {w.comment}, "document": {w.document}, "ask": {ask}, "message": {message}}
	graphs(t, w.database)
	if walked {
		w.prewarm(t, project)
	}

	patch := func(path string, fields map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, w.handler, http.MethodPatch, path, fields, "alice")
	}
	patch("/api/v1/issues/"+w.issue, map[string]any{"title": "Rig the sloop"})
	patch("/api/v1/asks/"+ask, map[string]any{"question": "Which compass do we keep?"})
	w.Edit(t, "/api/v1/comments/"+w.comment, "The hull needs fresh tar.")
	w.Edit(t, "/api/v1/messages/"+message, "The mast needs a new stay.")
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the stars.\n")
	apitest.AwaitNoSettlementOwed(t, w.database)
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.WindowOwedItems(t, w.database)
	apitest.ApplySearchUpkeep(t, w.database)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	var waiting int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from embeddings e join embedding_queue q using (kind, id)
		where e.embedding is not null and e.embedded_hash = e.content_hash and q.content_hash <> e.embedded_hash`).Scan(&waiting); err != nil || waiting != len(w.items) {
		t.Fatalf("after the edits %d vectors stand as before with a new text waiting (error %v), want %d", waiting, err, len(w.items))
	}
	return w
}

type waitingTextSearch struct {
	walked, past bool
	author       string
	paths        []core.MeaningFilteredPathForTest
}

func requireWaitingTextsLeftOut(t *testing.T, project string, search waitingTextSearch, kinds ...string) {
	t.Helper()
	w := newWaitingTextWorld(t, project, search.walked)
	query := url.Values{"q": {searchAtCutQuery}, "project": {project}}
	if search.author != "" {
		query.Set("author", search.author)
	}
	target := "/api/v1/search/results?" + query.Encode()
	if search.past {
		cut := w.Cut(t)
		w.Fill(t, cut)
		target = testserver.WithAsOf(t, target, cut)
	}
	var mu sync.Mutex
	started := map[core.MeaningFilteredPathForTest]bool{}
	w.served.MeaningFilteredSeen = func(event core.MeaningFilteredEventForTest) {
		mu.Lock()
		defer mu.Unlock()
		if core.MeaningFilteredEventStartedForTest(&event) {
			started[core.MeaningFilteredEventPathForTest(&event)] = true
		}
	}
	every := map[string][]string{}
	for _, kind := range kinds {
		every[kind] = w.items[kind]
	}
	require := func(queue string, want map[string][]string) {
		t.Helper()
		answer := searchUnindexedKinds(t, w.handler, target)
		if shape := w.recordedShape(t, answer); !maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) || answer.degraded != "" || !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Errorf("with %s the search finds %v by the old texts' vectors, marked %q, with the shape %q; want %v, unmarked, by the arms",
				queue, answer.hits, answer.degraded, shape, want)
		}
	}
	require("the edits' texts waiting", map[string][]string{})
	apitest.SeedExec(t, w.database, "empty the queue", `delete from embedding_queue`)
	require("an empty queue", every)
	apitest.SeedExec(t, w.database, "each vector's own text waiting", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select kind, id, text_snapshot, embedded_hash, covers, project_key from embeddings where embedding is not null`)
	require("each vector's own text waiting", every)
	mu.Lock()
	defer mu.Unlock()
	if paths := slices.Sorted(maps.Keys(started)); !slices.Equal(paths, search.paths) {
		t.Errorf("control: the searches took the filtered paths %v, want %v", paths, search.paths)
	}
}

// TestASearchFindsNoTextByAVectorItsEditOutdated edits an item of each kind while its new text
// waits in embedding_queue alone: embeddings still holds the old text's vector with
// embedded_hash = content_hash. A search near that vector must find none of the items, by a walk,
// by an exact read, and by the reads of a filtered search, which start from the items that pass its
// filter. Its controls are the same search with an empty queue, and with a waiting text of the
// vector's own hash, as an embedder of an earlier release leaves it behind: both find every item.
func TestASearchFindsNoTextByAVectorItsEditOutdated(t *testing.T) {
	t.Parallel()
	filtered := []core.MeaningFilteredPathForTest{searchkit.MeaningFilteredPassForTest, searchkit.MeaningFilteredCodeForTest, searchkit.MeaningFilteredKeptForTest}
	for name, search := range map[string]waitingTextSearch{
		"walked": {walked: true}, "read exactly": {}, "filtered by an author": {walked: true, author: "alice", paths: filtered},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWaitingTextsLeftOut(t, "VWAI", search, "issue", "comment", "document", "ask", "message")
		})
	}
}

// TestAPastTimeSearchFindsNoTextByAVectorItsEditOutdated holds what
// TestASearchFindsNoTextByAVectorItsEditOutdated does, for a search at a time after the edits and
// the kinds that such a search finds by meaning.
func TestAPastTimeSearchFindsNoTextByAVectorItsEditOutdated(t *testing.T) {
	t.Parallel()
	for name, walked := range map[string]bool{"walked": true, "read exactly": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWaitingTextsLeftOut(t, "VWAP", waitingTextSearch{walked: walked, past: true}, "issue", "ask", "message")
		})
	}
}

// TestAWaitingTextOfAHiddenProjectChangesNoAnswer puts another text in the queue for each vector of
// VAULT. bob may not read VAULT, and his search, of the present and at a past time, must be answered
// byte for byte as before, but for the search's id and the time it took. Its control is alice, who
// owns VAULT: the same search finds VAULT's items for her before, and none of them after. No text
// holds the word searched for, so each hit comes from the vectors alone.
func TestAWaitingTextOfAHiddenProjectChangesNoAnswer(t *testing.T) {
	t.Parallel()
	const word = "zebraquill"
	f := testserver.SeedProjectAccess(t, true)
	deps := api.ServerDepsForTest(f.Served)
	deps.MeaningVectorArms = true
	deps.Embedder.(*apitest.FakeEmbedder).Vectors[word] = apitest.QueryVector()
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	apitest.SeedExec(t, f.Database, "take away the vectors of no issue", `delete from embeddings where kind = 'issue' and text_snapshot = 'an issue vector of VAULT'`)
	apitest.SeedExec(t, f.Database, "label VAULT-1's vector", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id = 'VAULT-1'`)
	graphs(t, f.Database)
	const present = "/api/v1/search/results?limit=50&q=" + word
	targets := []string{present, testserver.WithAsOf(t, present, f.Cut)}
	read := func(target, login string) (body string, vault []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
		id := apitest.SearchIDOf(t, target+" as "+login, response)
		api.ServerDetachedForTest(f.Served).Wait()
		body = bodyBesideIDAndTime(response, id)
		for _, result := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
			if hit := result.Kind + " " + result.ID; slices.Contains(f.Items["VAULT"], hit) {
				vault = append(vault, hit)
			}
		}
		return body, vault
	}
	before := map[string]string{}
	for _, target := range targets {
		body, hidden := read(target, "bob")
		before[target] = body
		if _, owned := read(target, "alice"); len(hidden) != 0 || len(owned) == 0 {
			t.Fatalf("control: %s finds %q of VAULT for bob and %q for alice, want none and some", target, hidden, owned)
		}
	}
	apitest.SeedExec(t, f.Database, "another text waiting for each vector of VAULT", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select e.kind, e.id, 'A waiting text', md5('another text'), e.covers, e.project_key
		  from embeddings e where (e.kind, e.id) in (select v.kind, v.id from meaning_vectors v where v.project_key = 'VAULT')
		on conflict (kind, id) do update set content_hash = excluded.content_hash`)
	for _, target := range targets {
		if body, _ := read(target, "bob"); body != before[target] {
			t.Errorf("%s as bob, who may not read VAULT, is answered\n%s\nwhere before VAULT's texts waited it was\n%s", target, body, before[target])
		}
		if _, owned := read(target, "alice"); len(owned) != 0 {
			t.Errorf("%s as alice still finds %q of VAULT, whose texts all wait changed", target, owned)
		}
	}
}

func requireWaitingTextLookedUpByKey(tb testing.TB, what string, plan json.RawMessage) {
	tb.Helper()
	lookups := 0
	for _, scan := range explaintest.IndexScans(tb, plan) {
		if scan.Relation != "embedding_queue" {
			continue
		}
		lookups++
		if scan.Index != "embedding_queue_pkey" || !strings.Contains(scan.Cond, "id = ") {
			tb.Errorf("%s reads embedding_queue by %s on %s, want by embedding_queue_pkey on an id", what, scan, scan.Cond)
		}
	}
	if lookups == 0 {
		tb.Fatalf("%s looks up no row by an index of embedding_queue:\n%s", what, explaintest.Outline(tb, plan))
	}
}

// TestAMeaningItemLooksAWaitingTextUpByItsKey reads the plans of the items of each arm, and of an
// arm at a past time, over an embedding_queue of 1,000 waiting texts, before anything has analyzed
// it and after. Each copy an item reads takes one lookup there, so a plan that reads the queue by
// its kind alone, or whole, would read it once for each copy.
func TestAMeaningItemLooksAWaitingTextUpByItsKey(t *testing.T) {
	t.Parallel()
	const project = "VQUE"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "keep autovacuum from analyzing the queue", `alter table embedding_queue set (autovacuum_enabled = false)`)
	apitest.SeedExec(t, w.database, "1,000 waiting texts", `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select (array['issue', 'document_block', 'comment_block', 'ask_part', 'message_block'])[1 + n % 5], 'waiting/' || n || '#w1', repeat('waiting ', 40), md5(n::text)
		from generate_series(1, 1000) n`)
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	settings := searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI)
	kinds := map[string]core.MeaningItemKindForTest{"walk": searchkit.MeaningWalkItemForTest, "exact": searchkit.MeaningExactItemForTest}
	require := func(statistics string) {
		t.Helper()
		for name, kind := range kinds {
			for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
				item, settings := w.meaningItemOf(t, parameters, arm, kind, project)
				requireWaitingTextLookedUpByKey(t, "the "+searchkit.MeaningVectorArmKindGraphForTest(arm).Key+" arm's "+name+" item "+statistics,
					explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...))
			}
		}
		past := map[string]explaintest.Statement{
			"walk":  vectorPartsItem(t, vectorPartsProbeArm("probe"), searchkit.MeaningWalkItemForTest, vectorPartsCut, w.embedder.Identity(), vectorPartsWalk(project, 10)...),
			"exact": vectorPartsItem(t, vectorPartsProbeArm("probe"), searchkit.MeaningExactItemForTest, vectorPartsCut, w.embedder.Identity(), []string{project}),
		}
		for name, item := range past {
			requireWaitingTextLookedUpByKey(t, "the "+name+" item at a past time "+statistics,
				explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...))
		}
	}
	require("without statistics")
	apitest.SeedExec(t, w.database, "the queue's statistics", `analyze embedding_queue`)
	require("with statistics")
}
