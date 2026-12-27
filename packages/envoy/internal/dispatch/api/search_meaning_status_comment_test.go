package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheCommentArmKeepsAStatusCommentFromAReaderItHidesTextFrom holds the comment arm over
// meaning_vectors to leaving out a comment that Dispatch's status rule wrote where the reader may
// not see every project: its vector was made from its whole text, and the reader is shown the text
// without the issues it may not read, so the vector could answer for words the reader is not shown.
// A person's comment of the same text, which every reader of the issue reads whole, is found, so
// the arm ran for that reader. The control is a reader of every project, who finds both. Each holds
// where the slice is read exactly, where its graph is walked, and under a filter's count pass.
func TestTheCommentArmKeepsAStatusCommentFromAReaderItHidesTextFrom(t *testing.T) {
	t.Parallel()
	for _, walked := range []bool{false, true} {
		t.Run(map[bool]string{false: "read exactly", true: "walked"}[walked], func(t *testing.T) {
			t.Parallel()
			const words = "wibbleflorp"
			embedder := &fakeEmbedder{vectors: map[string][]float32{words: queryVector()}}
			residency := NewMeaningVectorResidency()
			rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder, meaningVectors: residency, forceMeaningVectorWalk: walked})
			parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
			hidden := rig.issue(t, privateTestProject, "Child moved to another status", nil)
			body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
			status := storeLegacyStatusComment(t, rig, parent, body)
			posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": body})
			requireTaken(t, "post the same text as a person", posted, http.StatusCreated)
			person := decodeBody[model.Comment](t, posted).ID
			rig.makePrivate(t)
			windowOwedOwners(t, rig.deps)
			for _, id := range []string{status, person} {
				embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+id, angledVector(0.95, 3))
			}
			processAllPending(t, rig.database, embedder)
			seedExec(t, rig.database, "record the vector fill done", `update meaning_vectors_fill set done = true`)
			graphs(t, rig.database)
			if walked {
				residency.Prewarm(t.Context(), rig.database, time.Minute)
			}
			drainSearchItems(t, t.Context(), rig.database)

			search := func(token string, query url.Values) []string {
				t.Helper()
				query.Set("q", words)
				query.Set("kind", "comment")
				path := "/api/v1/search/results?" + query.Encode()
				var response *httptest.ResponseRecorder
				if token == "" {
					response = rig.asPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.send(t, token, http.MethodGet, path, nil)
				}
				requireTaken(t, "search comments by meaning", response, http.StatusOK)
				answer := decodeBody[displaymodel.SearchResponse](t, response)
				if answer.Degraded != "" {
					t.Fatalf("the search %s answered degraded %q", path, answer.Degraded)
				}
				rig.served.detached.Wait()
				if shape := oneSearchRecord(t, rig.database, "id = $1::uuid", answer.SearchID).Shape; !strings.HasSuffix(shape, searchShapeVectors) {
					t.Fatalf("the search %s ran as %q, so no arm over meaning_vectors answered it", path, shape)
				}
				var ids []string
				for _, result := range answer.Results {
					ids = append(ids, result.ID)
				}
				slices.Sort(ids)
				return ids
			}
			both := []string{status, person}
			slices.Sort(both)
			for _, filter := range []url.Values{{}, {"status": {"triage"}}} {
				if got := search("", maps.Clone(filter)); !slices.Equal(got, both) {
					t.Errorf("control: a reader of every project finds %v under %v, want both comments %v", got, filter, both)
				}
				if got := search(scopedToken, maps.Clone(filter)); !slices.Equal(got, []string{person}) {
					t.Errorf("a reader of %s alone finds %v under %v, want the person's comment %s without the status comment %s",
						brokerTestProject, got, filter, person, status)
				}
			}
		})
	}
}
