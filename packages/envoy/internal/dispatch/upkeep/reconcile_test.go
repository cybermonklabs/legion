package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type pendingCursor struct {
	at       pgtype.Timestamptz
	kind, id string
}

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
	must(t, f.Pool.QueryRow(t.Context(), `select attempt_count from embeddings
		where kind = 'issue' and id = $1`, moved.Key).Scan(&attempts))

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
	if queuedAttempts != attempts || !queuedDue.Equal(claimed.Time) {
		t.Fatalf("the queue row of the moved issue holds attempt_count %d and next_attempt_at %v; want %d, the count one reconcile copied at its first read, and %v, the claim the release before took after that read",
			queuedAttempts, queuedDue, attempts, claimed.Time)
	}
}

func TestAWindowTheHeadQueuedWaitsOutTheReleaseBeforesClaim(t *testing.T) {
	for _, row := range []struct {
		name, queuedDue string
	}{
		{name: "a due queue row waits until the claim lapses", queuedDue: "now()"},
		{name: "a queue row due after the claim keeps its own time", queuedDue: "now() + interval '1 hour'"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := openFixture(t, false)
			f.api(t)
			older := registerOlder(t, f)
			owner := f.create(t, "The owner of a window the release before claims", "").PrimaryArtifactID
			window := owner + "#b1"
			exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1,
				jsonb_build_array(jsonb_build_object('suffix', 'b1', 'text', 'A window the head wrote', 'covers', jsonb_build_array('b1'))))`, owner)
			exec(t, f.Pool, `update embedding_queue set next_attempt_at = `+row.queuedDue+` where kind = 'document_block' and id = $1`, window)
			var queuedBefore time.Time
			must(t, f.Pool.QueryRow(t.Context(), `select next_attempt_at from embedding_queue
				where kind = 'document_block' and id = $1`, window).Scan(&queuedBefore))
			var claimed, settled int
			must(t, f.Pool.QueryRow(t.Context(), releaseBeforeEmbeddingScan, 100, "test-model").Scan(&claimed, &settled))
			var claim time.Time
			must(t, f.Pool.QueryRow(t.Context(), `select next_attempt_at from embeddings
				where kind = 'document_block' and id = $1 and embedded_hash is distinct from content_hash`, window).Scan(&claim))
			if !claim.After(time.Now()) {
				t.Fatalf("the release before's scan left the window's old shape due at %v, not claimed", claim)
			}
			olderGone(t, f, older)

			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			var queued time.Time
			var same bool
			must(t, f.Pool.QueryRow(t.Context(), `select q.next_attempt_at, (q.text_snapshot, q.content_hash) = (e.text_snapshot, e.content_hash)
				from embedding_queue q join embeddings e using (kind, id) where q.kind = 'document_block' and q.id = $1`, window).
				Scan(&queued, &same))
			want := claim
			if queuedBefore.After(claim) {
				want = queuedBefore
			}
			if !same || !queued.Equal(want) {
				t.Fatalf("after the activation the window's queue row is due at %v and holds the old shape's text %t; want due at %v, the later of its own time %v and the release before's claim %v",
					queued, same, want, queuedBefore, claim)
			}
		})
	}
}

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

// Each of the reconcile's two passes, over the rows that are due and over the dead and queued ones,
// meets an issue whose owner another transaction holds. It does the page's other issue, holds no
// owner while it waits, so a write to that other issue never queues behind it, and ends once the
// held issue is free. A reconcile that is cut while it waits loses nothing: the next one does it.
// Both passes meet an issue that is due and queued as well, and the reconcile keeps it once.
func TestTheReconcileDoesTheRestOfAPageAndKeepsTheIssueAnotherWriterHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, before string
	}{
		{name: "due", before: `select $1::text[]`},
		{name: "dead", before: `update embeddings set dead = true, dead_model = 'test-model' where kind = 'issue' and id = any($1)`},
		{name: "due and queued with an older text", before: `insert into embedding_queue (kind, id, text_snapshot, content_hash, pending_since)
			select kind, id, 'An older text', 'an older hash', now() from embeddings where kind = 'issue' and id = any($1)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := openFixture(t, false)
			f.api(t)
			older := registerOlder(t, f)
			held := f.create(t, "An issue another writer holds", "").Key
			other := f.create(t, "Another issue of the page", "").Key
			exec(t, f.Pool, row.before, []string{held, other})
			olderGone(t, f, older)
			done := func(key string) bool {
				return number(t, f, `select count(*) from embedding_queue q join embeddings e using (kind, id)
					where q.kind = 'issue' and q.id = $1 and (q.content_hash, q.dead) = (e.content_hash, e.dead)`, key) == 1
			}
			if done(held) || done(other) {
				t.Fatal("an issue is reconciled before the activation, so the test shows nothing")
			}
			owner := begin(t, f, pgx.ReadCommitted)
			must(t, store.LockOwners(ctx, owner, store.IssueOwner(held)))

			w, _ := f.worker(t)
			treatAsAutovacuum(t, w, owner)
			errCut := errors.New("the activation is cut")
			cut, stop := context.WithCancelCause(ctx)
			defer stop(nil)
			var cutting atomic.Bool
			reachHeld := func(ctx context.Context) <-chan error {
				t.Helper()
				began := time.Now()
				var first, second atomic.Int64
				w.BeforeHeldRetry(func() {
					if waited := int64(time.Since(began)); !first.CompareAndSwap(0, waited) {
						second.CompareAndSwap(0, waited)
					}
					if cutting.Load() {
						stop(errCut)
					}
				})
				ran := async(func() error { return w.Activate(ctx) })
				again := testwait.UntilBeforeAnswer(t, "the reconcile came to wait a second time for "+held, "the activation", ran, func() (time.Duration, bool) {
					waited := second.Load()
					return time.Duration(waited), waited != 0
				})
				if pause := again - time.Duration(first.Load()); pause < time.Second {
					t.Errorf("the reconcile tried %s again %s after it found it held, want a pause of at least 1s", held, pause)
				}
				if !done(other) || done(held) {
					t.Fatalf("while %s is held the reconcile has done it: %t, and has done %s: %t; want only the second", held, done(held), other, done(other))
				}
				return ran
			}
			first := reachHeld(cut)
			write := begin(t, f, pgx.ReadCommitted)
			must(t, testwait.Receive(t, "a write to "+other+" to take its owner while the reconcile waits for "+held, async(func() error {
				return store.LockOwners(ctx, write, store.IssueOwner(other))
			})))
			must(t, write.Rollback(ctx))
			cutting.Store(true)
			if err := testwait.Receive(t, "the cut activation to end", first); !errors.Is(err, errCut) {
				t.Fatalf("an activation cut while it waited for %s ended with %v, want the cause of the cut and no further try", held, err)
			}

			second := reachHeld(ctx)
			must(t, owner.Rollback(ctx))
			must(t, testwait.Receive(t, "the activation to end once "+held+" is free", second))
			for _, key := range []string{held, other} {
				if !done(key) {
					t.Fatalf("the activation ended and %s is not reconciled", key)
				}
				requireQueue(t, f, key, currentText(t, f, key))
			}
		})
	}
}

// A save holds an issue in the reconcile's first pass and is over before the second pass does the
// issue. Another save that takes the issue right after that pass does not keep the reconcile open.
func TestTheReconcileDoesNotWaitForAnIssueThatItsSecondPassHasDone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	older := registerOlder(t, f)
	key := f.create(t, "An issue that is due and queued", "").Key
	exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, pending_since)
		select kind, id, 'An older text', 'an older hash', now() from embeddings where kind = 'issue' and id = $1`, key)
	olderGone(t, f, older)
	first := begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(ctx, first, store.IssueOwner(key)))

	w, _ := f.worker(t)
	treatAsAutovacuum(t, w, first)
	released := false
	w.AfterPendingBatch(func(ctx context.Context, _ pgtype.Timestamptz, _, _ string) error {
		if released {
			return nil
		}
		released = true
		return first.Rollback(ctx)
	})
	var next pgx.Tx
	var took <-chan error
	w.BeforeReconcileWrite(func(ctx context.Context) error {
		if !released || next != nil {
			return nil
		}
		next = begin(t, f, pgx.ReadCommitted)
		took = async(func() error { return store.LockOwners(ctx, next, store.IssueOwner(key)) })
		testwait.UntilBeforeAnswer(t, "the next save waited for the reconcile's owner lock", "the next save", took, func() (int, bool) {
			waiting, _ := storetest.OwnerLockWaiters(t, f.Store)
			return waiting, waiting == 1
		})
		return nil
	})
	waited := false
	w.BeforeHeldRetry(func() {
		waited = true
		must(t, testwait.Receive(t, "the next save to take the issue's owner", took))
		must(t, next.Rollback(ctx))
	})
	must(t, w.Activate(ctx))
	if next == nil {
		t.Fatal("no save took the issue after the second pass, so the test shows nothing")
	}
	if waited {
		t.Fatalf("the reconcile waited for %s, which its second pass had done", key)
	}
	must(t, testwait.Receive(t, "the next save to take the issue's owner", took))
	must(t, next.Rollback(ctx))
	requireQueue(t, f, key, currentText(t, f, key))
}

// A write that changes two issues takes a slot for each, one after the other. Each step of the
// worker here has an issue in both slots and could take the second one first. It leaves the issue
// whose slot the write holds, so the write never waits for a worker that waits for it. A title write
// takes its slot only while the upkeep marks, so the reconcile starts where an activation was cut.
func TestTheWorkerLeavesAnIssueWhoseSlotAWriterOfTwoIssuesHolds(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"reconcile", "batch"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := openFixture(t, false)
			f.api(t)
			w, _ := f.worker(t)
			var older uuid.UUID
			if step == "reconcile" {
				older = registerOlder(t, f)
			} else {
				must(t, w.Activate(ctx))
			}
			besideSecond := f.create(t, "An issue in the slot the write takes second", "").Key
			besideFirst := f.create(t, "An issue in the slot the write takes first", "").Key
			first := f.create(t, "An issue the write changes first", "").Key
			second := f.create(t, "An issue the write changes second", "").Key
			exec(t, f.Pool, fmt.Sprintf(`create or replace function public.search_upkeep_slot(p_kind text, p_owner text) returns int
				language sql immutable strict parallel safe
				return case when p_owner in ('%s', '%s') then 1 when p_owner in ('%s', '%s') then 2
					else pg_catalog.hashtext(p_kind || ':' || p_owner) & 65535 end`, second, besideSecond, first, besideFirst))
			if step == "reconcile" {
				olderGone(t, f, older)
				exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
				w.ReconcileBatchSize(2)
			} else {
				drain(t, w, f)
				for _, key := range []string{besideSecond, besideFirst} {
					exec(t, f.Pool, `update issues set title = title || ', changed' where key = $1`, key)
				}
			}

			write := begin(t, f, pgx.ReadCommitted)
			must(t, store.LockOwners(ctx, write, store.IssueOwner(first), store.IssueOwner(second)))
			change := func(key string) {
				t.Helper()
				exec(t, write, `update issues set title = title || ', written' where key = $1`, key)
			}
			change(first)
			treatAsAutovacuum(t, w, write)
			var left atomic.Bool
			w.BeforeHeldRetry(func() { left.Store(true) })
			ran := async(func() error {
				defer left.Store(true)
				if step == "reconcile" {
					return w.Activate(ctx)
				}
				_, err := w.Batch(ctx)
				return err
			})
			testwait.Until(t, "the worker to leave the held issue (the sessions that wait for the write counted last)", func() (int, bool) {
				waiting, err := storetest.LockWaiters(ctx, write)
				must(t, err)
				return waiting, waiting > 0 || left.Load()
			})
			change(second)
			must(t, write.Commit(ctx))
			must(t, testwait.Receive(t, "the worker's step to end", ran))
			drain(t, w, f)
			for _, key := range []string{besideSecond, besideFirst, first, second} {
				requireQueue(t, f, key, currentText(t, f, key))
			}
		})
	}
}

// A removal of the older upkeep takes the switch before it drops a column that the reconcile copies.
func TestTheReconcileHoldsARemovalOff(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	f.create(t, "Waiting in the old shape alone", "")
	w, _ := f.worker(t)
	writes := 0
	w.BeforeReconcileWrite(func(ctx context.Context) error {
		writes++
		removal := begin(t, f, pgx.ReadCommitted)
		_, err := removal.Exec(ctx, `lock table search_upkeep_switched in exclusive mode nowait`)
		sqlState(t, err, pgerrcode.LockNotAvailable)
		return removal.Rollback(ctx)
	})
	must(t, w.Activate(t.Context()))
	if writes == 0 {
		t.Fatal("the activation reconciled nothing")
	}
}
