package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// shrinkSeen is the meaning_vectors_shrink_seen rows of f's database, each as
// "<partition> <kind> <owner_id> <removed>", in order.
func (f rebuildWantFixture) shrinkSeen(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.Pool.Query(context.Background(), `select partition || ' ' || kind || ' ' || owner_id || ' ' || removed
		from meaning_vectors_shrink_seen order by owner_id, removed`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seen []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return seen
}

// copiesOf is the copies of the document owner in LABL's partition.
func (f rebuildWantFixture) copiesOf(t *testing.T, owner string) int {
	t.Helper()
	var n int
	if err := f.db.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestASurvivingOwnersShrinkIsObservedAndCountsNothing holds the statement-level delete's
// observation of an owner still of its partition (migration 20261221014950): one statement that
// writes a document's windows as refs.windowsStatement does - deleting the windows the new set lacks
// and upserting the rest in one data-modifying statement - writes one meaning_vectors_shrink_seen row
// where the document's net shrink is MeaningVectorShrinkObservedCopies or more, and nothing else: no
// removal is counted toward a rebuild.
//   - A rewrite that reissues every block id of a 40-window document nets 0 and records nothing. Its
//     control: the statement did delete the 40 old windows' copies, a raw delete count of 40 that
//     would have recorded a row.
//   - Removing a 15-window section and rewording 5 windows in place records exactly one row, with
//     removed 15.
//   - Deleting one window each of 15 surviving documents records nothing: each owner's shrink is 1,
//     the control that the observation groups by owner rather than totals the statement.
//
// In each case the partition's counted copies (meaning_vectors_hidden_since_rebuild) stay 0.
func TestASurvivingOwnersShrinkIsObservedAndCountsNothing(t *testing.T) {
	t.Parallel()
	t.Run("a 40-window rewrite under fresh block ids", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, 40)
		document := f.documents[0]
		if n := f.copiesOf(t, document); n != 40 {
			t.Fatalf("the document holds %d copies before the rewrite, want 40", n)
		}
		execFixture(t, context.Background(), f.db, "rewrite the document under fresh block ids", `with dropped as (
				delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 returning 1
			)
			select embeddings_enqueue_window('document_block', $1 || '#n' || g, 'new text ' || g, array['n' || g])
			  from generate_series(1, 40) g`, document)
		if seen := f.shrinkSeen(t); len(seen) != 0 {
			t.Errorf("the rewrite under fresh block ids recorded %v, want nothing", seen)
		}
		if n := f.copiesOf(t, document); n != 0 || 40 < MeaningVectorShrinkObservedCopies {
			t.Errorf("control: the rewrite left %d of the 40 old copies (want 0), a raw delete count of 40 against the observation's %d", n, MeaningVectorShrinkObservedCopies)
		}
		if n := f.hidden(t); n != 0 {
			t.Errorf("the rewrite counted %d copies toward a rebuild, want 0", n)
		}
	})
	t.Run("a 15-window section removed", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, 40)
		document := f.documents[0]
		execFixture(t, context.Background(), f.db, "remove a 15-window section and reword 5 windows", `with dropped as (
				delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1
				   and split_part(id, '#', 2) in (select 'b' || g from generate_series(1, 15) g) returning 1
			)
			select embeddings_enqueue_window('document_block', $1 || '#b' || g, 'reworded ' || g, array['b' || g])
			  from generate_series(16, 20) g`, document)
		want := []string{fmt.Sprintf("LABL document_block %s 15", document)}
		if seen := f.shrinkSeen(t); strings.Join(seen, "|") != strings.Join(want, "|") {
			t.Errorf("removing a 15-window section recorded %v, want %v", seen, want)
		}
		if n := f.hidden(t); n != 0 {
			t.Errorf("the section's removal counted %d copies toward a rebuild, want 0", n)
		}
	})
	t.Run("control: one window each of 15 surviving documents", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2)
		execFixture(t, context.Background(), f.db, "delete one window of each document", `delete from embeddings where kind = 'document_block' and id like '%#b1'`)
		if seen := f.shrinkSeen(t); len(seen) != 0 {
			t.Errorf("deleting one window each of 15 documents recorded %v, want nothing", seen)
		}
		var copies int
		if err := f.db.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'document_block'`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		if copies != 15 {
			t.Errorf("the statement left %d document copies, want 15: one of each document's two deleted", copies)
		}
	})
}

// TestTheShrinkObservationIsOneNumber holds MeaningVectorShrinkObservedCopies to the SQL that applies
// it (migration 20261221014950's meaning_vectors_embedding_delete_stmt), which compares it twice:
// first with the copies the statement deleted, so a smaller removal computes no net shrink, then
// with the net shrink. A change to the constant without both lines, or to one line alone, fails
// here.
func TestTheShrinkObservationIsOneNumber(t *testing.T) {
	t.Parallel()
	var text string
	for _, migration := range shippedMigrations(t) {
		if migration.Version == 20261221014950 {
			text = migration.SQL
		}
	}
	if text == "" {
		t.Fatal("no migration 20261221014950")
	}
	for _, observed := range []string{
		fmt.Sprintf("elsif r.copies >= %d then", MeaningVectorShrinkObservedCopies),
		fmt.Sprintf("if v_net >= %d then", MeaningVectorShrinkObservedCopies),
	} {
		if got := strings.Count(text, observed); got != 1 {
			t.Errorf("migration 20261221014950 holds %q %d times, want once", observed, got)
		}
	}
}

// TestTheShrinkSweepKeepsThirtyDays holds SweepMeaningVectorShrinkSeen to
// MeaningVectorShrinkRetentionDays: a row seen 31 days ago is deleted and one seen 29 days ago
// stays. The control is the same rows with the sweep not run: both stay.
func TestTheShrinkSweepKeepsThirtyDays(t *testing.T) {
	t.Parallel()
	for _, sweep := range []bool{true, false} {
		name := "the sweep run"
		if !sweep {
			name = "control: the sweep not run"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			execFixture(t, ctx, db, "seed two observations", `insert into meaning_vectors_shrink_seen (partition, kind, owner_id, removed, xid, seen_at)
				values ('LABL', 'document_block', 'old', 12, pg_current_xact_id(), now() - interval '31 days'),
				       ('LABL', 'document_block', 'recent', 12, pg_current_xact_id(), now() - interval '29 days')`)
			if sweep {
				deleted, err := SweepMeaningVectorShrinkSeen(ctx, db.Pool)
				if err != nil {
					t.Fatal(err)
				}
				if deleted != 1 {
					t.Errorf("the sweep deleted %d rows, want 1", deleted)
				}
			}
			var left string
			if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(owner_id, ',' order by owner_id), '') from meaning_vectors_shrink_seen`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			want := map[bool]string{true: "recent", false: "old,recent"}[sweep]
			if left != want {
				t.Errorf("after the sweep (run: %t) the observations left are %q, want %q", sweep, left, want)
			}
		})
	}
}
