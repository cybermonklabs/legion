package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type diagTrace struct {
	began time.Time
	mu    sync.Mutex
	lines []string
}

func (d *diagTrace) add(format string, args ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines = append(d.lines, fmt.Sprintf("%7.3fs ", time.Since(d.began).Seconds())+fmt.Sprintf(format, args...))
}

func diagSQL(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if len(sql) > 60 {
		sql = sql[:60]
	}
	return sql
}

func diagErr(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	if err != nil {
		return err.Error()
	}
	return "ok"
}

func (d *diagTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.add("pid %d start %q", c.PgConn().PID(), diagSQL(data.SQL))
	return ctx
}

func (d *diagTrace) TraceQueryEnd(_ context.Context, c *pgx.Conn, data pgx.TraceQueryEndData) {
	d.add("pid %d end %s", c.PgConn().PID(), diagErr(data.Err))
}

func (d *diagTrace) TraceBatchStart(ctx context.Context, c *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var parts []string
	for _, q := range data.Batch.QueuedQueries {
		parts = append(parts, diagSQL(q.SQL))
	}
	d.add("pid %d batch %q", c.PgConn().PID(), strings.Join(parts, " | "))
	return ctx
}

func (d *diagTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (d *diagTrace) TraceBatchEnd(_ context.Context, c *pgx.Conn, data pgx.TraceBatchEndData) {
	d.add("pid %d batch end %s", c.PgConn().PID(), diagErr(data.Err))
}

// TestTheHeadClaimTryRestoresTheExactLockTimeout pins the successful try's setting restore. The
// head row is then held for longer than the internal 1 ms try, and its later read still waits
// successfully under the earlier timeout rather than leaking the claim's try into the effect.
func TestTheHeadClaimTryRestoresTheExactLockTimeout(t *testing.T) {
	// Not parallel: it holds the head row 2.5 s inside the post-claim read's 4 s lock_timeout.
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	head := attributedHeadRow(197, nil, sourceNone)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	holder, _ := beginOn(t, pool)
	if _, _, err := headIssueBefore(ctx, holder, head.Repo, head.Number); err != nil {
		t.Fatal(err)
	}
	tx, pid := beginOn(t, pool)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '4s'`); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if claimed, err := claimEffect(withDeliveryID(ctx, "restore-head-claim-timeout"), tx, effectPullRequestHead); err != nil || !claimed {
		t.Fatalf("claim = %t, error %v", claimed, err)
	}
	if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&after); err != nil || after != before {
		t.Fatalf("lock_timeout after claim = %q, error %v; want exactly %q", after, err, before)
	}
	read := make(chan error, 1)
	go func() {
		_, _, err := headIssueBefore(ctx, tx, head.Repo, head.Number)
		read <- err
	}()
	awaitBlocked(t, pool, pid, "the post-claim head read")
	time.Sleep(2500 * time.Millisecond)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the post-claim head read", read); err != nil {
		t.Fatalf("the head read inherited the short claim timeout: %v", err)
	}
}

// TestCancellingAHeadClaimProbeLeavesNoClaimOrBackend cancels only once a rollback-only probe
// has waited longer than the 1 ms effect try. The caller gets its context error, no effect or
// claim commits, and no backend or acquired connection remains from the cancelled invocation.
func TestCancellingAHeadClaimProbeLeavesNoClaimOrBackend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, base := database.Pool, t.Context()
	old, _ := beginOn(t, pool)
	const delivery = "cancelled-head-claim"
	if _, err := old.Exec(base, beforeClaimEffect, delivery, effectPullRequestHead); err != nil {
		t.Fatal(err)
	}
	const name = "dispatch-cancelled-head-probe"
	writer := headWriterPool(t, pool, newHeadWriteTrace(""), name)
	acquired := writer.Stat().AcquiredConns()
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- UpsertPullRequestHead(withDeliveryID(ctx, delivery), writer, nil, attributedHeadRow(198, nil, sourceNone))
	}()
	testwait.Until(t, "a rollback-only claim probe to wait", func() (bool, bool) {
		var probing bool
		if err := pool.QueryRow(base, `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1
			  and cardinality(pg_blocking_pids(pid)) > 0
			  and clock_timestamp() - xact_start > interval '10 milliseconds')`, name).Scan(&probing); err != nil {
			t.Fatal(err)
		}
		return probing, probing
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled head write", done); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrHeadNotStored) {
		t.Fatalf("cancelled head write = %v, want context cancellation wrapped with ErrHeadNotStored", err)
	}
	if err := old.Rollback(base); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the cancelled probe to release its backend", func() (bool, bool) {
		var live int
		if err := pool.QueryRow(base, `select count(*) from pg_stat_activity
			where datname = current_database() and application_name = $1 and xact_start is not null`, name).Scan(&live); err != nil {
			t.Fatal(err)
		}
		released := live == 0 && writer.Stat().AcquiredConns() == acquired
		return released, released
	})
	var claims, heads int
	if err := pool.QueryRow(base, `select
		(select count(*) from applied_deliveries where delivery_id = $1),
		(select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 198)`, delivery).Scan(&claims, &heads); err != nil {
		t.Fatal(err)
	}
	if claims != 0 || heads != 0 {
		t.Fatalf("cancel left %d claims and %d head rows, want neither", claims, heads)
	}
	if err := UpsertPullRequestHead(withDeliveryID(base, delivery), writer, nil, attributedHeadRow(198, nil, sourceNone)); err != nil {
		t.Fatalf("a redelivery after cancellation: %v", err)
	}
}

// TestAHeadClaimProbeBoundsSuccessiveOlderWriters puts a second earlier-build claim writer
// behind a first before starting this build's head write. Each older writer holds the claim for
// less than SessionLockTry, but together they outlast it. Every probe remains bounded over the
// successive conflicts, rolls back, and the effect eventually commits exactly one claim.
func TestAHeadClaimProbeBoundsSuccessiveOlderWriters(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over two holds of 1.2 s.
	const each = 1200 * time.Millisecond
	if store.SessionLockTry <= each {
		t.Fatal("the older-writer hold must be shorter than one probe")
	}
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	const delivery = "successive-head-claim-writers"
	h, _ := beginOn(t, pool)
	if _, err := h.Exec(ctx, beforeClaimEffect, delivery, effectPullRequestHead); err != nil {
		t.Fatal(err)
	}
	diag := &diagTrace{began: time.Now()}
	defer func() {
		diag.mu.Lock()
		defer diag.mu.Unlock()
		for _, line := range diag.lines {
			t.Log("diag " + line)
		}
	}()
	w1, pid := beginOn(t, pool)
	granted := make(chan error, 1)
	go func() {
		tag, err := w1.Exec(ctx, beforeClaimEffect, delivery, effectPullRequestHead)
		diag.add("w1 insert returned rows=%d err=%v", tag.RowsAffected(), err)
		granted <- err
	}()
	awaitBlocked(t, pool, pid, "the second earlier claim writer")
	const name = "dispatch-successive-head-claim-probes"
	writer := storetest.Traced(t, pool, diag, map[string]string{"application_name": name})
	stop := sampleNamed(t, pool, name)
	done := make(chan error, 1)
	go func() {
		done <- UpsertPullRequestHead(withDeliveryID(ctx, delivery), writer, nil, attributedHeadRow(199, nil, sourceNone))
	}()
	testwait.Until(t, "the new head write's claim probe to wait", func() (bool, bool) {
		var queued bool
		if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1
			  and cardinality(pg_blocking_pids(pid)) > 0)`, name).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	diag.add("test saw the head write wait")
	time.Sleep(each)
	diag.add("h rollback sent")
	if err := h.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	diag.add("h rolled back")
	if err := testwait.Receive(t, "the second older claim writer", granted); err != nil {
		t.Fatal(err)
	}
	diag.add("test received w1")
	time.Sleep(each)
	diag.add("w1 rollback sent")
	if err := w1.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	diag.add("w1 rolled back")
	if err := testwait.Receive(t, "the head effect after both older writers", done); err != nil {
		t.Fatal(err)
	}
	diag.add("head write returned")
	seen := stop()
	t.Logf("diag sampler waiting=%v writing=%v longest=%s", seen.waiting, seen.writing, seen.longest)
	requireShortWaiter(t, seen)
	if len(seen.waiting) < 2 {
		t.Fatalf("only saw claim wait virtualtransactions %v, want at least two bounded probes", seen.waiting)
	}
	var claims int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = $1`, delivery).Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("claims after successive older writers = %d, error %v; want one", claims, err)
	}
}
