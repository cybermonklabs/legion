// Package txrecord carries test observation data without linking its harness into the server.
package txrecord

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

// Statement is the caller's original SQL and the class the store assigned to it.
type Statement struct {
	SQL   string
	Class sqlclass.Class
}

// Lock describes a lock acquired during a statement, using PostgreSQL's lock names.
type Lock struct {
	Type     string `json:"type"`
	Mode     string `json:"mode"`
	Relation string `json:"relation,omitempty"`
	RelKind  string `json:"relkind,omitempty"`
	Identity string `json:"identity,omitempty"`
	// Unresolved marks a lock on a relation that the census's own connection cannot find in
	// pg_class: one the observed transaction created and has not committed. Its name and kind are
	// unknown, and Identity still carries its database's and its own OID.
	Unresolved bool `json:"unresolved,omitempty"`
}

// Observation holds a statement's command tag, row count, XID status, and newly held locks.
type Observation struct {
	Command string `json:"command"`
	Rows    int64  `json:"rows"`
	XID     bool   `json:"xid"`
	Locks   []Lock `json:"locks,omitempty"`
}

// Oracle inspects the driver transaction just before its outer COMMIT.
type Oracle func(context.Context, pgx.Tx, bool, []Statement) error

// Census receives each classified SQL text and, when enabled and available, what it did.
type Census struct {
	Record func(Statement, *Observation)
	// Sample reads what the backend behind the connection holds: whether it holds a transaction ID,
	// and its granted locks. It reads them through a connection of the census's own and sends
	// nothing on the connection it observes, so a statement there meets no statement of the
	// census's, under whatever statement_timeout its transaction set.
	Sample func(context.Context, *pgx.Conn) (bool, []Lock, error)
	// Release closes the census's own connection to the database the configuration names, if it
	// holds one, and returns once that connection's backend has ended: the store calls it as a pool
	// closes, since Postgres neither copies nor drops a database a session is connected to.
	Release func(*pgx.ConnConfig)
	// Failed receives a statement whose sample failed, with the sample's error. A census with a
	// Sample needs it: the store never drops a sample's failure, and the census run fails on it.
	Failed func(Statement, error)
}

const OracleComment = "/* dispatch write oracle */"
const CensusComment = "/* dispatch class census */"
