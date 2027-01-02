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

// TestAWriteWithoutAPlaceKeepsTheNextPlaceFromItsOwnPoolAlone has an earlier write of the request pool that wants a place,
// and a later write for another lock. The later one may take the system pool's free place, and not the one of the earlier write.
func TestAWriteWithoutAPlaceKeepsTheNextPlaceFromItsOwnPoolAlone(t *testing.T) {
	t.Parallel()
	queue, requests := newTurnQueue(TurnLimits{Places: 1}), &requestPlaces{most: 1}
	earlier, later := queue.join(nil, 0, nil), queue.join(nil, 0, nil)
	queue.standsOn(earlier, requests)
	for write, lock := range map[*turn]turnLock{earlier: playLock('e'), later: playLock('l')} {
		if !queue.claim(write, []turnLock{lock}, turnExclusive, false, 0) {
			t.Fatal("a write finds no other write at its lock and may not try it")
		}
		queue.noteFound(write, lock)
		queue.giveBack(write)
	}
	queue.pauseBeforeNextTry(earlier, true)
	if !queue.mayStand(later) {
		t.Error("a write of the system pool waits behind a write of the request pool for a place of its own pool")
	}
	queue.standsOn(later, requests)
	if queue.mayStand(later) {
		t.Error("a later write takes the free place of the request pool before the write that wanted it first")
	}
}
