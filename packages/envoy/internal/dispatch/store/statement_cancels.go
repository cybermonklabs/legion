package store

import (
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DroppedStatementOutcome is what became of the connection of a statement whose client left while
// it ran (AbortedStatementBound).
type DroppedStatementOutcome int

const (
	droppedKept DroppedStatementOutcome = iota
	droppedCancelUndelivered
	droppedCancelRefused
	droppedPastBound
	droppedConnectionLost
	droppedStatementOutcomes
)

// DroppedKept is the outcome of a dropped statement whose connection the pool keeps.
const DroppedKept = droppedKept

func (o DroppedStatementOutcome) String() string {
	return [droppedStatementOutcomes]string{
		droppedKept:              "kept",
		droppedCancelUndelivered: "cancel_undelivered",
		droppedCancelRefused:     "cancel_refused",
		droppedPastBound:         "past_bound",
		droppedConnectionLost:    "connection_lost",
	}[o]
}

// StatementCancels counts the cancels of one pool's statements since the pool opened: Dropped the
// statements whose client left while they ran, by outcome, and Foreign those that a cancel request
// ended while this process had sent none for the connection, such as another session's
// pg_cancel_backend or a cancel of an earlier statement that came late. A cancel request is known by
// the server's English message, so a server with another lc_messages adds nothing to Foreign.
type StatementCancels struct {
	Dropped [droppedStatementOutcomes]int64
	Foreign int64
}

type cancelCounts struct {
	dropped [droppedStatementOutcomes]atomic.Int64
	foreign atomic.Int64
}

func (c *cancelCounts) read() *StatementCancels {
	read := &StatementCancels{Foreign: c.foreign.Load()}
	for outcome := range c.dropped {
		read.Dropped[outcome] = c.dropped[outcome].Load()
	}
	return read
}

type poolCancels struct {
	mu     sync.Mutex
	byPool map[string]*cancelCounts
}

func (c *poolCancels) countAs(pool string, config *pgxpool.Config) {
	config.ConnConfig.BuildContextWatcherHandler = func(pgConn *pgconn.PgConn) ctxwatch.Handler {
		return newRequestAbort(pgConn, c.of(pool))
	}
}

func (c *poolCancels) of(pool string) *cancelCounts {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := c.byPool[pool]
	if counts == nil {
		counts = &cancelCounts{}
		if c.byPool == nil {
			c.byPool = map[string]*cancelCounts{}
		}
		c.byPool[pool] = counts
	}
	return counts
}

func (c *poolCancels) read(pool string) *StatementCancels {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	counts := c.byPool[pool]
	c.mu.Unlock()
	if counts == nil {
		return nil
	}
	return counts.read()
}
