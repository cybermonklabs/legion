package store

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write phase's owner lock, queued with QueueLockOwner on a WriteBatch, is timed on the server's
// clock (advisorystore.Batch.Send). Behind a second of pg_sleep that its batch runs first, its wait
// is its own statement's, under 0.5 s, where a wait timed from the batch's send would be over a
// second. Behind another session's 0.3 s hold of that owner's lock, after the write queued behind
// it, its wait is at least 0.3 s. In both, the owner row's statement after the lock still reads its
// own answer, the issue's project, through its callback (QueueOwnerRow).
func TestAQueuedOwnerLockIsTimedByTheServer(t *testing.T) {
	// Not parallel: it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary observes, and holds a lock for 0.3 s of real time that its bounds measure.
	s := openTestStore(t)
	ctx := testwait.Context(t)
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TIM', 'Timing', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values ('TIM-1', 1, 'TIM', 'a', 'One', '{}')`); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	met := metrics.New()
	advisorystore.Instrument(met)
	owner := IssueOwner("TIM-1")
	// waits is the count and the sum of the owner lock's waits.
	waits := func() (count int, seconds float64) {
		t.Helper()
		const metric = "envoy_dispatch_advisory_lock_wait_seconds"
		label := `{lock="` + advisorystore.OwnerIssue.Name + `"} `
		for line := range strings.SplitSeq(string(met.Text(metric)), "\n") {
			var err error
			if value, ok := strings.CutPrefix(line, metric+"_count"+label); ok {
				count, err = strconv.Atoi(value)
			} else if value, ok := strings.CutPrefix(line, metric+"_sum"+label); ok {
				seconds, err = strconv.ParseFloat(value, 64)
			}
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
		}
		return count, seconds
	}
	// write sends the owner's lock and row on tx, behind before, and answers the project the row's
	// callback read.
	write := func(ctx context.Context, tx pgx.Tx, before string) (string, error) {
		var project string
		b := NewWriteBatch(ctx)
		if before != "" {
			b.Queue("run before the lock", before)
		}
		QueueOwnerRow(&b, owner, &project)
		err := b.Send(ctx, tx)
		return project, err
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	project, err := write(ctx, tx, `select pg_sleep(1)`)
	if err != nil {
		t.Fatalf("write behind a second's sleep: %v", err)
	}
	if project != "TIM" {
		t.Errorf("the owner row's callback read the project %q, want TIM", project)
	}
	if count, seconds := waits(); count != 1 || seconds >= 0.5 {
		t.Errorf("the owner lock behind a second's sleep waited %d times, %g s; want once, under 0.5 s", count, seconds)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	sql, args := advisorystore.OwnerWrite(owner.LockKey()).SQL()
	if _, err := holder.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("hold the owner's lock: %v", err)
	}
	waiter, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The cleanups run last first, so the write's goroutine ends before its transaction rolls back.
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	pid := waiter.Conn().PgConn().PID()
	type written struct {
		project string
		err     error
	}
	sending, cancel := context.WithCancel(ctx)
	answered, done := make(chan written, 1), make(chan struct{})
	go func() {
		defer close(done)
		project, err := write(sending, waiter, "")
		answered <- written{project, err}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Until(t, "the write to queue behind the held owner lock", func() (bool, bool) {
		select {
		case w := <-answered:
			t.Fatalf("the write answered %v before it queued behind the held owner lock", w.err)
		default:
		}
		var queued bool
		if err := holder.QueryRow(ctx, `
			select exists (select 1 from pg_locks where pid = $1 and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))
		`, pid).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	_, before := waits()
	select {
	case <-time.After(300 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	w := testwait.Receive(t, "the write to answer once the owner's lock was let go", answered)
	if w.err != nil {
		t.Fatalf("write behind the held owner lock: %v", w.err)
	}
	if w.project != "TIM" {
		t.Errorf("the owner row's callback read the project %q behind the held lock, want TIM", w.project)
	}
	if count, seconds := waits(); count != 2 || seconds-before < 0.3 {
		t.Errorf("the owner lock behind a 0.3 s hold waited %g s (%d waits in all); want at least 0.3 s", seconds-before, count)
	}
}
