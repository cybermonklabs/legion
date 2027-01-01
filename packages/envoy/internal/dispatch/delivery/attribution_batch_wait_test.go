//go:build testhooks

package delivery

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type queryCount struct {
	sql  string
	seen atomic.Int32
}

func (c *queryCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == c.sql {
		c.seen.Add(1)
	}
	return ctx
}

func (*queryCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAStoredPassBehindABusyPullRequestStillJudgesItsWholeBatch(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	numbers := []int{2331, 2332, 2333, 2334, 2335, 2336}
	for index, number := range numbers {
		pull, issue := firstSourcePull{title: "feat: walked", branch: "topic", commits: []string{"Do the work"}, merged: true}, (*string)(nil)
		if index == 2 {
			pull.branch, issue = "legion/gdgt-48", &m.issues.own
		}
		storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, issue)
	}
	m.defaultRepository(nil)
	checked := func() (rows int) {
		t.Helper()
		if err := m.pool.QueryRow(m.ctx, `select count(*) from delivery_pull_requests where number = any($1) and attribution_checked_at is not null`, numbers).Scan(&rows); err != nil {
			t.Fatalf("count the judged rows: %v", err)
		}
		return rows
	}
	if before := checked(); before != 0 {
		t.Fatalf("%d of the rows were judged before the pass, want none", before)
	}
	attributor := NewAttributor()
	judged := &queryCount{sql: attributor.batchQuery}
	pool := storetest.Traced(t, m.pool, judged, nil)
	limits := pool.TurnLimits()
	limits.GiveWay, limits.Round, limits.Partial = -1, time.Millisecond, 20*time.Millisecond
	pool.SetTurnLimitsForTest(limits)
	holder, err := m.pool.Begin(m.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := LockPullRequestHead(m.ctx, holder, "acme/gadgets", numbers[2]); err != nil {
		t.Fatal(err)
	}
	passed := make(chan error, 1)
	go func() {
		_, err := attributor.AttributePullRequests(m.ctx, pool, m.broker, AttributionResolveBatch)
		passed <- err
	}()
	testwait.Eventually(t, "the pass to begin again behind the busy pull request", func() bool { return judged.seen.Load() >= 2 })
	if err := holder.Commit(m.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass", passed); err != nil {
		t.Fatal(err)
	}
	if rows := checked(); rows != len(numbers) {
		t.Errorf("the pass judged %d of %d rows, want all: one of them moves, off one issue", rows, len(numbers))
	}
}

func TestAStoredPassKeepsTheRowsOfAsManyIssuesAsItMayLock(t *testing.T) {
	t.Parallel()
	stays := storedJudgement{repo: "acme/gadgets"}
	off := func(issue string) storedJudgement {
		return storedJudgement{repo: "acme/gadgets", issue: &issue, write: writeMoveUnheaded}
	}
	judged := []storedJudgement{stays, off("A-1"), stays, off("A-1"), off("A-2"), stays, off("A-3")}
	for most, want := range map[int]int{1: 4, 2: 6, 3: 7} {
		if kept := upToMoves(judged, most); len(kept) != want {
			t.Errorf("a pass that may lock %d issues keeps %d rows, want %d", most, len(kept), want)
		}
	}
}
