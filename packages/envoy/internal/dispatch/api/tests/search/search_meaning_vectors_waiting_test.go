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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type waitingTextWorld struct {
	*vectorArmWorld
	items map[string][]string
}

func newWaitingTextWorld(t *testing.T, project string) waitingTextWorld {
	t.Helper()
	w := waitingTextWorld{vectorArmWorld: newVectorArmWorld(t, project)}
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 5))
	message := w.Message(t, "The mast needs new rope.")
	w.embedPost(t, "message", message, apitest.AngledVector(0.9, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	w.items = map[string][]string{"issue": {w.issue}, "comment": {w.comment}, "document": {w.document}, "ask": {ask}, "message": {message}}
	graphs(t, w.database)
	w.prewarm(t, project)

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
	apitest.ApplySearchUpkeep(t, w.database)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	var waiting int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from embeddings e join embedding_queue q using (kind, id)
		where e.embedding is not null and e.embedded_hash = e.content_hash and q.content_hash <> e.embedded_hash`).Scan(&waiting); err != nil || waiting != len(w.items) {
		t.Fatalf("after the edits %d vectors stand as before with a new text waiting (error %v), want %d", waiting, err, len(w.items))
	}
	return w
}

// TestASearchFindsNoTextByAVectorItsEditOutdated edits an item of each kind on a database that has
// switched to search upkeep, so the new text waits in embedding_queue alone and embeddings still
// holds the old text's vector with embedded_hash = content_hash. A search near that vector must
// find none of the items: by a walk, by an exact read, and by the reads of a filtered search, which
// start from the items that pass its filter. Its controls are the same searches with an empty queue,
// and with a waiting text of the vector's own hash, as an embedder of an earlier release leaves it
// behind: both find every item.
func TestASearchFindsNoTextByAVectorItsEditOutdated(t *testing.T) {
	t.Parallel()
	const project = "VWAI"
	w := newWaitingTextWorld(t, project)
	query := url.Values{"q": {searchAtCutQuery}, "project": {project}}
	present := "/api/v1/search/results?" + query.Encode()
	query.Set("author", "alice")
	filtered := "/api/v1/search/results?" + query.Encode()
	var mu sync.Mutex
	started := map[core.MeaningFilteredPath]bool{}
	w.served.Hooks.MeaningFilteredSeen = func(event core.MeaningFilteredEvent) {
		mu.Lock()
		defer mu.Unlock()
		if core.MeaningFilteredEventStartedForTest(&event) {
			started[core.MeaningFilteredEventPathForTest(&event)] = true
		}
	}
	for _, queue := range []struct {
		name, change string
		found        bool
	}{
		{name: "the edits' texts waiting"},
		{name: "an empty queue", change: `delete from embedding_queue`, found: true},
		{name: "each vector's own text waiting", change: `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
			select kind, id, text_snapshot, embedded_hash, covers, project_key from embeddings where embedding is not null`, found: true},
	} {
		if queue.change != "" {
			apitest.SeedExec(t, w.database, queue.name, queue.change)
		}
		for _, search := range []struct {
			name, target string
			walked       bool
			paths        []core.MeaningFilteredPath
		}{
			{name: "walked", target: present, walked: true},
			{name: "read exactly", target: present},
			{name: "filtered by an author", target: filtered, walked: true,
				paths: []core.MeaningFilteredPath{searchkit.MeaningFilteredPassForTest, searchkit.MeaningFilteredCodeForTest, searchkit.MeaningFilteredKeptForTest}},
		} {
			w.served.Hooks.ForceMeaningVectorWalk = search.walked
			mu.Lock()
			clear(started)
			mu.Unlock()
			want := map[string][]string{}
			if queue.found {
				want = w.items
			}
			answer := searchUnindexedKinds(t, w.handler, search.target)
			if shape := w.recordedShape(t, answer); !maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) || answer.degraded != "" || !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
				t.Errorf("%s, with %s: the search finds %v by the old texts' vectors, marked %q, with the shape %q; want %v, unmarked, by the arms",
					search.name, queue.name, answer.hits, answer.degraded, shape, want)
			}
			mu.Lock()
			if paths := slices.Sorted(maps.Keys(started)); !slices.Equal(paths, search.paths) {
				t.Errorf("control: %s, with %s: the search took the filtered paths %v, want %v", search.name, queue.name, paths, search.paths)
			}
			mu.Unlock()
		}
	}
}

// TestAWaitingTextOfAHiddenProjectChangesNoAnswer puts another text in the queue for each vector of
// VAULT. bob may not read VAULT, and his search must be answered byte for byte as before, but for the
// search's id and the time it took. Its controls are that his search finds items of OPEN, which he may
// read, and that the same search finds VAULT's items for alice, who owns VAULT, before, and none of
// them after. No text holds the word searched for, so each hit comes from the vectors alone.
func TestAWaitingTextOfAHiddenProjectChangesNoAnswer(t *testing.T) {
	t.Parallel()
	const word = "zebraquill"
	f := testserver.SeedProjectAccess(t, true)
	deps := api.ServerDepsForTest(f.Served)
	deps.MeaningVectorArms = true
	deps.Embedder.(*apitest.FakeEmbedder).Vectors[word] = apitest.QueryVector()
	apitest.MarkMeaningVectorsFillDone(t, f.Database)
	apitest.SeedExec(t, f.Database, "take away the vectors of no issue", `delete from embeddings where kind = 'issue' and text_snapshot = 'an issue vector of VAULT'`)
	apitest.SeedExec(t, f.Database, "label VAULT-1's vector", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id = 'VAULT-1'`)
	graphs(t, f.Database)
	const target = "/api/v1/search/results?limit=50&q=" + word
	read := func(login string) (body string, open, vault []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
		id := apitest.SearchIDOf(t, target+" as "+login, response)
		api.ServerDetachedForTest(f.Served).Wait()
		body = bodyBesideIDAndTime(response, id)
		for _, result := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
			switch hit := result.Kind + " " + result.ID; {
			case slices.Contains(f.Items["OPEN"], hit):
				open = append(open, hit)
			case slices.Contains(f.Items["VAULT"], hit):
				vault = append(vault, hit)
			}
		}
		return body, open, vault
	}
	before, open, hidden := read("bob")
	if _, _, owned := read("alice"); len(open) == 0 || len(hidden) != 0 || len(owned) == 0 {
		t.Fatalf("control: the search finds %q of OPEN and %q of VAULT for bob, and %q of VAULT for alice, want some, none and some", open, hidden, owned)
	}
	apitest.SeedExec(t, f.Database, "another text waiting for each vector of VAULT", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select e.kind, e.id, 'A waiting text', md5('another text'), e.covers, e.project_key
		  from embeddings e where (e.kind, e.id) in (select v.kind, v.id from meaning_vectors v where v.project_key = 'VAULT')
		on conflict (kind, id) do update set content_hash = excluded.content_hash`)
	if body, _, _ := read("bob"); body != before {
		t.Errorf("the search of bob, who may not read VAULT, is answered\n%s\nwhere before VAULT's texts waited it was\n%s", body, before)
	}
	if _, _, owned := read("alice"); len(owned) != 0 {
		t.Errorf("the search of alice still finds %q of VAULT, whose texts all wait changed", owned)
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
		if scan.Index != "embedding_queue_pkey" || !strings.Contains(scan.Cond, "id >= ") {
			tb.Errorf("%s reads embedding_queue by %s on %s, want by embedding_queue_pkey from an id on", what, scan, scan.Cond)
		}
	}
	if lookups == 0 {
		tb.Fatalf("%s looks up no row by an index of embedding_queue:\n%s", what, explaintest.Outline(tb, plan))
	}
}

func (w *vectorArmWorld) candidatesOf(t *testing.T, parameters searchkit.SearchParameters, arm *searchkit.MeaningVectorArmKindForTest, project string) (explaintest.Statement, []string, int) {
	t.Helper()
	walk, settings := w.meaningItemOf(t, parameters, arm, searchkit.MeaningWalkItemForTest, project)
	_, rows := runMeaningItem(t, w.database, walk, settings)
	ids, owners := make([]string, len(rows)), make([]string, len(rows))
	for index, row := range rows {
		ids[index], owners[index] = row.ID, row.Owner
	}
	item, settings := w.meaningItemOf(t, parameters, arm, searchkit.MeaningCandidatesItemForTest, project)
	item.Args = append(item.Args, slices.Repeat([]string{project}, len(rows)), ids, owners, []string{project},
		[]string{}, []string{}, []string{}, []float64{})
	return item, settings, len(rows)
}

// TestAWalkLooksUpNoSourceOfItsRows holds a walk to the rows of meaning_vectors and of their owners:
// it looks up neither a row's source in embeddings nor its waiting text in embedding_queue, since the
// candidates' statement tests both for each row that it keeps. The control is that statement over the
// walk's rows, which looks up both.
func TestAWalkLooksUpNoSourceOfItsRows(t *testing.T) {
	t.Parallel()
	const project = "VSRC"
	w := newWaitingTextWorld(t, project)
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	lookups := func(item explaintest.Statement, settings []string) map[string]float64 {
		t.Helper()
		reads := map[string]float64{}
		for _, node := range explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...)) {
			if (node.Relation == "embeddings" || node.Relation == "embedding_queue") && node.Loops > 0 {
				reads[node.Relation] += node.Loops
			}
		}
		return reads
	}
	for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
		graph := searchkit.MeaningVectorArmKindGraphForTest(arm).Key
		walk, settings := w.meaningItemOf(t, parameters, arm, searchkit.MeaningWalkItemForTest, project)
		if reads := lookups(walk, settings); len(reads) != 0 {
			t.Errorf("the %s walk looks up the sources of its rows, by table %v", graph, reads)
		}
		candidates, settings, walked := w.candidatesOf(t, parameters, arm, project)
		if reads := lookups(candidates, settings); walked == 0 || len(reads) != 2 {
			t.Errorf("control: the %s candidates look up the sources of %d walked rows by table %v, want both tables", graph, walked, reads)
		}
	}
}

// TestAPresentTextIsFoundBehindManyWaitingOnes puts 150 windows of a comment and 150 of a document
// nearer the query than the world's own comment and document, all with a text that waits for its
// vector. The walk hands them up, and they take places among the rows whose full vectors a search
// reads; the search must still answer the world's own two alone. The controls are the same search
// before the texts wait, which finds all four, and a walk of 100 rows, fewer than wait, which finds
// none: so the waiting windows do stand before the present ones.
func TestAPresentTextIsFoundBehindManyWaitingOnes(t *testing.T) {
	t.Parallel()
	const project, waiting = "VMNY", 150
	w := newVectorArmWorld(t, project)
	comment := w.searchAtCutWorld.Comment(t, "A remark about the halyards.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "halyards.md", "# Halyards\n\nThe halyard list.\n").ID
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	w.embedPost(t, "comment", comment, apitest.AngledVector(0.99, 5))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", document, apitest.AngledVector(0.99, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	const crowd = `(kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 or kind = 'document_block' and split_part(id, '#', 1) = $2)`
	apitest.SeedExec(t, w.database, "give both their windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select e.kind, e.id || '~' || g, e.text_snapshot, e.content_hash, e.embedded_hash, e.embedding, e.model, now(), e.covers, e.project_key
		  from embeddings e cross join generate_series(2, $3::int) g where `+crowd, comment, document, waiting)
	graphs(t, w.database)
	w.prewarm(t, project)
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	require := func(what string, comments, documents []string) {
		t.Helper()
		foundComments, foundDocuments, shape := w.meaningHits(t, target)
		slices.Sort(foundComments)
		slices.Sort(foundDocuments)
		if !slices.Equal(foundComments, slices.Sorted(slices.Values(comments))) || !slices.Equal(foundDocuments, slices.Sorted(slices.Values(documents))) ||
			!strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Errorf("%s: the search finds the comments %v and documents %v with the shape %q, want %v and %v by the arms", what, foundComments, foundDocuments, shape, comments, documents)
		}
	}
	require("control: before the texts wait", []string{w.comment, comment}, []string{w.document, document})
	apitest.SeedExec(t, w.database, "another text waiting for each of their windows", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select kind, id, 'A waiting text', md5('another text'), covers, project_key from embeddings where `+crowd, comment, document)
	require("with the texts waiting", []string{w.comment}, []string{w.document})
	w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.OneProjectDepth = min(kind.OneProjectDepth, 100)
		return kind
	}
	require("control: a walk of fewer rows than wait", nil, nil)
}

// TestAMeaningItemLooksAWaitingTextUpByItsKey reads the plans of the items of each arm that test a
// waiting text, over an embedding_queue of 100 of them, before anything has analyzed it and after. Each copy an item
// reads takes one lookup there. A queue of so few pages looks cheapest to the planner read whole, and
// without statistics by the index of the owners, and then each copy would read all of it, or all of
// its kind.
func TestAMeaningItemLooksAWaitingTextUpByItsKey(t *testing.T) {
	t.Parallel()
	const project = "VQUE"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "keep autovacuum from analyzing the queue", `alter table embedding_queue set (autovacuum_enabled = false)`)
	apitest.SeedExec(t, w.database, "100 waiting texts", `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select (array['issue', 'document_block', 'comment_block', 'ask_part', 'message_block'])[1 + n % 5], 'waiting/' || n || '#w1', repeat('waiting ', 40), md5(n::text)
		from generate_series(1, 100) n`)
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	require := func(statistics string) {
		t.Helper()
		for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
			exact, exactSettings := w.meaningItemOf(t, parameters, arm, searchkit.MeaningExactItemForTest, project)
			candidates, candidatesSettings, _ := w.candidatesOf(t, parameters, arm, project)
			for _, item := range []struct {
				name      string
				statement explaintest.Statement
				settings  []string
			}{{"exact", exact, exactSettings}, {"candidates", candidates, candidatesSettings}} {
				requireWaitingTextLookedUpByKey(t, "the "+searchkit.MeaningVectorArmKindGraphForTest(arm).Key+" arm's "+item.name+" item "+statistics,
					explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.statement.SQL, item.settings, item.statement.Args...))
			}
		}
	}
	require("without statistics")
	apitest.SeedExec(t, w.database, "the queue's statistics", `analyze embedding_queue`)
	require("with statistics")
}
