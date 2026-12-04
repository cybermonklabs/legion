package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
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

// One batch applies many issues' marks as it applies each issue alone: an enqueue
// record for each owed write under its own transaction, each issue's queue row, the
// counts and the batch's tallies, from starts that queue, find their text stored,
// requeue a dead row, repair a write that left no mark, and clear a deleted issue.
func TestOneBatchAppliesManyIssuesAsEachAlone(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	type issue struct{ key, title, start string }
	starts := []string{"pending row", "stored text and a pending row", "stored text", "dead row", "repair"}
	var issues []issue
	for i := range 50 {
		title := fmt.Sprintf("Issue %d", i)
		issues = append(issues, issue{f.create(t, title, "").Key, title, starts[i%len(starts)]})
	}
	// An issue with no artifacts can be deleted without generating other text marks.
	exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('UP-10000', 'UP', 10000, 'Deleted issue', '{"kind":"user","id":"alice"}', 'A')`)
	issues = append(issues, issue{"UP-10000", "Deleted issue", "deleted"})
	drain(t, w, f)
	for _, is := range issues {
		switch is.start {
		case "stored text and a pending row":
			saveVector(t, f, is.key, currentText(t, f, is.key))
			f.title(t, is.key, is.title+" edited before")
		case "stored text":
			saveVector(t, f, is.key, currentText(t, f, is.key))
		case "dead row":
			exec(t, f.Pool, `update embedding_queue set dead = true where kind = 'issue' and id = $1`, is.key)
		}
	}
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)

	owed := map[string][]audit{}
	tallies := map[string]int64{"issues": int64(len(issues)), "queued": 0, "satisfied": 0, "repairs": 0}
	edit := func(is issue, title, outcome string) {
		f.title(t, is.key, title)
		write := queuedWrite(t, f, is.key)
		write.outcome = outcome
		owed[is.key] = append(owed[is.key], write)
		tallies[outcome]++
	}
	for _, is := range issues {
		switch is.start {
		case "pending row", "dead row", "repair":
			edit(is, is.title+" edited", "queued")
		case "stored text and a pending row":
			edit(is, is.title, "satisfied")
		case "stored text":
			edit(is, is.title+" edited", "queued")
			edit(is, is.title, "satisfied")
		case "deleted":
			exec(t, f.Pool, `delete from issues where key = $1`, is.key)
		}
	}
	// A write while marking is off leaves no mark, so the batch repairs the text it left.
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	for _, is := range issues {
		if is.start == "repair" {
			f.title(t, is.key, is.title+" edited without a mark")
			owed[is.key] = append(owed[is.key], audit{key: is.key, hash: hash(currentText(t, f, is.key)), outcome: "repair"})
			tallies["repairs"]++
		}
	}
	exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)

	var logged logtest.Recorder
	w.Logger = slog.New(&logged)
	if more, err := w.Batch(t.Context()); err != nil || !more {
		t.Fatalf("batch = (%t, %v), want one batch applied", more, err)
	}
	requireNoMarkLeft(t, f)

	// Each issue's records in the order of its writes: a mark's written_at, then the batch's own.
	rows, err := f.Pool.Query(t.Context(), `select coalesce(write_xid::text, ''), id, content_hash, outcome
		from search_upkeep_enqueues order by written_at, ctid`)
	must(t, err)
	enqueues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (audit, error) {
		var a audit
		err := row.Scan(&a.xid, &a.key, &a.hash, &a.outcome)
		return a, err
	})
	must(t, err)
	recorded := map[string][]audit{}
	for _, a := range enqueues {
		recorded[a.key] = append(recorded[a.key], a)
	}
	queueRows := 0
	for _, is := range issues {
		if !slices.Equal(recorded[is.key], owed[is.key]) {
			t.Errorf("%s (%s): enqueues = %+v, want %+v", is.key, is.start, recorded[is.key], owed[is.key])
		}
		switch is.start {
		case "pending row", "dead row", "repair":
			requireQueue(t, f, is.key, currentText(t, f, is.key))
			queueRows++
		default:
			if n := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, is.key); n != 0 {
				t.Errorf("%s (%s) kept %d queue rows, want none", is.key, is.start, n)
			}
		}
	}
	if n := number(t, f, `select count(*) from embedding_queue q join search_upkeep_enqueues e
		on (q.kind, q.id, q.content_hash) = (e.kind, e.id, e.content_hash)
		where q.kind = 'issue' and not q.dead and q.pending_since = e.written_at`); n != queueRows {
		t.Errorf("%d live queue rows keep their write's pending time, want %d", n, queueRows)
	}
	requireHeadCounts(t, f)

	var applied []slog.Record
	for _, record := range logged.Records() {
		if record.Message == "dispatch upkeep: applied" {
			applied = append(applied, record)
		}
	}
	if len(applied) != 1 {
		t.Fatalf("the worker logged %d applied batches, want 1", len(applied))
	}
	got := map[string]int64{}
	applied[0].Attrs(func(attr slog.Attr) bool {
		if _, ok := tallies[attr.Key]; ok && attr.Value.Kind() == slog.KindInt64 {
			got[attr.Key] = attr.Value.Int64()
		}
		return true
	})
	if !maps.Equal(got, tallies) {
		t.Errorf("the applied batch logged %v, want %v", got, tallies)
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
