package advisorystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// KeyStatement is one statement that tries, or waits for, keys of several takes of one row, or of
// the three owner rows together (TryKeys, WaitKeys), which a caller queues on a batch of its own
// (Batch.QueueKeys, store's LockBatch.QueueKeys). The registry builds its text from the row's key
// form, with the elements of an array of the keys' inputs in place of the input, so each row has
// one text for a wait and one for each mode it tries in, whatever the number of keys, and the
// statement cache holds one entry for each. The three owner rows share those texts: each row's key
// hashes the owner's kind and key ("issue:ACME-1") under one namespace, so their statements bind
// and hash that whole key. The registry sends one probe statement of its own right before it, and
// no lift and no save or restore around it (Batch.QueueKeys): it waits under the statement_timeout
// in force, and its own rows carry the server's clock.
type KeyStatement struct {
	row     *Row
	tries   bool
	sql     string
	inputs  []string
	shared  []bool
	members []string
	modes   []Mode
	site    takeSite
}

var keyProbeSQL = `select 1`

type keyOutcome uint8

const (
	keyUnanswered keyOutcome = iota
	keyProbed
	keyNotRun
	keyNotRead
	keyRan
)

// KeyAnswer is what a KeyStatement answered, which its own callback fills as its batch's results
// are read (Batch.QueueKeys).
type KeyAnswer struct {
	statement KeyStatement
	outcome   keyOutcome
	calls     int
	listed    []int
	granted   []int
	members   map[string]bool
	err       error
	attempt   attempt
	rewriter  keyRewriter
	part      *sentPart
	ctx       context.Context
	conn      *pgx.Conn
	clock     *writeClock
	clockPart uint64
	begun     time.Time
	grant     time.Time
}

func (a *KeyAnswer) grants(member string) bool {
	if a.members == nil {
		a.members = make(map[string]bool, len(a.granted))
		for _, i := range a.granted {
			a.members[a.statement.members[i]] = true
		}
	}
	return a.members[member]
}

type keyRewriter struct{ answer *KeyAnswer }

// RewriteQuery leaves the statement unchanged and, in a part with no takes, arms the write clock of
// the pgx batch that carries it, or shares the arm of a statement queued before it in that batch.
// It notes how many callbacks of its part ran before that pgx batch.
func (r *keyRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	a := r.answer
	a.ctx, a.conn = ctx, conn
	if a.part != nil {
		a.calls = a.part.calls
	}
	if a.part == nil || !a.part.timed {
		if clock := writeClockOf(conn.PgConn().Conn()); clock != nil {
			a.clock, a.clockPart = clock, clock.armShared(conn)
		}
	}
	return sql, args, nil
}

func (a *KeyAnswer) probe(results pgx.BatchResults) error {
	a.part.called()
	_, err := results.Exec()
	switch {
	case a.conn == nil:
	case err != nil:
		a.unrun(err)
	default:
		a.outcome = keyProbed
	}
	return nil
}

func (a *KeyAnswer) unrun(err error) {
	var server *pgconn.PgError
	a.outcome = keyNotRead
	switch {
	case a.conn == nil, a.conn.IsClosed(), a.part.calls == a.calls,
		errors.As(err, &server) && !a.part.seen,
		pgconn.SafeToRetry(err) && !pipelined(a.conn):
		a.outcome = keyNotRun
	}
	a.part.unrun(&a.attempt, a.state(), err)
}

func (a *KeyAnswer) state() *connection {
	if a.conn == nil {
		return nil
	}
	state, _ := a.conn.PgConn().CustomData()[stateKey].(*connection)
	return state
}
