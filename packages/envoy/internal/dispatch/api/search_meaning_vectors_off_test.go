package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestTheArmsSettingOffDarkensTheReadSideAlone holds DISPATCH_MEANING_VECTOR_ARMS off
// (Deps.MeaningVectorArms), on a server that holds its residency as every deployment does: it sends,
// for a search of documents and comments, the statement main sent before the arms - the set's own
// meaning forms, whose issue, ask and message arms walk the graphs of embeddings and whose documents
// and comments take the meaning of their own windows, named by their shape alone (runMeaningSearch
// adds +vectors exactly where its meaning queue runs) and marked nothing - for a small project and
// for a large one whose graphs the database records as read by another process's pass. The world's
// comment and document share no word with the query, so that statement finds neither.
//
// With the arms off only the read side goes dark: in each off case a hiding write still deletes its
// owner's copies in its own transaction, and the maintenance pass's stale-copy sweep still deletes a
// stale copy. So a partition is current when the arms are turned on.
//
// The control is the same search on a server with the setting on: its queue reads
// the small project exactly and walks the large one's graphs, recorded read, names +vectors, and
// finds the comment and the document by meaning alone. It shows the switch took effect while the
// writes carried on.
func TestTheArmsSettingOffDarkensTheReadSideAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		arms          bool
		bound         int64
	}{
		{"off, a small project", "VOFS", false, 0},
		{"off, a large project", "VOFL", false, -1},
		{"control: on, a small project", "VONS", true, 0},
		{"control: on, a large project", "VONL", true, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := buildVectorArmWorld(t, row.project, testServerOptions{meaningVectorExactWindows: row.bound}, NewMeaningVectorResidency())
			w.served.deps.MeaningVectorArms = row.arms
			graphs(t, w.database)
			ctx := context.Background()
			if row.bound < 0 {
				NewMeaningVectorResidency().Prewarm(ctx, w.database, time.Minute)
				if resident := residentProjects(t, w.database); !slices.Contains(resident, row.project) {
					t.Fatalf("the other process's pass records %v resident, without %s", resident, row.project)
				}
				if row.arms {
					w.prewarm(t, row.project)
				}
			}
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			comments, documents, shape, degraded := w.meaningMarked(t, target)
			if row.arms {
				if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
					shape != searchShapeMeaningScoped+searchShapeVectors || degraded != "" {
					t.Fatalf("control: with the arms on the search answered the comments %v and documents %v with shape %q marked %q; want both by meaning, %q, unmarked",
						comments, documents, shape, degraded, searchShapeMeaningScoped+searchShapeVectors)
				}
				return
			}
			if len(comments) != 0 || len(documents) != 0 || shape != searchShapeMeaningScoped || degraded != "" {
				t.Errorf("with the arms off the search answered the comments %v and documents %v with shape %q marked %q; want main's statement: none, %q, unmarked",
					comments, documents, shape, degraded, searchShapeMeaningScoped)
			}
			armsOffWritesCarryOn(t, w)
		})
	}
}

// TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone holds meaningVectorArmsHeader on a
// server that holds its residency, whose fill is done and whose DISPATCH_MEANING_VECTOR_ARMS is off.
// A search without the header, one at a past time that sends it, and the related-item check with its
// leg to other projects, sent it too, read no slice of meaning_vectors. A search of the present that
// sends it does, names its shape +vectors and finds the readable document that shares no word with
// the query.
//
// Rows of PRIV hold the vectors nearest the query. The reader who may not open PRIV is answered none
// of them, nor is a slice of PRIV read; the control is the same search by a reader who may, whom it
// answers one first. The control of the related-item check is the same check with the setting on.
// Every slice is within its kind's exact-read bound, so no search needs a graph recorded warm.
func TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone(t *testing.T) {
	t.Parallel()
	w := newHiddenTwinWorld(t, "the setting off", hiddenRowsArmsOff)
	seedExec(t, w.database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	graphs(t, w.database)
	w.meaning, w.served.beforeMeaningItem = hiddenRowsExactSlices, w.sawItem
	w.served.deps.MeaningVectors, w.served.deps.MeaningVectorArms = NewMeaningVectorResidency(), true
	hiddenRowsMeaningBounds(t, w)
	w.addRowsOfAnotherProject(t)
	w.settle(t)
	w.requireAddedVectors(t, false)
	drainSearchItems(t, t.Context(), w.database)
	safeHorizon(t, w.served)
	cut := databaseCut(t, w.database)
	fillTextVersionsPast(t, w.database, cut)

	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	const related = "/api/v1/projects/HOME/related"
	w.relatedAnswer(t, http.MethodPost, related, check, hiddenRowsReader)
	w.served.deps.MeaningVectorArms = false

	send := func(t *testing.T, method, target string, body any, reader, header string) (*httptest.ResponseRecorder, map[string]bool) {
		t.Helper()
		request := newDispatchRequest(t, method, target, body, reader)
		if header != "" {
			request.Header.Set(meaningVectorArmsHeader, header)
		}
		w.takeRead()
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		return wantStatus(t, method+" "+target+" as "+reader, response, http.StatusOK), w.takeRead()
	}
	search := func(t *testing.T, target, reader, header string) (named []string, shape string, read map[string]bool) {
		t.Helper()
		response, read := send(t, http.MethodGet, target, nil, reader, header)
		var results []displaymodel.SearchResult
		if strings.HasPrefix(target, "/api/v2/") {
			results = decodeBody[searchResultsV2](t, response).Items
		} else {
			results = decodeBody[displaymodel.SearchResponse](t, response).Results
		}
		for _, result := range results {
			named = append(named, result.Kind+" "+result.ID)
		}
		w.served.detached.Wait()
		return named, oneSearchRecord(t, w.database, "id = $1::uuid", searchIDOf(t, target, response)).Shape, read
	}
	query := fmt.Sprintf("?q=%s&limit=%d", hiddenRowsMeaningQuery, searchMaxLimit)
	present := "/api/v1/search/results" + query
	document := "document " + w.base.document
	for _, row := range []struct {
		name, target, header string
		vectors              bool
	}{
		{"no header", present, "", false},
		{"another value", present, "off", false},
		{"the header", present, "on", true},
		{"the header on the older route", "/api/v1/search" + query, "on", true},
		{"the header on the v2 route", "/api/v2/search-results" + query, "on", true},
		{"the header at a past time", withAsOf(t, present, cut), "on", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			named, shape, read := search(t, row.target, hiddenRowsReader, row.header)
			if got := strings.HasSuffix(shape, searchShapeVectors); got != row.vectors || (len(read) > 0) != row.vectors || slices.Contains(named, document) != row.vectors {
				t.Errorf("the search ran the shape %q, read the slices %v and answered %s; want the vector arms run: %t",
					shape, read, w.labelled(named), row.vectors)
			}
			if len(named) == 0 {
				t.Error("the search answered nothing, so it shows no hidden row left out")
			}
			for _, item := range named {
				if w.hidden[hiddenRowsReader][item] {
					t.Errorf("the search answered %s, which %s may not read", w.label(item), hiddenRowsReader)
				}
			}
			for slice := range read {
				if strings.HasSuffix(slice, " of PRIV") {
					t.Errorf("the search read the slice %s, whose project %s may not open", slice, hiddenRowsReader)
				}
			}
		})
	}
	t.Run("control: the header from a reader of PRIV", func(t *testing.T) {
		named, shape, _ := search(t, present, hiddenRowsScopedReader, "on")
		if !strings.HasSuffix(shape, searchShapeVectors) || len(named) == 0 || !w.hidden[hiddenRowsReader][named[0]] {
			t.Errorf("the search ran the shape %q and answered %s; want one ending in %s and a row of PRIV first", shape, w.labelled(named), searchShapeVectors)
		}
	})
	t.Run("the related-item check and its leg to other projects", func(t *testing.T) {
		response, read := send(t, http.MethodPost, related, check, hiddenRowsReader, "on")
		offered := decodeBody[displaymodel.Suggestions](t, response)
		if len(read) != 0 {
			t.Errorf("the check read the slices %v of meaning_vectors, want none", read)
		}
		if offered.Search != relatedMeaningAndKeywords || len(offered.Related) == 0 || len(offered.OtherProjects) == 0 {
			t.Errorf("the check searched by %s and offers %d related items and %d questions of other projects, want both by meaning and keywords",
				offered.Search, len(offered.Related), len(offered.OtherProjects))
		}
	})
	t.Run("the header before the fill is done", func(t *testing.T) {
		seedExec(t, w.database, "the meaning vector fill not done", `update meaning_vectors_fill set done = false`)
		w.served.meaningVectorsFill.last.Store(int32(fillNotDone))
		w.served.meaningVectorsFill.rereadAt.Store(0)
		if _, shape, read := search(t, present, hiddenRowsReader, "on"); strings.HasSuffix(shape, searchShapeVectors) || len(read) != 0 {
			t.Errorf("the search ran the shape %q and read the slices %v, want main's statement", shape, read)
		}
	})
}

func armsOffWritesCarryOn(t *testing.T, w *vectorArmWorld) {
	t.Helper()
	ctx := context.Background()
	count := func(sql string, arguments ...any) int {
		t.Helper()
		var n int
		if err := w.database.Pool.QueryRow(ctx, sql, arguments...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	copiesOf := func(owner string) int {
		t.Helper()
		return count(`select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, w.project, owner)
	}
	if n := copiesOf(w.comment); n == 0 {
		t.Fatal("the comment has no copy before its delete, so the hide reads nothing")
	}
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+w.comment, nil, "alice")
	if n := copiesOf(w.comment); n != 0 {
		t.Errorf("with the arms off the comment's delete left %d copies in %s, want none", n, w.project)
	}
	const stale = "5c5c5c5c-5c5c-45c5-85c5-5c5c5c5c5c5c"
	seedExec(t, w.database, "plant a stale copy", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, $2 || '#b1', $2, author_kind, model, embedding from meaning_vectors
		 where project_key = $1 and kind = 'document_block' limit 1`, w.project, stale)
	if n := copiesOf(stale); n != 1 {
		t.Fatalf("the planted stale copy stands %d times, want once", n)
	}
	maintenancePass(ctx, w.database.Pool)
	if n := copiesOf(stale); n != 0 {
		t.Errorf("with the arms off the maintenance pass left the stale copy (%d), want it deleted", n)
	}
}
