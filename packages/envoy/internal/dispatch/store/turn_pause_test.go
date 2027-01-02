//go:build testhooks

package store

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

type triesCounter struct{ begun atomic.Int64 }

func (c *triesCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "begin") {
		c.begun.Add(1)
	}
	return ctx
}

func (*triesCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *turnProcess) stateOf(owner Owner) (state turnState, waits bool) {
	p.pool.turns.mu.Lock()
	defer p.pool.turns.mu.Unlock()
	for _, writer := range p.pool.turns.byLock[turnLock{owner: owner}] {
		return writer.state, writer.waits[turnLock{owner: owner}]
	}
	return 0, false
}

func (p *turnProcess) pauseForAnHour(owner Owner) {
	p.t.Helper()
	queue := p.pool.turns
	queue.mu.Lock()
	writer := queue.byLock[turnLock{owner: owner}][0]
	queue.longestPause, writer.pause = time.Hour, time.Hour/2
	queue.mu.Unlock()
	testwait.Eventually(p.t, "the writer of "+owner.Key+" to begin its long pause", func() bool {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return writer.pause == time.Hour
	})
}

func TestAWriteWithoutAPlaceTriesSeldomAndTheLongestWaitingTakesAFreedPlace(t *testing.T) {
	t.Parallel()
	const watched, longestPauseAtLeast = 2 * time.Second, 150 * time.Millisecond
	database, issues := openTestStore(t), turnIssues(10)
	tries := &triesCounter{}
	process := newTracedTurnProcess(t, database, "turn-pause", defaultTurnLimits, tries)
	releaseFirst, releaseOthers := holdOutside(t, database, issues[0]), holdOutside(t, database, issues[1:]...)
	first := process.start(turnRequestContext(t), "the writer of "+issues[0].Key, lockEach(issues[0]))
	var others []<-chan turnWriteResult
	for _, issue := range issues[1:8] {
		others = append(others, process.start(turnRequestContext(t), "the writer of "+issue.Key, lockEach(issue)))
	}
	process.awaitCounts("a writer in line for each of eight issues", turnCounts{inLine: 8})
	startWithoutAPlace := func(issue Owner) {
		others = append(others, process.start(turnRequestContext(t), "the writer of "+issue.Key, lockEach(issue)))
		testwait.Eventually(t, "the writer of "+issue.Key+" to have tried", func() bool {
			_, waits := process.stateOf(issue)
			return waits
		})
	}
	startWithoutAPlace(issues[8])
	before, since := tries.begun.Load(), time.Now()
	time.Sleep(watched)
	got, most := tries.begun.Load()-before, 6+int64(time.Since(since)/longestPauseAtLeast)
	if got > most {
		t.Errorf("a write without a place tried %d times in %v, want at most %d", got, time.Since(since), most)
	}

	startWithoutAPlace(issues[9])
	process.pauseForAnHour(issues[8])
	releaseFirst()
	requireTurnCommit(t, process.granted(first, "the writer of "+issues[0].Key))
	process.awaitCounts("the longest waiting writer in the free place", turnCounts{inMemory: 1, inLine: 8})
	if state, _ := process.stateOf(issues[8]); state != turnInLine {
		t.Errorf("the write that waited longest has state %d after a place came free, want %d, in line", state, turnInLine)
	}
	releaseOthers()
	commitEach(t, process, others)
	process.requireNobodyLeft()
}

func TestAWriteThatWaitsForARowTriesSeldom(t *testing.T) {
	t.Parallel()
	const row = `select id from turn_rows where id = 1 for update`
	const watched, longestPauseAtLeast = 2 * time.Second, 150 * time.Millisecond
	database, tries := openTestStore(t), &triesCounter{}
	process := newTracedTurnProcess(t, database, "turn-row-pause", defaultTurnLimits, tries)
	if _, err := database.Pool.Exec(t.Context(), `create table turn_rows as select 1 as id`); err != nil {
		t.Fatal(err)
	}
	lockRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := LockRows(ctx, tx, row)
		return err
	}
	release := takeOutside(t, database, lockRow)
	writer := process.start(turnRequestContext(t), "the writer", lockRow)
	testwait.Eventually(t, "the writer to have tried", func() bool { return tries.begun.Load() > 0 })
	before, since := tries.begun.Load(), time.Now()
	time.Sleep(watched)
	got, most := tries.begun.Load()-before, 6+int64(time.Since(since)/longestPauseAtLeast)
	if got > most {
		t.Errorf("a write that waits for a row tried %d times in %v, want at most %d", got, time.Since(since), most)
	}
	release()
	requireTurnCommit(t, process.granted(writer, "the writer"))
	process.requireNobodyLeft()
}
