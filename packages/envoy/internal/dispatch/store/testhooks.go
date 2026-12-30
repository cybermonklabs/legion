package store

import (
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func (s *Store) SetClockForTest(c clock.Clock) { s.locking.Clock = c }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// SetTurnLimitsForTest sets the limits of the writers that wait for their turn on p, before its first write.
func (p *Pool) SetTurnLimitsForTest(limits TurnLimits) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.limits = limits
}

// WritersInMemoryForTest is how many writers of p wait for their turn with no connection.
func (p *Pool) WritersInMemoryForTest() int {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	waiting := map[*turn]bool{}
	for _, turns := range p.turns.byLock {
		for _, writer := range turns {
			if writer.state == turnWaiting {
				waiting[writer] = true
			}
		}
	}
	return len(waiting)
}

// WatchOwnerLocksForTest reports each transaction of this process that waits for an owner's lock
// without the owner's turn (Pool.BeginInTurn), each that waits for an advisory lock while its
// opening runs, and each that BeginInTurn opens. The last call's report is the one in force.
func WatchOwnerLocksForTest(report func(TurnSighting)) {
	watchedTurns.Store(&turnWatch{report: report})
}

// WatchEntriesForTest is how many open transactions the watch knows.
func WatchEntriesForTest() (entries int) {
	watchedTurns.Load().openers.Range(func(any, any) bool { entries++; return true })
	return entries
}

// DropWatchEntriesForTest forgets every open transaction the watch knows.
func DropWatchEntriesForTest() { watchedTurns.Load().openers.Clear() }

// PlantWatchEntryForTest leaves conn in the watch as a transaction that never ended would.
func PlantWatchEntryForTest(conn *pgconn.PgConn) {
	watchedTurns.Load().openers.Store(conn, new(turnOpening))
}
