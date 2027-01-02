package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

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

	exec(`alter table embeddings disable trigger meaning_vectors_insert`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`alter table embeddings enable trigger meaning_vectors_insert`)

	moves("the fill set back to its start, paused for a backup", func() {
		exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, backup_ref = null`)
	})
	stays("the backup recorded alone", func() { exec(`update meaning_vectors_fill set backup_ref = 'test backup'`) })
	stays("a pause of the paused fill", func() { exec(`update meaning_vectors_fill set paused = true`) })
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

	for _, want := range []struct {
		kind, id string
		written  int64
		done     bool
	}{
		{"issue", "", 0, false},
		{"issue", "LABL-1", 1, false},
		{"message_block", "", 0, false},
		{"comment_block", "", 0, false},
		{"document_block", "", 0, false},
		{"document_block", "", 0, true},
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
