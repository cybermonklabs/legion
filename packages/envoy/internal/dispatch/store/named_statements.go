package store

import (
	"context"
	"errors"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// NamedStatements is a set of statements a connection prepares under names of their own, which it
// keeps for as long as its session lives, and which a batch then sends by name: pgx sends a name
// its connection has prepared as the statement it names, so PostgreSQL neither parses nor plans it
// again. pgx's own batch describes each statement its connection has not prepared in a round trip
// of its own before the batch, where the parse waits for the lock of each table the statement
// names with no bound of the batch's in force, and it sends a name it does not hold as a
// statement's text, which PostgreSQL cannot parse (42601). So a batch sends the names only on a
// connection marked as holding them (pgconn.PgConn.CustomData, under the set's key):
//
//   - the batch's first statement carries the set's check (Check), which refuses the batch on a
//     connection not marked prepared before pgx sends anything (ErrNamesUnprepared);
//   - on that refusal, and on a batch that finds a name gone since (NeedsPrepare), the caller runs
//     its statements in a transaction whose BEGIN carries their bounds, in the one message pgx
//     sends for a statement with no argument, and prepares the set there first (Prepare), so
//     PostgreSQL parses each statement under those bounds; the connection keeps the names once
//     that transaction ends, so its next batch is one round trip.
//
// The key begins with SessionMarkPrefix, so a reset of the connection's session (resetSession)
// deletes the mark with the statements it drops.
type NamedStatements struct {
	key        string
	statements []NamedStatement
}

// NamedStatement is one statement of a NamedStatements: the name a connection prepares it under,
// and its text.
type NamedStatement struct {
	Name, SQL string
}

// NamedMark is a value of a connection's mark of a NamedStatements, which holds none where nothing
// prepared the set on the connection, or where a reset of the connection's session dropped the
// statements and the mark with them.
type NamedMark string

const (
	// NamedPrepared is the mark of a connection Prepare has prepared every statement of the set on.
	NamedPrepared NamedMark = "prepared"
	// namedStale is the mark of a connection whose batch PostgreSQL answered that a name does not
	// exist (26000), or whose pgx forgot one (42601), since Prepare prepared them: pgx's own list
	// may still name a statement the server dropped, which pgx would answer a prepare of from that
	// list without a message, so the next Prepare deallocates each first.
	namedStale NamedMark = "stale"
)

// ErrNamesUnprepared is a check's refusal (NamedCheck) of a batch on a connection not marked as
// holding the set's statements, before pgx sends anything.
var ErrNamesUnprepared = errors.New("store: the connection has not prepared the batch's named statements")

// NewNamedStatements is the set of statements, whose mark on a connection is keyed by name under
// SessionMarkPrefix.
func NewNamedStatements(name string, statements ...NamedStatement) *NamedStatements {
	return &NamedStatements{key: SessionMarkPrefix + name, statements: statements}
}

// Key is the key of a connection's mark of the set (pgconn.PgConn.CustomData).
func (n *NamedStatements) Key() string { return n.key }

// Prepared answers whether conn is marked as holding every statement of the set.
func (n *NamedStatements) Prepared(conn *pgx.Conn) bool {
	return conn.PgConn().CustomData()[n.key] == NamedPrepared
}

// Prepare prepares each statement of the set on conn and marks conn prepared, unless it is marked
// so already. On a connection marked stale it deallocates each name first, which also drops it
// from pgx's list. Each statement is parsed under whatever bound conn's transaction is under.
func (n *NamedStatements) Prepare(ctx context.Context, conn *pgx.Conn) error {
	marks := conn.PgConn().CustomData()
	if marks[n.key] == NamedPrepared {
		return nil
	}
	stale := marks[n.key] == namedStale
	for _, statement := range n.statements {
		if stale {
			if err := conn.Deallocate(ctx, statement.Name); err != nil {
				return err
			}
		}
		if _, err := conn.Prepare(ctx, statement.Name, statement.SQL); err != nil {
			return err
		}
	}
	marks[n.key] = NamedPrepared
	return nil
}

// NeedsPrepare answers whether err ends a batch whose caller runs its statements again in the
// transaction that prepares the set (Prepare): the set's check refused it (ErrNamesUnprepared), or
// it found a name gone.
func (n *NamedStatements) NeedsPrepare(err error) bool {
	return errors.Is(err, ErrNamesUnprepared) || n.gone(err)
}

// gone answers whether err is a batch's refusal for a name its connection was marked as holding:
// PostgreSQL holds no statement of that name (26000), or pgx no longer names it and sent the name
// as a statement's text, which PostgreSQL cannot parse (42601).
func (n *NamedStatements) gone(err error) bool {
	state := ReadSQLState(err)
	if state.Is(pgerrcode.InvalidSQLStatementName) {
		return true
	}
	var preprocessing pgx.ErrPreprocessingBatch
	if !state.Is(pgerrcode.SyntaxError) || !errors.As(err, &preprocessing) {
		return false
	}
	for _, statement := range n.statements {
		if preprocessing.SQL() == statement.Name {
			return true
		}
	}
	return false
}

// Check is a new check of the set for one batch (NamedCheck).
func (n *NamedStatements) Check() *NamedCheck { return &NamedCheck{names: n} }

// NamedCheck is the pgx.QueryRewriter a batch that sends a set's statements by name queues its
// first statement with: pgx calls it with the connection about to send the batch before it writes
// anything (pgx.Conn's sendBatch), so the check of the connection's mark and the batch are on one
// connection. It keeps that connection, which the batch holds until its results close.
type NamedCheck struct {
	names *NamedStatements
	conn  *pgx.Conn
}

func (c *NamedCheck) RewriteQuery(_ context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	c.conn = conn
	if !c.names.Prepared(conn) {
		return "", nil, ErrNamesUnprepared
	}
	return sql, args, nil
}

// Conn is the connection pgx was about to send the batch on, nil where pgx has not called the
// check.
func (c *NamedCheck) Conn() *pgx.Conn { return c.conn }

// Ended marks the batch's connection stale where err, the batch's, found a name gone, so the next
// Prepare on it deallocates the names first. Its caller calls it before the batch's results close
// and give the connection back.
func (c *NamedCheck) Ended(err error) {
	if c.conn != nil && c.names.gone(err) {
		c.conn.PgConn().CustomData()[c.names.key] = namedStale
	}
}
