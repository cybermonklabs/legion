package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAStatusCommentHasNoCopyInTheMeaningVectors holds meaning_vectors to no copy of a comment that
// Dispatch's status rule wrote (meaning_vectors_owner): its vector is made from its whole text, and a
// reader is shown the text without the issues it may not read, so a copy could answer for words the
// reader is not shown, and in the partition's graph it could change which other comments that
// reader's walk finds. Its window keeps its vector in embeddings. A person's comment of the same
// text has its copy, and a search by meaning finds it alone, for a reader of its project and for a
// person who sees every project.
func TestAStatusCommentHasNoCopyInTheMeaningVectors(t *testing.T) {
	t.Parallel()
	const words = "wibbleflorp"
	embedder := &fakeEmbedder{vectors: map[string][]float32{words: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectorArms: true})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child moved to another status", nil)
	body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
	status := storeLegacyStatusComment(t, rig, parent, body)
	posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": body})
	requireTaken(t, "post the same text as a person", posted, http.StatusCreated)
	person := decodeBody[model.Comment](t, posted).ID
	windowOwedOwners(t, rig.deps)
	for _, id := range []string{status, person} {
		embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+id, angledVector(0.95, 3))
	}
	processAllPending(t, rig.database, embedder)
	owners := func(from string) []string {
		t.Helper()
		var ids []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct split_part(split_part(id, '#', 1), '/', 2) order by split_part(split_part(id, '#', 1), '/', 2)), '{}')
			from `+from+` where kind = 'comment_block' and embedding is not null`).Scan(&ids); err != nil {
			t.Fatalf("read the comments with a vector in %s: %v", from, err)
		}
		return ids
	}
	both := []string{status, person}
	slices.Sort(both)
	if got := owners("embeddings"); !slices.Equal(got, both) {
		t.Fatalf("control: embeddings holds vectors of %v, want both comments %v", got, both)
	}
	if got := owners("meaning_vectors"); !slices.Equal(got, []string{person}) {
		t.Errorf("meaning_vectors holds copies of %v as they are written, want the person's comment %s alone", got, person)
	}
	seedExec(t, rig.database, "start the vector fill at the first row", `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, backup_ref = 'test'`)
	for done := false; !done; {
		batch, err := rig.database.FillMeaningVectorsBatch(t.Context())
		if err != nil {
			t.Fatalf("fill the meaning vectors: %v", err)
		}
		done = batch.Done
	}
	if got := owners("meaning_vectors"); !slices.Equal(got, []string{person}) {
		t.Errorf("the fill leaves meaning_vectors with copies of %v, want the person's comment %s alone", got, person)
	}
	graphs(t, rig.database)
	drainSearchItems(t, t.Context(), rig.database)

	const path = "/api/v1/search/results?kind=comment&q=" + words
	finds := func(who string, response *httptest.ResponseRecorder) {
		t.Helper()
		requireTaken(t, "search comments by meaning", response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		rig.served.detached.Wait()
		if shape := oneSearchRecord(t, rig.database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchShapeVectors) {
			t.Fatalf("the search of %s ran as %q, so no arm over meaning_vectors answered it", who, shape)
		}
		if len(answer.Results) != 1 || answer.Results[0].ID != person {
			t.Errorf("%s finds %+v, want the person's comment %s alone", who, answer.Results, person)
		}
	}
	finds("a person who sees every project", rig.asPerson(t, http.MethodGet, path, nil))
	rig.makePrivate(t)
	finds("a reader of "+brokerTestProject+" alone", rig.send(t, scopedToken, http.MethodGet, path, nil))
}

// plantStatusCopy copies the status comment's windows into meaning_vectors, as the trigger of the
// release before copied every comment's.
func plantStatusCopy(t *testing.T, database *store.Store, status string) {
	t.Helper()
	seedExec(t, database, "the release before's copy of the status comment", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select i.project_key, e.kind, e.id, c.id::text, c.author ->> 'kind', e.model, e.embedding::halfvec(1536)
		  from comments c
		  join issues i on i.key = c.issue_key
		  join embeddings e on e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || c.id::text and e.embedding is not null
		 where c.id = $1::uuid`, status)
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
		items            []meaningItemKind
	}{
		{"read exactly", false, false, []meaningItemKind{meaningExactItem}},
		{"walked", true, false, []meaningItemKind{meaningWalkItem}},
		{"counted and read by its codes", true, true, []meaningItemKind{meaningPassItem, meaningCodeItem}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			embedder := &fakeEmbedder{vectors: map[string][]float32{words: queryVector()}}
			rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectorArms: true, forceMeaningVectorWalk: form.walked})
			var mu sync.Mutex
			var ran []meaningItemKind
			rig.served.beforeMeaningItem = func(_ context.Context, item meaningItemSeen) []string {
				mu.Lock()
				defer mu.Unlock()
				ran = append(ran, item.kind)
				return nil
			}
			bound := sharedWaitBound(t)
			rig.served.searchBound = bound
			rig.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
				budget.allowance = bound
				return budget
			}
			parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
			hidden := rig.issue(t, privateTestProject, "Child moved to another status", nil)
			status := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n- "+hidden+" moved from `triage` to `done` (`include_children`)")
			posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "The keel needs fresh varnish."})
			requireTaken(t, "post a person's comment", posted, http.StatusCreated)
			person := decodeBody[model.Comment](t, posted).ID
			windowOwedOwners(t, rig.deps)
			embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+status, angledVector(0.97, 3))
			embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+person, angledVector(0.9, 4))
			processAllPending(t, rig.database, embedder)
			graphs(t, rig.database)
			plantStatusCopy(t, rig.database, status)
			markMeaningVectorGraphsResident(t, rig.database)
			drainSearchItems(t, t.Context(), rig.database)

			path := "/api/v1/search/results?kind=comment&q=" + words
			if form.filtered {
				var parentStatus string
				if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, parent).Scan(&parentStatus); err != nil {
					t.Fatalf("read the parent's status: %v", err)
				}
				path += "&status=" + parentStatus
			}
			finds := func(who string, response *httptest.ResponseRecorder) {
				t.Helper()
				requireTaken(t, "search comments by meaning", response, http.StatusOK)
				answer := decodeBody[displaymodel.SearchResponse](t, response)
				rig.served.detached.Wait()
				mu.Lock()
				items := ran
				ran = nil
				mu.Unlock()
				for _, kind := range form.items {
					if !slices.Contains(items, kind) {
						t.Fatalf("the search of %s ran no %s item, so it does not read what this holds", who, meaningItemMarker[kind])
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
			finds("a person who sees every project", rig.asPerson(t, http.MethodGet, path, nil))
			rig.makePrivate(t)
			finds("a reader of "+brokerTestProject+" alone", rig.send(t, scopedToken, http.MethodGet, path, nil))
		})
	}
}

// TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow holds a status comment that a person who sees
// every project finds by its words to the block of its own nearest window.
func TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	child := rig.issue(t, brokerTestProject, "Child in another status", nil)
	status := storeLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	windowOwedOwners(t, rig.deps)
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+status, angledVector(0.97, 3))
	processAllPending(t, rig.database, embedder)
	drainSearchItems(t, t.Context(), rig.database)
	response := rig.asPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
	requireTaken(t, "search comments by a word", response, http.StatusOK)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if len(answer.Results) != 1 || answer.Results[0].ID != status || answer.Degraded != "" {
		t.Fatalf("the search answers %+v, marked %q; want the status comment %s alone", answer.Results, answer.Degraded, status)
	}
	if answer.Results[0].BlockID == nil {
		t.Errorf("the status comment names no block, so its own window was not read")
	}
}

// TestAStatusCommentFoundByItsWordsKeepsItsOwnWindowBesideItsOldCopy holds a status comment that a
// person who sees every project finds by its words to the block of its own nearest window while the
// release before's copy of it stands: the meaning arm passes over the copy, so the own-window read
// must not leave the comment to that arm.
func TestAStatusCommentFoundByItsWordsKeepsItsOwnWindowBesideItsOldCopy(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectorArms: true})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	child := rig.issue(t, brokerTestProject, "Child in another status", nil)
	status := storeLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	windowOwedOwners(t, rig.deps)
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+status, angledVector(0.97, 3))
	processAllPending(t, rig.database, embedder)
	graphs(t, rig.database)
	drainSearchItems(t, t.Context(), rig.database)
	namesABlock := func(when string) {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
		requireTaken(t, "search comments by a word", response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if len(answer.Results) != 1 || answer.Results[0].ID != status || answer.Degraded != "" {
			t.Fatalf("%s the search answers %+v, marked %q; want the status comment %s alone", when, answer.Results, answer.Degraded, status)
		}
		if answer.Results[0].BlockID == nil {
			t.Errorf("%s the status comment names no block, so its own window was not read", when)
		}
	}
	namesABlock("control: with no copy")
	plantStatusCopy(t, rig.database, status)
	namesABlock("beside the release before's copy")
}

func TestASystemCommentThatIsNoStatusCommentIsScoredAsAPersonsIs(t *testing.T) {
	t.Parallel()
	const word = "moved"
	hit := func(author model.Actor) displaymodel.SearchResult {
		t.Helper()
		embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
		rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectorArms: true})
		id := storeCommentOf(t, rig, rig.issue(t, brokerTestProject, "Parent of a comment", nil), author, "The keel moved.")
		windowOwedOwners(t, rig.deps)
		embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+id, angledVector(0.9, 3))
		processAllPending(t, rig.database, embedder)
		graphs(t, rig.database)
		drainSearchItems(t, t.Context(), rig.database)
		response := rig.asPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
		requireTaken(t, "search comments by a word", response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		rig.served.detached.Wait()
		if shape := oneSearchRecord(t, rig.database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchShapeVectors) {
			t.Fatalf("the search ran as %q, so no arm over meaning_vectors answered it", shape)
		}
		if len(answer.Results) != 1 || answer.Results[0].ID != id || answer.Degraded != "" {
			t.Fatalf("the search answers %+v, marked %q; want the comment %s of %+v alone", answer.Results, answer.Degraded, id, author)
		}
		return answer.Results[0]
	}
	person, bot := hit(model.BrowserActor("alice")), hit(model.Actor{Kind: "system", ID: "merge-bot"})
	if bot.Rank != person.Rank {
		t.Errorf("a comment of the merge bot has the rank %v and the same comment of a person %v, want one rank: its window counts once", bot.Rank, person.Rank)
	}
}

// TestATotalCountsOnlyTheCommentsItsReaderCanPageTo holds the total and the reach of a search to the
// hits its reader is answered, for comments that meaning alone finds and for a status comment that
// the reader finds by the text it is shown, whether the count reads its index or the hits. The
// nearest comment stands in a project that one of the two readers may not read: it is in the total
// of the reader who is answered it, and changes no number of the other's.
func TestATotalCountsOnlyTheCommentsItsReaderCanPageTo(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectorArms: true})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	post := func(issue string) string {
		t.Helper()
		posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The keel needs fresh varnish."})
		requireTaken(t, "post a comment", posted, http.StatusCreated)
		return decodeBody[model.Comment](t, posted).ID
	}
	open, closed := post(parent), post(hidden)
	status := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	windowOwedOwners(t, rig.deps)
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+open, angledVector(0.95, 3))
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+closed, angledVector(0.97, 4))
	processAllPending(t, rig.database, embedder)
	graphs(t, rig.database)
	drainSearchItems(t, t.Context(), rig.database)
	read, err := rig.served.searchRead(t.Context(), rig.database.Pool)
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
			rig.served.searchReadSettled.Store(&counted)
			response := search()
			requireTaken(t, "search comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			rig.served.detached.Wait()
			if shape := oneSearchRecord(t, rig.database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchShapeVectors) {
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
		return rig.asPerson(t, http.MethodGet, path, nil)
	}, open, closed, status)
	rig.makePrivate(t)
	counts("a reader of "+brokerTestProject+" alone", func() *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodGet, path, nil)
	}, open, status)
}
