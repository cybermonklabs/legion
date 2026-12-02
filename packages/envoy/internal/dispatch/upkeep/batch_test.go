package upkeep_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteIsAppliedAfterItsCommit(t *testing.T) {
	for _, schema := range []struct {
		name    string
		dropped bool
	}{{"kept triggers", false}, {"dropped triggers", true}} {
		t.Run(schema.name, func(t *testing.T) {
			f := openFixture(t, schema.dropped)
			f.api(t)
			worker, hold := f.worker(t)
			must(t, worker.Activate(t.Context()))
			must(t, hold.Release(t.Context()))
			issue := f.create(t, "A committed issue", "")
			if marks := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); marks == 0 {
				t.Fatal("the committed API write left no mark")
			}
			if n := number(t, f, `select (select count(*) from embedding_queue) + (select count(*) from search_upkeep_issues)
				+ (select count(*) from search_upkeep_counts where items <> 0)`); n != 0 {
				t.Fatalf("the request changed %d head queue, count or issue rows before the worker ran", n)
			}
			want := queuedWrite(t, f, issue.Key)
			f.start(t, nil)
			testwait.Eventually(t, "the worker to apply the API write", func() bool {
				return number(t, f, `select count(*) from search_upkeep_enqueues`) == 1 &&
					number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
			})
			requireQueue(t, f, issue.Key, "A committed issue")
			requireAudits(t, f, want)
			if n := number(t, f, `select sum(items)::bigint from search_upkeep_counts where kind in ('issue', 'document_version')`); n != 2 {
				t.Fatalf("issue and document version count = %d, want 2", n)
			}
			if n := number(t, f, `select count(*) from embedding_queue q join search_upkeep_enqueues e
				on (q.kind, q.id, q.content_hash) = (e.kind, e.id, e.content_hash)
				where q.id = $1 and q.pending_since = e.written_at`, issue.Key); n != 1 {
				t.Fatal("the queue did not keep the write's pending time")
			}
			requireNoMarkLeft(t, f)
		})
	}
}

func TestEachOwedWriteIsAppliedOnce(t *testing.T) {
	for _, batches := range []string{"one batch", "two batches"} {
		t.Run(batches, func(t *testing.T) {
			f := openFixture(t, true)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Original title", "The spec.")
			drain(t, w, f)
			original := currentText(t, f, issue.Key)
			saveVector(t, f, issue.Key, original)
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)

			f.title(t, issue.Key, "A different title")
			b := queuedWrite(t, f, issue.Key)
			if batches == "two batches" {
				drain(t, w, f)
				requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
			}
			f.title(t, issue.Key, "Original title")
			a := queuedWrite(t, f, issue.Key)
			a.outcome = "satisfied"
			f.title(t, issue.Key, "Original title")
			f.named(t, issue)
			drain(t, w, f)
			requireAudits(t, f, b, a)
			if q := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, issue.Key); q != 0 {
				t.Fatalf("the original vector satisfies the final write, but %d queue rows remain", q)
			}
			if got := textAt(t, f, `select embedded_hash from embeddings where kind = 'issue' and id = $1 and embedding is not null`, issue.Key); got != hash(original) {
				t.Fatalf("stored vector hash = %q, want original %q", got, hash(original))
			}
		})
	}
}

func TestWritesCommittingOutOfIdOrderAreEachAppliedOnce(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	a, b := f.create(t, "First", ""), f.create(t, "Second", "")
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)
	barrier := holdEvent(t, f, a.Key)
	answerA := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+a.Key, map[string]any{"title": "A draws its mark first"})
	storetest.WaitForLockWaiters(t, barrier, 1)
	f.title(t, b.Key, "B commits before A")
	writeB := queuedWrite(t, f, b.Key)
	idB := number(t, f, `select id from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, b.Key)
	eventB := number(t, f, `select max(id) from events where issue_key = $1`, b.Key)
	drain(t, w, f)
	requireAudits(t, f, writeB)
	must(t, barrier.Rollback(t.Context()))
	answered(t, testwait.Receive(t, "the earlier mark's write to commit", answerA), http.StatusOK)
	writeA := queuedWrite(t, f, a.Key)
	idA := number(t, f, `select id from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, a.Key)
	eventA := number(t, f, `select max(id) from events where issue_key = $1`, a.Key)
	if idA >= idB || eventA >= eventB {
		t.Fatalf("the writes did not commit in reverse id order: marks %d and %d, events %d and %d", idA, idB, eventA, eventB)
	}
	drain(t, w, f)
	requireAudits(t, f, writeB, writeA)
	requireQueue(t, f, a.Key, currentText(t, f, a.Key))
	requireQueue(t, f, b.Key, currentText(t, f, b.Key))
}

func TestARolledBackWriteIsNotApplied(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Committing title", "")
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)
	barrier := holdTitle(t, f, "Refused title", true)
	answer := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": "Refused title"})
	storetest.WaitForLockWaiters(t, barrier, 1)
	drain(t, w, f)
	must(t, barrier.Rollback(t.Context()))
	answered(t, testwait.Receive(t, "the API write to roll back", answer), http.StatusInternalServerError)
	drain(t, w, f)
	requireAudits(t, f)
	requireQueue(t, f, issue.Key, "Committing title")
}

func TestAStoppedWorkerResumesWithoutLossOrDouble(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Original", "")
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)
	f.title(t, issue.Key, "Before batch commit")
	first := queuedWrite(t, f, issue.Key)
	entered := make(chan struct{})
	w.BeforeBatchCommit(func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	interrupted := async(func() error { _, err := w.Batch(ctx); return err })
	testwait.Receive(t, "the first worker to apply the batch without committing it", entered)
	cancel()
	if err := testwait.Receive(t, "the canceled batch to return", interrupted); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled batch: %v", err)
	}
	requireAudits(t, f)
	requireQueue(t, f, issue.Key, "Original")
	must(t, hold.Release(t.Context()))
	next, nextHold := f.worker(t)
	if _, err := w.Batch(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
		t.Fatalf("former holder applied or returned a different error: %v", err)
	}
	drain(t, next, f)
	requireAudits(t, f, first)
	must(t, nextHold.Release(t.Context()))
	f.title(t, issue.Key, "After batch commit")
	second := queuedWrite(t, f, issue.Key)
	f.start(t, nil)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the restarted worker to apply exactly one new write", func() bool {
		return number(t, f, `select count(*) from search_upkeep_enqueues`) == 2 &&
			number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	requireAudits(t, f, first, second)
	requireQueue(t, f, issue.Key, "After batch commit")
	requireNoMarkLeft(t, f)
}
