//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

type busyStoredPass struct {
	*everyMove
	numbers []int
	judged  *queryCount
	holder  pgx.Tx
	ended   chan error
}

func startBusyStoredPass(t *testing.T, busy int, moving ...int) *busyStoredPass {
	t.Helper()
	p := &busyStoredPass{everyMove: newEveryMove(t), numbers: []int{2331, 2332, 2333, 2334, 2335, 2336}, ended: make(chan error, 1)}
	for _, number := range p.numbers {
		pull, issue := firstSourcePull{title: "feat: walked", branch: "topic", commits: []string{"Do the work"}, merged: true}, (*string)(nil)
		if slices.Contains(moving, number) {
			pull.branch, issue = "legion/gdgt-48", &p.issues.own
		}
		storeFirstSourceDelivery(t, p.ctx, p.pool, number, pull, issue)
	}
	p.defaultRepository(nil)
	if before := p.checked(); before != 0 {
		t.Fatalf("%d of the rows were judged before the pass, want none", before)
	}
	attributor := NewAttributor()
	p.judged = &queryCount{sql: attributor.batchQuery}
	pool := storetest.Traced(t, p.pool, p.judged, nil)
	limits := pool.TurnLimits()
	limits.GiveWay, limits.Round, limits.Partial = -1, time.Millisecond, 20*time.Millisecond
	pool.SetTurnLimitsForTest(limits)
	var err error
	if p.holder, err = p.pool.Begin(p.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.holder.Rollback(context.Background()) })
	if err := LockPullRequestHead(p.ctx, p.holder, "acme/gadgets", busy); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := attributor.AttributePullRequests(p.ctx, pool, p.broker, AttributionResolveBatch)
		p.ended <- err
	}()
	return p
}

func (p *busyStoredPass) checked() (rows int) {
	p.t.Helper()
	if err := p.pool.QueryRow(p.ctx, `select count(*) from delivery_pull_requests where number = any($1) and attribution_checked_at is not null`, p.numbers).Scan(&rows); err != nil {
		p.t.Fatalf("count the judged rows: %v", err)
	}
	return rows
}

func TestAStoredPassBehindABusyPullRequestStillJudgesItsWholeBatch(t *testing.T) {
	t.Parallel()
	p := startBusyStoredPass(t, 2333, 2333)
	testwait.Eventually(t, "the pass to begin again behind the busy pull request", func() bool { return p.judged.seen.Load() >= 2 })
	if err := p.holder.Commit(p.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass", p.ended); err != nil {
		t.Fatal(err)
	}
	if rows := p.checked(); rows != len(p.numbers) {
		t.Errorf("the pass judged %d of %d rows, want all: one of them moves, off one issue", rows, len(p.numbers))
	}
}

func TestAStoredPassGoesOnWithWhatABusyPullRequestKeptFromIt(t *testing.T) {
	t.Parallel()
	p := startBusyStoredPass(t, 2333, 2331, 2332, 2333, 2334, 2335)
	testwait.Eventually(t, "the pass to store the two rows before the busy pull request", func() bool { return p.checked() == 2 })
	beside, err := p.pool.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, number := range []int{2334, 2335} {
		if err := LockPullRequestHead(p.ctx, beside, "acme/gadgets", number); err != nil {
			t.Fatalf("take the head of #%d while the pass waits for another one: %v", number, err)
		}
	}
	if err := errors.Join(beside.Rollback(p.ctx), p.holder.Commit(p.ctx)); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass, once the busy pull request is free", p.ended); err != nil {
		t.Fatal(err)
	}
	if rows := p.checked(); rows != len(p.numbers) {
		t.Errorf("the pass judged %d of %d rows, want all in the same run", rows, len(p.numbers))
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
		if kept := upToLocks(judged, most); len(kept) != want {
			t.Errorf("a pass that may lock %d issues keeps %d rows, want %d", most, len(kept), want)
		}
	}
}
