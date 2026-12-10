package upkeep_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pendingCursor is the reconcile's cursor after a batch of its pass over the pending rows, as
// AfterPendingBatch reports it.
type pendingCursor struct {
	at       pgtype.Timestamptz
	kind, id string
}

// The reconcile reads the old shape's pending rows in embeddings_pending's order, by
// next_attempt_at, two at a time here. Its first batch reads the row the test moves and the row
// after it. Between that batch and the next, the release before's queue claims the moved row, as
// its scanner does: next_attempt_at an hour later, ahead of the cursor and of every other row, and
// attempt_count up. The pass reads the row again in its last batch. The queue then holds the row
// once, with its text and hash as the old shape holds them at the end, and with the retry state
// that one reconcile copied, at its first read: a second reconcile of a row whose hash the queue
// row already holds leaves that row as it is.
func TestTheReconcileHoldsARowMovedAheadOfItsCursorOnce(t *testing.T) {
	f := openFixture(t, false)
	f.api(t)
	older := registerOlder(t, f)
	moved := f.create(t, "Claimed by the release before's queue", "")
	var after []model.Issue
	for _, title := range []string{"Second to embed", "Third to embed", "Fourth to embed"} {
		after = append(after, f.create(t, title, ""))
	}
	for i, issue := range append([]model.Issue{moved}, after...) {
		exec(t, f.Pool, `update embeddings set next_attempt_at = now() - make_interval(hours => 4 - $2)
			where kind = 'issue' and id = $1`, issue.Key, i)
	}
	olderGone(t, f, older)
	var attempts int
	var due time.Time
	must(t, f.Pool.QueryRow(t.Context(), `select attempt_count, next_attempt_at from embeddings
		where kind = 'issue' and id = $1`, moved.Key).Scan(&attempts, &due))

	w, _ := f.worker(t)
	w.ReconcileBatchSize(2)
	var cursors []pendingCursor
	var claimed pgtype.Timestamptz
	w.AfterPendingBatch(func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error {
		cursors = append(cursors, pendingCursor{at: at, kind: kind, id: id})
		if len(cursors) == 1 {
			must(t, f.Pool.QueryRow(ctx, `update embeddings set next_attempt_at = now() + interval '1 hour',
				attempt_count = attempt_count + 1 where kind = 'issue' and id = $1 returning next_attempt_at`, moved.Key).Scan(&claimed))
		}
		return nil
	})
	must(t, w.Activate(t.Context()))

	if len(cursors) == 0 || cursors[0].kind != "issue" || cursors[0].id != after[0].Key {
		t.Fatalf("the pass's batches ended at %+v; want the first to end at %s, the row after the moved one", cursors, after[0].Key)
	}
	if last := cursors[len(cursors)-1]; last.kind != "issue" || last.id != moved.Key || !last.at.Time.Equal(claimed.Time) {
		t.Fatalf("the pass's last batch ended at %+v; want the moved row %s at its claimed next_attempt_at %v, read again",
			last, moved.Key, claimed.Time)
	}
	if n := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, moved.Key); n != 1 {
		t.Fatalf("the queue holds %d rows of the moved issue, want one", n)
	}
	var same bool
	var queuedAttempts int
	var queuedDue time.Time
	must(t, f.Pool.QueryRow(t.Context(), `select (q.text_snapshot, q.content_hash, q.dead) = (e.text_snapshot, e.content_hash, false),
		q.attempt_count, q.next_attempt_at
		from embedding_queue q join embeddings e using (kind, id) where q.kind = 'issue' and q.id = $1`, moved.Key).
		Scan(&same, &queuedAttempts, &queuedDue))
	if !same {
		t.Fatal("the queue row of the moved issue is dead or does not hold the old shape's text and hash")
	}
	if queuedAttempts != attempts || !queuedDue.Equal(due) {
		t.Fatalf("the queue row of the moved issue holds attempt_count %d and next_attempt_at %v; want %d and %v, those one reconcile copied at its first read",
			queuedAttempts, queuedDue, attempts, due)
	}
}

// TestAWriteBehindTheReconcilesCursorReachesTheQueue makes two writes after marking began, while
// the reconcile's pass over the pending rows stands among rows that wait for a retry. Three issues
// wait for one, their next_attempt_at an hour ahead, and two rows of the old shape wait later, at
// three hours: an issue's and a window of its primary document, pending and not queued. The pass
// reads two rows at a time, so its first batch ends on a row whose next_attempt_at is in the
// future. After that batch a title edit of the issue and a write of the window each set the row's
// next_attempt_at to now(), behind the cursor, and the pass does not read either row. The issue's
// issue_text mark carries the edit and the window's queue write, which the head's window write
// (embedding_windows_enqueue) makes in its transaction, carries the window, so after the
// activation and the worker's batch the queue holds both new texts. The control makes the same two
// writes with the issue's issue_text mark trigger disabled and the window written through the
// release before's embeddings_enqueue_window, which writes the old shape alone: neither pass reads
// the two rows, so the queue then holds no row of either.
func TestAWriteBehindTheReconcilesCursorReachesTheQueue(t *testing.T) {
	for _, row := range []struct {
		name    string
		control bool
	}{
		{name: "the mark and the queue write carry the writes"},
		{name: "the control, without them, leaves neither in the queue", control: true},
	} {
		t.Run(row.name, func(t *testing.T) { writeBehindTheReconcilesCursor(t, row.control) })
	}
}

func writeBehindTheReconcilesCursor(t *testing.T, control bool) {
	f := openFixture(t, false)
	f.api(t)
	older := registerOlder(t, f)
	for i, title := range []string{"First to retry", "Second to retry", "Third to retry"} {
		issue := f.create(t, title, "")
		exec(t, f.Pool, `update embeddings set next_attempt_at = now() + make_interval(hours => 1, mins => $2), attempt_count = 1
			where kind = 'issue' and id = $1`, issue.Key, i)
	}
	edited := f.create(t, "Issue text before the write", "")
	owner := edited.PrimaryArtifactID
	window := owner + "#b1"
	exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, 'Window text before the write', array['b1'])`, window)
	exec(t, f.Pool, `update embeddings set next_attempt_at = now() + interval '3 hours', attempt_count = 1
		where (kind, id) in (('issue', $1), ('document_block', $2))`, edited.Key, window)
	olderGone(t, f, older)
	const written = `select count(*) from embedding_queue where (kind, id) in (('issue', $1), ('document_block', $2))`
	if n := number(t, f, written, edited.Key, window); n != 0 {
		t.Fatalf("the queue holds %d rows of the two written items before the activation, want none", n)
	}

	w, _ := f.worker(t)
	w.ReconcileBatchSize(2)
	const text = "Window text after the write"
	wrote := false
	w.AfterPendingBatch(func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error {
		if wrote {
			return nil
		}
		wrote = true
		var ahead bool
		must(t, f.Pool.QueryRow(ctx, `select $1::timestamptz > now()`, at).Scan(&ahead))
		if !ahead {
			t.Fatalf("the first batch ended at (%v, %s, %s), not in the future, so a write's now() is not behind the cursor", at.Time, kind, id)
		}
		if control {
			exec(t, f.Pool, `alter table issues disable trigger search_upkeep_issues_update`)
		}
		exec(t, f.Pool, `update issues set title = 'Issue text after the write' where key = $1`, edited.Key)
		if control {
			exec(t, f.Pool, `alter table issues enable trigger search_upkeep_issues_update`)
			exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, window, text)
		} else {
			exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1,
				jsonb_build_array(jsonb_build_object('suffix', 'b1', 'text', $2::text, 'covers', jsonb_build_array('b1'))))`, owner, text)
		}
		if n := number(t, f, `select count(*) from embeddings where (kind, id) in (('issue', $1), ('document_block', $2))
			and embedded_hash is distinct from content_hash and not dead and next_attempt_at < $3`, edited.Key, window, at); n != 2 {
			t.Fatalf("%d of the two written rows are pending behind the cursor, want both", n)
		}
		return nil
	})
	must(t, w.Activate(t.Context()))
	if !wrote {
		t.Fatal("the reconcile's pass over the pending rows ran no batch")
	}
	drain(t, w, f)

	if control {
		if n := number(t, f, written, edited.Key, window); n != 0 {
			t.Fatalf("the queue holds %d rows of the two written items without their mark and queue write; the control must hold none", n)
		}
		return
	}
	requireQueue(t, f, edited.Key, currentText(t, f, edited.Key))
	if got := textAt(t, f, `select text_snapshot from embedding_queue where kind = 'document_block' and id = $1`, window); got != text {
		t.Fatalf("the queue holds the window's text %q, want %q", got, text)
	}
}
