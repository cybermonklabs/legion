//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAStatusCommentFoundByItsWordsNamesNoPassage holds a status comment, which has no copy in
// meaning_vectors, to its place by its words with its excerpt and no passage, for a person who sees
// every project. The control plants a copy of it, and then its nearest passage is named.
func TestAStatusCommentFoundByItsWordsNamesNoPassage(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Child in another status", nil)
	status := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+status, apitest.AngledVector(0.97, 3))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	found := func(when string) displaymodel.SearchResult {
		t.Helper()
		response := rig.AsPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
		apitest.RequireTaken(t, "search comments by a word", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if len(answer.Results) != 1 || answer.Results[0].ID != status || answer.Degraded != "" {
			t.Fatalf("%s the search answers %+v, marked %q; want the status comment %s alone", when, answer.Results, answer.Degraded, status)
		}
		return answer.Results[0]
	}
	if hit := found("with no copy"); hit.BlockID != nil || !strings.Contains(hit.Snippet, word) {
		t.Errorf("with no copy the status comment names a passage: %t, and has the excerpt %q; want no passage and an excerpt with %q", hit.BlockID != nil, hit.Snippet, word)
	}
	plantStatusCopy(t, rig.Database, embedder, status)
	if hit := found("control: beside a copy"); hit.BlockID == nil {
		t.Errorf("control: beside a copy the status comment names no passage, so the check cannot see one")
	}
}

// TestAStatusCommentHasNoCopyInTheMeaningVectors holds meaning_vectors to no copy of a comment that
// Dispatch's status rule wrote (meaning_vectors_owner): its vector is made from its whole text, and a
// reader is shown the text without the issues it may not read, so a copy could answer for words the
// reader is not shown, and in the partition's graph it could change which other comments that
// reader's walk finds. Its window counts as embedded. A person's comment of the same
// text has its copy, and a search by meaning finds it alone, for a reader of its project and for a
// person who sees every project.
func TestAStatusCommentHasNoCopyInTheMeaningVectors(t *testing.T) {
	t.Parallel()
	const words = "wibbleflorp"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{words: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: embedder})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child moved to another status", nil)
	body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
	status := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": body})
	apitest.RequireTaken(t, "post the same text as a person", posted, http.StatusCreated)
	person := apitest.DecodeBody[model.Comment](t, posted).ID
	testserver.WindowOwedOwners(t, rig.Deps)
	for _, id := range []string{status, person} {
		apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+id, apitest.AngledVector(0.95, 3))
	}
	apitest.ProcessAllPending(t, rig.Database, embedder)
	owners := func(from, which string) []string {
		t.Helper()
		var ids []string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct split_part(split_part(id, '#', 1), '/', 2) order by split_part(split_part(id, '#', 1), '/', 2)), '{}')
			from `+from+` where kind = 'comment_block' and `+which).Scan(&ids); err != nil {
			t.Fatalf("read the comments with a vector in %s: %v", from, err)
		}
		return ids
	}
	both := []string{status, person}
	slices.Sort(both)
	if got := owners("embeddings", "embedded_hash = content_hash"); !slices.Equal(got, both) {
		t.Fatalf("control: embeddings holds as embedded the windows of %v, want both comments %v", got, both)
	}
	if got := owners("meaning_vectors", "true"); !slices.Equal(got, []string{person}) {
		t.Errorf("meaning_vectors holds vectors of %v, want the person's comment %s alone", got, person)
	}
	graphs(t, rig.Database)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)

	const path = "/api/v1/search/results?kind=comment&q=" + words
	finds := func(who string, response *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireTaken(t, "search comments by meaning", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(rig.Served).Wait()
		if shape := oneSearchRecord(t, rig.Database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Fatalf("the search of %s ran as %q, so no arm over meaning_vectors answered it", who, shape)
		}
		if len(answer.Results) != 1 || answer.Results[0].ID != person {
			t.Errorf("%s finds %+v, want the person's comment %s alone", who, answer.Results, person)
		}
	}
	finds("a person who sees every project", rig.AsPerson(t, http.MethodGet, path, nil))
	rig.MakePrivate(t)
	finds("a reader of "+apitest.BrokerTestProject+" alone", rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil))
}

func plantStatusCopy(t *testing.T, database *store.Store, embedder embed.Embedder, status string) {
	t.Helper()
	var ids, texts []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}'), coalesce(array_agg(text_snapshot order by id), '{}')
		from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 and embedded_hash is not null`, status).Scan(&ids, &texts); err != nil {
		t.Fatalf("read the windows of the status comment %s: %v", status, err)
	}
	vectors, err := embedder.Embed(t.Context(), texts, embed.InputDocument)
	if err != nil {
		t.Fatal(err)
	}
	literals := make([]string, len(vectors))
	for at, vector := range vectors {
		literals[at] = embed.Literal(vector)
	}
	apitest.SeedExec(t, database, "the release before's copy of the status comment", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select i.project_key, e.kind, e.id, c.id::text, c.author ->> 'kind', e.model, of_text.vector::vector::halfvec(1536)
		  from comments c
		  join issues i on i.key = c.issue_key
		  cross join unnest($2::text[], $3::text[]) as of_text(id, vector)
		  join embeddings e on e.kind = 'comment_block' and e.id = of_text.id
		 where c.id = $1::uuid`, status, ids, literals)
	var copies int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1`, status).Scan(&copies); err != nil || copies == 0 {
		t.Fatalf("meaning_vectors holds %d copies of the status comment (%v), so this reads nothing", copies, err)
	}
}

// TestAStatusCommentsCopyOfTheReleaseBeforeIsFoundByNoMeaningArm holds each read of the comment arm
// to passing over a status comment's copy that the release before made and the stale-copy sweep has
// not reached: the exact read, the walk, and the count and code read of a filtered search. The
// copy's vector is the nearest to the query, and the search answers a person's comment alone and
// counts one, for a person who sees every project and for a reader of the comment's project.
func TestAStatusCommentsCopyOfTheReleaseBeforeIsFoundByNoMeaningArm(t *testing.T) {
	t.Parallel()
	const words = "wibbleflorp"
	for _, form := range []struct {
		name             string
		walked, filtered bool
		items            []core.MeaningItemKind
	}{
		{"read exactly", false, false, []core.MeaningItemKind{searchkit.MeaningExactItemForTest}},
		{"walked", true, false, []core.MeaningItemKind{searchkit.MeaningWalkItemForTest}},
		{"counted and read by its codes", true, true, []core.MeaningItemKind{searchkit.MeaningPassItemForTest, searchkit.MeaningCodeItemForTest}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{words: apitest.QueryVector()}}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: embedder, ForceMeaningVectorWalk: form.walked})
			var mu sync.Mutex
			var ran []core.MeaningItemKind
			rig.Served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
				mu.Lock()
				defer mu.Unlock()
				ran = append(ran, core.MeaningItemSeenKindForTest(&item))
				return nil
			}
			bound := apitest.SharedWaitBound(t)
			(*api.ServerSearchBoundForTest(rig.Served)) = bound
			rig.Served.Hooks.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudget) core.MeaningFilteredBudget {
				(*core.MeaningFilteredBudgetAllowanceForTest(&budget)) = bound
				return budget
			}
			parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Child moved to another status", nil)
			status := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n- "+hidden+" moved from `triage` to `done` (`include_children`)")
			posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "The keel needs fresh varnish."})
			apitest.RequireTaken(t, "post a person's comment", posted, http.StatusCreated)
			person := apitest.DecodeBody[model.Comment](t, posted).ID
			testserver.WindowOwedOwners(t, rig.Deps)
			apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+status, apitest.AngledVector(0.97, 3))
			apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+person, apitest.AngledVector(0.9, 4))
			apitest.ProcessAllPending(t, rig.Database, embedder)
			graphs(t, rig.Database)
			plantStatusCopy(t, rig.Database, embedder, status)
			markMeaningVectorGraphsResident(t, rig.Database)
			apitest.DrainSearchItems(t, t.Context(), rig.Database)

			path := "/api/v1/search/results?kind=comment&q=" + words
			if form.filtered {
				var parentStatus string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, parent).Scan(&parentStatus); err != nil {
					t.Fatalf("read the parent's status: %v", err)
				}
				path += "&status=" + parentStatus
			}
			finds := func(who string, response *httptest.ResponseRecorder) {
				t.Helper()
				apitest.RequireTaken(t, "search comments by meaning", response, http.StatusOK)
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				api.ServerDetachedForTest(rig.Served).Wait()
				mu.Lock()
				items := ran
				ran = nil
				mu.Unlock()
				for _, kind := range form.items {
					if !slices.Contains(items, kind) {
						t.Fatalf("the search of %s ran no %s item, so it does not read what this holds", who, searchkit.MeaningItemMarkerForTest[kind])
					}
				}
				var ids []string
				for _, hit := range answer.Results {
					ids = append(ids, hit.ID)
				}
				if answer.Degraded != "" || !slices.Equal(ids, []string{person}) || answer.Total != 1 {
					t.Errorf("%s is answered %v with total %d, marked %q; want the person's comment %s alone, not the status comment %s",
						who, ids, answer.Total, answer.Degraded, person, status)
				}
			}
			finds("a person who sees every project", rig.AsPerson(t, http.MethodGet, path, nil))
			rig.MakePrivate(t)
			finds("a reader of "+apitest.BrokerTestProject+" alone", rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil))
		})
	}
}

// TestAStatusCommentFoundByItsWordsKeepsItsPlaceBesideItsOldCopy holds a status comment that a person
// who sees every project finds by its words to its place while the release before's copy of it
// stands: the meaning arm passes over the copy, so the own-window read must not leave the comment to
// that arm. With no copy the comment names no passage; beside the copy it names its nearest one.
func TestAStatusCommentFoundByItsWordsKeepsItsPlaceBesideItsOldCopy(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: embedder})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Child in another status", nil)
	status := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+status, apitest.AngledVector(0.97, 3))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	graphs(t, rig.Database)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	namesABlock := func(when string, want bool) {
		t.Helper()
		response := rig.AsPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
		apitest.RequireTaken(t, "search comments by a word", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if len(answer.Results) != 1 || answer.Results[0].ID != status || answer.Degraded != "" {
			t.Fatalf("%s the search answers %+v, marked %q; want the status comment %s alone", when, answer.Results, answer.Degraded, status)
		}
		if named := answer.Results[0].BlockID != nil; named != want {
			t.Errorf("%s the status comment names a block: %t, want %t", when, named, want)
		}
	}
	namesABlock("with no copy", false)
	plantStatusCopy(t, rig.Database, embedder, status)
	namesABlock("beside the release before's copy", true)
}

// TestATotalCountsOnlyTheCommentsItsReaderCanPageTo holds the total and the reach of a search to the
// hits its reader is answered, for comments that meaning alone finds and for a status comment that
// the reader finds by the text it is shown, whether the count reads its index or the hits. The
// nearest comment stands in a project that one of the two readers may not read: it is in the total
// of the reader who is answered it, and changes no number of the other's.
func TestATotalCountsOnlyTheCommentsItsReaderCanPageTo(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: embedder})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	post := func(issue string) string {
		t.Helper()
		posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The keel needs fresh varnish."})
		apitest.RequireTaken(t, "post a comment", posted, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, posted).ID
	}
	open, closed := post(parent), post(hidden)
	status := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+open, apitest.AngledVector(0.95, 3))
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+closed, apitest.AngledVector(0.97, 4))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	graphs(t, rig.Database)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	read, err := searchkit.ServerSearchReadForTest(rig.Served.Server, t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read how the server searches: %v", err)
	}

	const path = "/api/v1/search/results?kind=comment&q=" + word
	counts := func(who string, search func() *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		slices.Sort(want)
		for _, form := range countForms(t) {
			counted := read
			counted.Missing |= form.missing
			rig.Served.SearchReadSettled.Store(&counted)
			response := search()
			apitest.RequireTaken(t, "search comments", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			api.ServerDetachedForTest(rig.Served).Wait()
			if shape := oneSearchRecord(t, rig.Database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
				t.Fatalf("%s: the search of %s ran as %q, so no arm over meaning_vectors answered it", form.name, who, shape)
			}
			var ids []string
			for _, hit := range answer.Results {
				ids = append(ids, hit.ID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, want) || answer.Total != len(want) || answer.Reachable != len(want) {
				t.Errorf("%s: %s is answered %v with total %d and reachable %d, want %v and both counts %d",
					form.name, who, ids, answer.Total, answer.Reachable, want, len(want))
			}
		}
	}
	counts("a person who sees every project", func() *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodGet, path, nil)
	}, open, closed, status)
	rig.MakePrivate(t)
	counts("a reader of "+apitest.BrokerTestProject+" alone", func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	}, open, status)
}
