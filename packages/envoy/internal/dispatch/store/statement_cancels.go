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

// The outcomes of a dropped statement. Every one but DroppedKept closes the connection.
const (
	// DroppedKept: the server took this process's cancel, the statement ended on a cancel, and the
	// connection serves the next statement.
	DroppedKept DroppedStatementOutcome = iota
	// DroppedEndedFirst: the server took this process's cancel, and the statement had already ended
	// with its result or an error of its own.
	DroppedEndedFirst
	// DroppedCancelUndelivered: the statement ended, and the server did not show that it took this
	// process's cancel: the cancel's connection was reset, or did not close within the bound.
	DroppedCancelUndelivered
	// DroppedCancelRefused: the cancel could not be sent: its own connection was refused or failed
	// first.
	DroppedCancelRefused
	// DroppedPastBound: the statement still ran at the bound.
	DroppedPastBound
	// DroppedConnectionLost: the statement's connection broke before the bound.
	DroppedConnectionLost
	droppedStatementOutcomes
)

func (o DroppedStatementOutcome) String() string {
	return [droppedStatementOutcomes]string{
		DroppedKept:              "kept",
		DroppedEndedFirst:        "ended_first",
		DroppedCancelUndelivered: "cancel_undelivered",
		DroppedCancelRefused:     "cancel_refused",
		DroppedPastBound:         "past_bound",
		DroppedConnectionLost:    "connection_lost",
	}[o]
}

// StatementCancels counts the cancels of one pool's statements since the pool opened.
type StatementCancels struct {
	// Dropped counts the statements whose client left while they ran, by outcome.
	Dropped [droppedStatementOutcomes]int64
	// Foreign counts the statements that a cancel request ended while this process had sent none
	// for the connection (cancelRequested): another session's pg_cancel_backend, or a cancel of an
	// earlier statement that came late.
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
