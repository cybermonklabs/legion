package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// TestMeaningVectorFillProgressAtMovesWithEveryChangeOfTheFill holds
// meaning_vectors_fill.progress_at to the database's time of the fill's last change, whichever
// path writes the row: each statement that moves the cursor (kind, id), finishes the fill (done),
// or pauses or resumes it (paused) sets it to a time inside that statement, a batch of
// meaning_vectors_fill_batch through FillMeaningVectorsBatch and an operator's UPDATE alike, and
// an insert of the row takes the time of the insert. A statement that changes none of those four
// columns leaves it as it was: backup_ref or requires_backup alone, a pause of a paused fill, a
// batch of a paused or finished fill, and an UPDATE that writes each of the four with the value it
// holds.
//
// Negative controls: on a schema without the column the first read of progress_at fails; a trigger
// that sets the time on every update, or on every update that names one of the four columns, fails
// the rows that change none of them; a trigger that leaves one of the four out fails the row that
// changes it alone (the batch that moves id alone, the batch that sets done alone, the pause and the
// resume).
func TestMeaningVectorFillProgressAtMovesWithEveryChangeOfTheFill(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	clock := func() time.Time {
		t.Helper()
		var now time.Time
		if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now
	}
	progressAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := db.Pool.QueryRow(ctx, `select progress_at from meaning_vectors_fill`).Scan(&at); err != nil {
			t.Fatalf("read the fill's progress_at: %v", err)
		}
		return at
	}
	last := progressAt()
	moves := func(what string, act func()) {
		t.Helper()
		before := clock()
		act()
		after := clock()
		at := progressAt()
		if at.Before(before) || at.After(after) || !at.After(last) {
			t.Fatalf("after %s progress_at reads %s, want a time inside the change, from %s to %s, and after the last change's %s",
				what, at.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
		}
		last = at
	}
	stays := func(what string, act func()) {
		t.Helper()
		act()
		if at := progressAt(); !at.Equal(last) {
			t.Fatalf("after %s, which changes none of kind, id, done and paused, progress_at reads %s, want the last change's %s",
				what, at.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
		}
	}
	batch := func() MeaningVectorsFillBatchResult {
		t.Helper()
		result, err := db.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill batch: %v", err)
		}
		return result
	}

	// LABL-1's embedding, with no copy, so that the fill's batch over issues has one to write.
	exec(`alter table embeddings disable trigger meaning_vectors_insert`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`alter table embeddings enable trigger meaning_vectors_insert`)

	moves("the fill set back to its start, paused for a backup", func() {
		exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, backup_ref = null`)
	})
	stays("the backup recorded alone", func() { exec(`update meaning_vectors_fill set backup_ref = 'test backup'`) })
	stays("a pause of the paused fill", func() { exec(`update meaning_vectors_fill set paused = true`) })
	// The server's fill pass calls the batch every 60 to 66 seconds while the fill is paused, and
	// meaning_vectors_fill_batch returns early for a paused fill: it locks the row and writes nothing.
	// LABL-1's copy is still owed, so each call below is that early return and not a batch that found
	// nothing to copy; the batches after the resume, the control, copy it and move progress_at.
	stays("batches of the paused fill, through the store and by the function itself", func() {
		for range 3 {
			if _, err := db.FillMeaningVectorsBatch(ctx); !errors.Is(err, ErrMeaningVectorsFillPaused) {
				t.Fatalf("batch of the paused fill: %v, want %v", err, ErrMeaningVectorsFillPaused)
			}
		}
		var written int64
		var done, paused bool
		if err := db.Pool.QueryRow(ctx, `select written, done, paused from meaning_vectors_fill_batch(200)`).Scan(&written, &done, &paused); err != nil || written != 0 || done || !paused {
			t.Fatalf("meaning_vectors_fill_batch of the paused fill: wrote %d, done %t, paused %t, error %v; want nothing written, paused", written, done, paused, err)
		}
		var copies int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1'`).Scan(&copies); err != nil || copies != 0 {
			t.Fatalf("LABL-1 has %d copies (%v) after batches of the paused fill, want none: its copy is the work the paused fill still owes", copies, err)
		}
	})
	moves("the resume", func() { exec(`update meaning_vectors_fill set paused = false`) })

	// The empty kind reads as ask_part, the first kind, and each kind but issue holds no embedding,
	// so each batch moves the cursor to the next kind until the batch over issues copies LABL-1, and
	// the batch past message_block, the last kind, finishes the fill.
	for _, want := range []struct {
		kind, id string
		written  int64
		done     bool
	}{
		{"comment_block", "", 0, false},
		{"document_block", "", 0, false},
		{"issue", "", 0, false},
		{"issue", "LABL-1", 1, false},
		{"message_block", "", 0, false},
		{"message_block", "", 0, true},
	} {
		var result MeaningVectorsFillBatchResult
		moves(fmt.Sprintf("the batch to kind %q, id %q, done %t", want.kind, want.id, want.done), func() { result = batch() })
		var kind, id string
		var done bool
		if err := db.Pool.QueryRow(ctx, `select kind, id, done from meaning_vectors_fill`).Scan(&kind, &id, &done); err != nil {
			t.Fatal(err)
		}
		if kind != want.kind || id != want.id || done != want.done || result.Written != want.written || result.Done != want.done {
			t.Fatalf("batch: kind %q, id %q, done %t, wrote %d (result done %t); want kind %q, id %q, done %t, wrote %d",
				kind, id, done, result.Written, result.Done, want.kind, want.id, want.done, want.written)
		}
	}
	stays("a batch of the finished fill", func() {
		if result := batch(); !result.Done || result.Written != 0 {
			t.Fatalf("batch of the finished fill: %+v, want done and nothing written", result)
		}
	})
	stays("requires_backup changed alone", func() { exec(`update meaning_vectors_fill set requires_backup = false`) })
	moves("the pause of the finished fill", func() { exec(`update meaning_vectors_fill set paused = true`) })
	stays("an update that writes kind, id, done and paused with the values they hold", func() {
		exec(`update meaning_vectors_fill set kind = kind, id = id, done = done, paused = paused`)
	})
	moves("the row deleted and inserted again", func() {
		exec(`delete from meaning_vectors_fill`)
		exec(`insert into meaning_vectors_fill (done, paused, requires_backup) values (false, true, false)`)
	})
}

// meaningVectorsFillProgressVersion is the migration that adds meaning_vectors_fill.progress_at
// and its trigger.
const meaningVectorsFillProgressVersion = 20261219182129

// TestTheFillProgressMigrationLocksOneTable proves that 20261219182129 locks one existing table
// above ACCESS SHARE, meaning_vectors_fill, and waits for no reader of embeddings or
// meaning_vectors, the tables the fill's batch reads and writes, by reading pg_locks while a reader
// holds the two (requireMigrationsTakeNoAccessExclusiveLock says how). It holds the modes on
// meaning_vectors_fill to the migration's exact set: ACCESS EXCLUSIVE for the column's catalog
// write, ROW EXCLUSIVE for the update of the row, and SHARE ROW EXCLUSIVE for the trigger. Only the
// server's fill and its index passes read that one-row table, never a request, so the migration's
// 500 ms lock_timeout bounds what its ACCESS EXCLUSIVE lock holds off.
//
// Negative control: an `alter table embeddings add column zz int;` added to the migration asks
// ACCESS EXCLUSIVE on embeddings, which the reader holds, and the test fails naming embeddings and
// AccessExclusiveLock as soon as that request waits.
func TestTheFillProgressMigrationLocksOneTable(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, meaningVectorsFillProgressVersion, []migrationLockSpec{{
		"20261219182129_meaning_vectors_fill_progress_at.up.sql",
		map[string][]string{"meaning_vectors_fill": {"AccessExclusiveLock", "RowExclusiveLock", "ShareRowExclusiveLock"}},
		[]string{"meaning_vectors_fill"},
	}}, []string{"embeddings", "meaning_vectors"})
}
