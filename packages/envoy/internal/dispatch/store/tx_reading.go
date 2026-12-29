package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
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

func refusePoolConn(ctx context.Context, conn *pgx.Conn) error {
	err := refuseTextSettings(conn)
	if err != nil {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotRollbackTimeout)
		defer cancel()
		_ = conn.Close(closing)
	}
	return err
}

const batchModeKey = "dispatch.store.batch_mode"

func refuseBatchMode(conn *pgx.Conn, batch *pgx.Batch) error {
	if batch.Len() < 2 {
		return nil
	}
	data := conn.PgConn().CustomData()
	mode, known := data[batchModeKey].(pgx.QueryExecMode)
	if !known {
		mode = conn.Config().DefaultQueryExecMode
		data[batchModeKey] = mode
	}
	if mode != pgx.QueryExecModeCacheStatement {
		return &RefusedMethodError{Method: "a batch of several statements in the query mode " + mode.String()}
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
