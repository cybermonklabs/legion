//go:build testhooks

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

// TestHooksListener returns the test-hook fan-out's own connection, as Dedicated does. It is no row
// of the pool table, so ListenerConnections counts what production holds.
func (p *Pool) TestHooksListener(ctx context.Context) (*pgx.Conn, error) {
	return p.Dedicated(ctx, p.applicationName("dispatch-test-hooks"))
}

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
	_, inMemory := p.WritersWaitingForTest()
	return inMemory
}

// WritersWaitingForTest is, at one moment, how many writers of p wait for their turn in Postgres's
// line and how many wait with no connection.
func (p *Pool) WritersWaitingForTest() (inLine, inMemory int) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	seen := map[*turn]bool{}
	for _, turns := range p.turns.byLock {
		for _, writer := range turns {
			if seen[writer] {
				continue
			}
			seen[writer] = true
			switch writer.state {
			case turnWaiting:
				inMemory++
			case turnInLine:
				inLine++
			case turnTrying, turnWorking:
			}
		}
	}
	return inLine, inMemory
}
