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
// changes it alone (the batch that moves kind alone, the batch that moves id alone, the batch that
// sets done alone, the pause and the resume).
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
		before := databaseNow(t, db.Pool)
		act()
		after := databaseNow(t, db.Pool)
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
	// Inside one transaction, each change takes the time of its own statement, not the transaction's
	// start, which now() would give: a pause and a resume each read a time after a clock read taken
	// in the same transaction just before it.
	moves("a pause and then a resume in one transaction", func() {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		change := func(what, sql string) time.Time {
			t.Helper()
			var clock, at time.Time
			if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&clock); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			if err := tx.QueryRow(ctx, `select progress_at from meaning_vectors_fill`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if at.Before(clock) {
				t.Fatalf("after %s inside a transaction progress_at reads %s, before the clock's %s read ahead of it in the same transaction",
					what, at.Format(time.RFC3339Nano), clock.Format(time.RFC3339Nano))
			}
			return at
		}
		paused := change("the pause", `update meaning_vectors_fill set paused = true`)
		if resumed := change("the resume", `update meaning_vectors_fill set paused = false`); !resumed.After(paused) {
			t.Fatalf("the resume read progress_at %s, not after the pause's %s in the same transaction",
				resumed.Format(time.RFC3339Nano), paused.Format(time.RFC3339Nano))
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})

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
	// meaning_vectors_fill_batch returns early for a done fill as it does for a paused one. With the
	// cursor set back before LABL-1 and LABL-1's copy gone, the done fill still has work in front of
	// it, so a batch that wrote nothing is that early return; the control clears done, and the same
	// batch copies LABL-1 and moves progress_at.
	moves("the cursor set back before LABL-1, with the fill done", func() { exec(`update meaning_vectors_fill set kind = 'issue', id = ''`) })
	exec(`delete from meaning_vectors where kind = 'issue' and id = 'LABL-1'`)
	stays("a batch of the done fill", func() {
		if result := batch(); !result.Done || result.Written != 0 {
			t.Fatalf("batch of the done fill: %+v, want done and nothing written", result)
		}
	})
	moves("done cleared", func() { exec(`update meaning_vectors_fill set done = false`) })
	moves("the batch that copies LABL-1 again", func() {
		if result := batch(); result.Done || result.Written != 1 {
			t.Fatalf("batch after done was cleared: %+v, want LABL-1 copied", result)
		}
	})
	stays("requires_backup changed alone", func() { exec(`update meaning_vectors_fill set requires_backup = false`) })
	moves("the pause", func() { exec(`update meaning_vectors_fill set paused = true`) })
	stays("an update that writes kind, id, done and paused with the values they hold", func() {
		exec(`update meaning_vectors_fill set kind = kind, id = id, done = done, paused = paused`)
	})
	// The row deleted and inserted again in one transaction takes the time of its insert, not the
	// transaction's start, which a default of now() would give.
	moves("the row deleted and inserted again in one transaction", func() {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `delete from meaning_vectors_fill`); err != nil {
			t.Fatal(err)
		}
		var clock, at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&clock); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `insert into meaning_vectors_fill (done, paused, requires_backup) values (false, true, false)
			returning progress_at`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		if at.Before(clock) {
			t.Fatalf("the inserted row reads progress_at %s, before the clock's %s read ahead of the insert in the same transaction",
				at.Format(time.RFC3339Nano), clock.Format(time.RFC3339Nano))
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

const meaningVectorsFillProgressVersion = 20261219182129

// TestTheFillProgressMigrationLocksOneTable proves that 20261219182129 locks one existing table
// above ACCESS SHARE, meaning_vectors_fill, and waits for no reader of embeddings or
// meaning_vectors, the tables the fill's batch reads and writes, by reading pg_locks while a reader
// holds the two (requireMigrationsTakeNoAccessExclusiveLock says how). It holds the modes on
// meaning_vectors_fill to the migration's exact set: ACCESS EXCLUSIVE for the column's catalog
// write, ROW EXCLUSIVE for the update of the row, and SHARE ROW EXCLUSIVE for the trigger.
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

// TestTheFillProgressMigrationStampsTheExistingRow holds the migration to giving the row that stood
// before the column the time the migration ran, which no change of the fill before it can be later
// than: on a database migrated to the version before it, with the fill paused part-way, progress_at
// reads a time between two reads of the database's clock around the migration.
//
// Negative control: the migration's update replaced by one that sets progress_at to
// '2000-01-01 00:00:00+00' fails it.
func TestTheFillProgressMigrationStampsTheExistingRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, meaningVectorsFillProgressVersion))
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill
		set kind = 'issue', id = 'LABL-1', done = false, paused = true, requires_backup = true, backup_ref = 'test backup'`); err != nil {
		t.Fatalf("pause the fill part-way: %v", err)
	}
	before := databaseNow(t, db.Pool)
	if err := db.MigrateThrough(ctx, meaningVectorsFillProgressVersion); err != nil {
		t.Fatalf("migrate through %d: %v", meaningVectorsFillProgressVersion, err)
	}
	after := databaseNow(t, db.Pool)
	var at time.Time
	if err := db.Pool.QueryRow(ctx, `select progress_at from meaning_vectors_fill`).Scan(&at); err != nil {
		t.Fatalf("read the fill's progress_at: %v", err)
	}
	if at.Before(before) || at.After(after) {
		t.Fatalf("the row that stood before the column reads progress_at %s, want the migration's time, from %s to %s",
			at.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
}
