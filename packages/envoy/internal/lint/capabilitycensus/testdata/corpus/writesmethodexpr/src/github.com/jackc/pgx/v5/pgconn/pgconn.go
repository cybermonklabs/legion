// Package pgconn stands in for pgconn's error, whose code and constraint a write's mapping reads,
// and for the connection beneath a pgx.Conn, whose ExecParams sends SQL past pgx's statements.
package pgconn

import "context"

type PgError struct {
	Code           string
	ConstraintName string
	Message        string
}

func (e *PgError) Error() string { return e.Message }

type CommandTag struct{}

// PgConn is the connection beneath a pgx.Conn.
type PgConn struct{}

// ExecParams sends sql with its parameters, and answers the reader of its result.
func (*PgConn) ExecParams(ctx context.Context, sql string, paramValues [][]byte, paramOIDs []uint32, paramFormats []int16, resultFormats []int16) *ResultReader {
	return &ResultReader{}
}

// ResultReader reads the result of one statement ExecParams sent.
type ResultReader struct{}

// Close reads the rest of the result, and answers its command tag and the statement's error.
func (*ResultReader) Close() (CommandTag, error) { return CommandTag{}, nil }
