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

// ConnForTest is the connection that tx runs on, which a transaction of a Pool refuses to hand out.
// What a test sends there reaches no record of the transaction.
func ConnForTest(tx pgx.Tx) *pgx.Conn { return pgxConnOf(tx) }

// SetWriteOracleForTest has each transaction of a Pool ask oracle before it commits, ahead of its
// steps: conn is its connection, recorded is whether its record holds a write, and statements is what
// it sent. An error rolls the transaction back. restore puts back the oracle that stood before.
func SetWriteOracleForTest(oracle func(ctx context.Context, conn *pgx.Conn, recorded bool, statements []RecordedStatement) error) (restore func()) {
	before := writeOracle
	writeOracle = oracle
	return func() { writeOracle = before }
}
