package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectors: NewMeaningVectorResidency()})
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

// TestATotalCountsOnlyTheCommentsItsReaderCanPageTo holds the total and the reach of a search to the
// hits its reader is answered, for comments that meaning alone finds and for a status comment that
// the reader finds by the text it is shown, whether the count reads its index or the hits. The
// nearest comment stands in a project that one of the two readers may not read: it is in the total
// of the reader who is answered it, and changes no number of the other's.
func TestATotalCountsOnlyTheCommentsItsReaderCanPageTo(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectors: NewMeaningVectorResidency()})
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
