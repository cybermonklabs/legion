package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// An activation's reconcile that meets a page holding an issue whose owner lock another transaction
// holds takes none of the page's owners until it can take them all, so a write to another issue of
// the page never queues behind it, and it reconciles the whole page once the lock is let go.
func TestTheReconcileTakesNoOwnerOfAPageWhileAnotherWriterHoldsOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	older := registerOlder(t, f)
	first := f.create(t, "A first issue the release before wrote", "")
	second := f.create(t, "A second issue the release before wrote", "")
	olderGone(t, f, older)
	var held, other string
	must(t, f.Pool.QueryRow(ctx, `select (array_agg(k order by hashtext(l) desc))[1], (array_agg(k order by hashtext(l)))[1]
		from unnest($1::text[], $2::text[]) as o(k, l)`, []string{first.Key, second.Key},
		[]string{store.IssueOwner(first.Key).LockKey(), store.IssueOwner(second.Key).LockKey()}).Scan(&held, &other))
	const queued = `select count(*) from embedding_queue where kind = 'issue' and id = any($1)`
	if n := number(t, f, queued, []string{held, other}); n != 0 {
		t.Fatalf("the queue holds %d rows of the two issues before the activation, want none", n)
	}
	owner, err := f.Pool.Begin(ctx)
	must(t, err)
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	must(t, store.LockOwners(ctx, owner, store.IssueOwner(held)))

	w, _ := f.worker(t)
	w.ReadActivityFrom(fmt.Sprintf(`(select pid, datname, usesysid, backend_type
		from pg_catalog.pg_stat_activity where pid <> %d)`, txPID(t, owner)))
	var met atomic.Bool
	w.MetHeldPage(func() { met.Store(true) })
	activated := make(chan error, 1)
	go func() { activated <- w.Activate(ctx) }()
	testwait.Until(t, "the reconcile to reach "+held+"'s held owner lock (the owner-lock waiters counted last)", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, f.Store)
		return waiting, met.Load() || waiting > 0
	})
	otherWrite := make(chan error, 1)
	go func() {
		tx, err := f.Pool.Begin(context.Background())
		if err == nil {
			_, err = tx.Exec(context.Background(), `select pg_advisory_xact_lock($1, hashtext($2))`, store.OwnerLockNamespace, store.IssueOwner(other).LockKey())
			_ = tx.Rollback(context.Background())
		}
		otherWrite <- err
	}()
	must(t, testwait.Receive(t, "a write to "+other+" to take its owner lock while the reconcile meets "+held+"'s held one", otherWrite))
	if n := number(t, f, queued, []string{held, other}); n != 0 {
		t.Fatalf("the reconcile wrote %d queue rows of its page while %s's owner lock was held, want none", n, held)
	}

	must(t, owner.Rollback(ctx))
	must(t, testwait.Receive(t, "the activation to finish once "+held+"'s owner lock was let go", activated))
	for _, key := range []string{held, other} {
		requireQueue(t, f, key, currentText(t, f, key))
	}
}

// twoIssueWrite changes the issue first in a transaction. It returns the transaction's backend and
// the rest of the write, which changes the issue second and commits.
func twoIssueWrite(t *testing.T, f *fixture, first, second string) (pid int32, rest func()) {
	t.Helper()
	tx := begin(t, f, pgx.ReadCommitted)
	change := func(key string) {
		t.Helper()
		exec(t, tx, `update issues set title = title || ', written' where key = $1`, key)
	}
	must(t, store.LockOwners(t.Context(), tx, store.IssueOwner(first), store.IssueOwner(second)))
	change(first)
	return txPID(t, tx), func() {
		t.Helper()
		change(second)
		must(t, tx.Commit(t.Context()))
	}
}

// broadcastWrite sends one broadcast to the most sessions one may reach and stops it after its
// first message. It returns the broadcast's backend and the rest of the write.
func broadcastWrite(t *testing.T, f *fixture) (pid int32, rest func()) {
	t.Helper()
	const pause = 7301
	exec(t, f.Pool, fmt.Sprintf(`create function test_pause() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(%d); return new; end $$;
		create trigger test_pause before insert on messages for each row
		when (new.broadcast_position = 1) execute function test_pause()`, pause))
	gate := begin(t, f, pgx.ReadCommitted)
	exec(t, gate, `select pg_advisory_xact_lock($1)`, pause)
	recipients := make([]string, contracts.MaxBroadcastRecipients)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("session-%d", i)
	}
	sent := f.asyncRequest(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Report your status.", "delivery": "steer", "session_ids": recipients,
	})
	storetest.WaitForLockWaiters(t, gate, 1)
	must(t, gate.QueryRow(t.Context(), `select pid from pg_stat_activity
		where pg_backend_pid() = any(pg_blocking_pids(pid))`).Scan(&pid))
	return pid, func() {
		t.Helper()
		must(t, gate.Rollback(t.Context()))
		answered(t, testwait.Receive(t, "the broadcast to be sent", sent), http.StatusCreated)
	}
}

// A transaction that writes several items takes a slot for each, in no order: one that changes two
// issues, and a broadcast, which creates a message for each session and takes no owner's lock. Each
// step of the worker here has an issue in both slots and could take the second one first. It leaves
// the issue whose slot the write holds, so the write never waits for a worker that waits for it.
func TestTheWorkerLeavesAnIssueWhoseSlotAWriterOfSeveralItemsHolds(t *testing.T) {
	for _, write := range []string{"two issues", "a broadcast"} {
		for _, step := range []string{"reconcile", "batch"} {
			t.Run(write+"/"+step, func(t *testing.T) {
				t.Parallel()
				stepBesideAWriterOfSeveralItems(t, write, step)
			})
		}
	}
}

func stepBesideAWriterOfSeveralItems(t *testing.T, write, step string) {
	t.Helper()
	ctx := t.Context()
	f := openFixture(t, false)
	accountToken := filepath.Join(t.TempDir(), "account-token")
	must(t, os.WriteFile(accountToken, []byte("account-token"), 0o600))
	f.api(t, func(input *api.DepsInput) {
		input.EnvoyURL = sessionsThatTakeASteer(t)
		input.EnvoyAccountTokenFile = accountToken
	})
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
		language sql stable strict return case
			when p_kind = 'message_block' then (select 1 + count(*) %% 2 from public.messages)::int
			when p_owner in ('%s', '%s') then 1
			when p_owner in ('%s', '%s') then 2
			else pg_catalog.hashtext(p_kind || ':' || p_owner) & 65535 end`, second, besideSecond, first, besideFirst))
	if step == "reconcile" {
		olderGone(t, f, older)
		w.ReconcileBatchSize(2)
	} else {
		drain(t, w, f)
		for _, key := range []string{besideSecond, besideFirst} {
			exec(t, f.Pool, `update issues set title = title || ', changed' where key = $1`, key)
		}
	}

	var writer int32
	var rest func()
	if write == "a broadcast" {
		writer, rest = broadcastWrite(t, f)
	} else {
		writer, rest = twoIssueWrite(t, f, first, second)
	}
	w.ReadActivityFrom(`(select pid, datname, usesysid, backend_type
		from pg_catalog.pg_stat_activity where state <> 'idle in transaction' and wait_event is distinct from 'advisory')`)
	var left atomic.Bool
	w.MetHeldPage(func() { left.Store(true) })
	ran := async(func() error {
		defer left.Store(true)
		if step == "reconcile" {
			return w.Activate(ctx)
		}
		_, err := w.Batch(ctx)
		return err
	})
	testwait.Until(t, "the worker to leave the held issue (the sessions that wait for the write counted last)", func() (int, bool) {
		waiting := number(t, f, `select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, writer)
		return waiting, waiting > 0 || left.Load()
	})
	rest()
	must(t, testwait.Receive(t, "the worker's step to end", ran))
	drain(t, w, f)
	for _, key := range []string{besideSecond, besideFirst, first, second} {
		requireQueue(t, f, key, currentText(t, f, key))
	}
}

func sessionsThatTakeASteer(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": path.Base(r.URL.Path), "title": "A session", "capabilities": []string{"steer"},
			"state": envoy.StateLive, "last_seen": time.Now().UnixMilli(),
		})
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}
