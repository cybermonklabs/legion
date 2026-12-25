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
// meaning forms, whose issue, ask and message arms read every project exactly from embeddings and
// whose documents and comments take the meaning of their own windows, named by their shape alone
// (runMeaningSearch adds +vectors exactly where its meaning queue runs) and marked nothing - for a
// small project and for a large one whose graphs the database records as read by another process's
// pass. The world's comment and document share no word with the query, so that statement finds
// neither.
//
// With the arms off only the read side goes dark: in each off case a hiding write still deletes its
// owner's copies in its own transaction, a hide of 100 copies from one partition still writes the
// partition's rebuild want, and the maintenance pass's stale-copy sweep still deletes a stale copy.
// So a partition is current when the arms are turned on.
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
				// The database records the large project's graphs as read, by another process's pass.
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

// armsOffWritesCarryOn holds, on w's server with the arms off, the three writes that keep a partition
// current: a hiding write's delete of its owner's copies, a hide of 100 copies' rebuild want, and
// the maintenance pass's stale-copy sweep.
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
	// A hiding write: the comment soft-deleted through its route.
	if n := copiesOf(w.comment); n == 0 {
		t.Fatal("the comment has no copy before its delete, so the hide reads nothing")
	}
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+w.comment, nil, "alice")
	if n := copiesOf(w.comment); n != 0 {
		t.Errorf("with the arms off the comment's delete left %d copies in %s, want none", n, w.project)
	}
	// A hide of 100 copies from a partition the index upkeep holds.
	var table string
	if err := w.database.Pool.QueryRow(ctx, `select 'public.' || meaning_vectors_partition_name($1)`, w.project).Scan(&table); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.database, "hold the partition in the index upkeep", `insert into index_upkeep_tables (table_name, first_seen_option_off) values ($1, false)`, table)
	large := w.hiddenComment(t, 100)
	wantsBefore := count(`select count(*) from index_upkeep_wants where table_name = $1`, table)
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+large, nil, "alice")
	if n := copiesOf(large); n != 0 {
		t.Errorf("with the arms off the delete of a comment of 100 windows left %d copies, want none", n)
	}
	if wants := count(`select count(*) from index_upkeep_wants where table_name = $1`, table); wants != wantsBefore+1 {
		t.Errorf("with the arms off the hide of 100 copies left %d want rows of %s, want %d", wants, table, wantsBefore+1)
	}
	// A stale copy: a copy whose source window no longer exists, as an earlier release left one.
	const stale = "5c5c5c5c-5c5c-45c5-85c5-5c5c5c5c5c5c"
	seedExec(t, w.database, "plant a stale copy", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, $2 || '#b1', $2, author_kind, model, embedding from meaning_vectors
		 where project_key = $1 and kind = 'document_block' limit 1`, w.project, stale)
	if n := copiesOf(stale); n != 1 {
		t.Fatalf("the planted stale copy stands %d times, want once", n)
	}
	// An observation past its 30 days, which the same pass deletes, and one within them, which stays.
	seedExec(t, w.database, "seed two shrink observations", `insert into meaning_vectors_shrink_seen (partition, kind, owner_id, removed, xid, seen_at)
		values ($1, 'document_block', 'old', 12, pg_current_xact_id(), now() - interval '31 days'),
		       ($1, 'document_block', 'recent', 12, pg_current_xact_id(), now() - interval '29 days')`, w.project)
	maintenancePass(ctx, w.database.Pool, nil)
	if n := copiesOf(stale); n != 0 {
		t.Errorf("with the arms off the maintenance pass left the stale copy (%d), want it deleted", n)
	}
	var observations string
	if err := w.database.Pool.QueryRow(ctx, `select coalesce(string_agg(owner_id, ',' order by owner_id), '') from meaning_vectors_shrink_seen
		where owner_id in ('old', 'recent')`).Scan(&observations); err != nil {
		t.Fatal(err)
	}
	if observations != "recent" {
		t.Errorf("after the maintenance pass the seeded observations left are %q, want recent alone", observations)
	}
}
