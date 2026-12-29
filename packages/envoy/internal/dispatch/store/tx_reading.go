package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TextSettingError is a statement refused before it is sent, because the connection's Setting is
// Value: the class of a statement is read from its text as PostgreSQL reads it with
// standard_conforming_strings on and client_encoding UTF8, and with another value of either one a
// backslash can end a string elsewhere, so that the text runs what its class does not say.
type TextSettingError struct{ Setting, Value string }

func (e *TextSettingError) Error() string {
	return fmt.Sprintf("store: a statement is refused while %s is %q, under which Postgres can read its text differently: end the transaction", e.Setting, e.Value)
}

func refuseTextSettings(conn *pgx.Conn) error {
	for _, setting := range [...][2]string{{"standard_conforming_strings", "on"}, {"client_encoding", "UTF8"}} {
		if value := conn.PgConn().ParameterStatus(setting[0]); value != setting[1] {
			return &TextSettingError{Setting: setting[0], Value: value}
		}
	}
	return nil
}

// refuseConn refuses a connection of a pool for a text that the store judges.
func refuseConn(conn *pgx.Conn) error {
	if keepsForeignStatement(conn) {
		return &RefusedMethodError{Method: "a connection that keeps a statement prepared under another text"}
	}
	return refuseTextSettings(conn)
}

func discard(ctx context.Context, conn *pgxpool.Conn) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotRollbackTimeout)
	defer cancel()
	_ = conn.Conn().Close(closing)
	conn.Release()
}

const queryModeKey = "dispatch.store.query_mode"

func queryMode(conn *pgx.Conn) pgx.QueryExecMode {
	data := conn.PgConn().CustomData()
	mode, known := data[queryModeKey].(pgx.QueryExecMode)
	if !known {
		mode = conn.Config().DefaultQueryExecMode
		data[queryModeKey] = mode
	}
	return mode
}

func refuseBatchBegin(batch *pgx.Batch) error {
	if pgx.FailedBatchResults(batch, nil).Tx() == nil {
		return nil
	}
	return &RefusedMethodError{Method: "Batch.BeginTx"}
}

func refuseBatchMode(conn *pgx.Conn, batch *pgx.Batch) error {
	mode := queryMode(conn)
	if mode == pgx.QueryExecModeCacheStatement || batch.Len() == 0 {
		return nil
	}
	if batch.Len() == 1 {
		return refuseWrittenArguments(conn, batch.QueuedQueries[0].Arguments)
	}
	return &RefusedMethodError{Method: "a batch of several statements in the query mode " + mode.String()}
}

// refuseWrittenArguments refuses arguments that pgx would write into the text: it finds the parameters
// with a lexer of its own, which takes the e of where'\' for the start of an escape string, so an
// argument can end a string of the text and run.
func refuseWrittenArguments(conn *pgx.Conn, args []any) error {
	mode, first := queryMode(conn), 0
	for ; first < len(args); first++ {
		given, ok := args[first].(pgx.QueryExecMode)
		if !ok {
			break
		}
		mode = given
	}
	// A mode can also follow a result format, which Query reads as an option and Exec as an argument.
	if first < len(args) && (mode == pgx.QueryExecModeSimpleProtocol || slices.Contains(args[first:], any(pgx.QueryExecModeSimpleProtocol))) {
		return &RefusedMethodError{Method: "an argument in the query mode simple protocol, which pgx writes into the text (use WithLiterals)"}
	}
	return nil
}

func refuseBareBatch(batch *pgx.Batch) error {
	if err := refuseBatchBegin(batch); err != nil {
		return err
	}
	items := batch.QueuedQueries
	last := len(items) - 1
	is := func(item *pgx.QueuedQuery, command string) bool {
		return item.SQL == command && len(item.Arguments) == 0
	}
	own := last > 0 && is(items[0], "begin") && is(items[last], "commit")
	for i, item := range items {
		if own && (i == 0 || i == last) {
			continue
		}
		class, err := admittedClass(item.SQL, item.Arguments)
		if err != nil {
			return err
		}
		if own && class != Read && class != Lock {
			return &TransactionControlError{Command: "begin"}
		}
	}
	return nil
}
