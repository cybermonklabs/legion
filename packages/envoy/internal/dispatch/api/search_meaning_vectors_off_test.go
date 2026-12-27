package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"
)

// TestTheArmsSettingOffDarkensTheReadSideAlone holds DISPATCH_MEANING_VECTOR_ARMS, which hands the
// server no residency when off (cmd/dispatch's appContextOptions): a server with no residency sends,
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
// The control is the same search on a server with the residency (the setting on): its queue reads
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
			var residency *MeaningVectorResidency
			if row.arms {
				residency = NewMeaningVectorResidency()
			}
			w := buildVectorArmWorld(t, row.project, testServerOptions{meaningVectorExactWindows: row.bound}, residency)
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
	maintenancePass(ctx, w.database.Pool, nil)
	if n := copiesOf(stale); n != 0 {
		t.Errorf("with the arms off the maintenance pass left the stale copy (%d), want it deleted", n)
	}
}
