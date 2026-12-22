package graphcensus

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each read of the object pass's rows - a batch of a kind's rows its marker does not mark
// (readObjectNodes) and the count of those left (countUnmarked) - runs in the pipeline objectRead
// builds, read-only under objectReadStatementTimeout rather than the role's default, which the
// messages' read has run past. The messages' count, the read production measured longest, is sent
// through objectRead with a read of the settings queued after it, in the same implicit
// transaction, so they are read where the count ran. The pool's own are the role's default and
// read-write after: the settings end with the pipeline's transaction.
func TestTheObjectPassReadsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var messages objectKind
	for _, kind := range objectKinds {
		if kind.kind == graphstore.KindMessage {
			messages = kind
		}
	}
	if timeout, readOnly := objectReadSettings(t, database.Pool, "on the pool before the read"); timeout != store.RoleStatementTimeout || readOnly {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %t on the pool before the read, want the role's default %s, read-write, or this test reads nothing",
			timeout, readOnly, store.RoleStatementTimeout)
	}

	var remaining int64
	batch := objectRead(`select count(*) from (`+messages.read+`) as remaining`, []any{messages.start, nil}, func(rows pgx.Rows) error {
		var err error
		remaining, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		return err
	})
	var timeout time.Duration
	var readOnly bool
	batch.Queue(objectReadSettingsSQL).QueryRow(func(row pgx.Row) error {
		return scanObjectReadSettings(row, &timeout, &readOnly)
	})
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("count the messages their marker does not mark: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("%d messages their marker does not mark on an empty store, want 0", remaining)
	}
	if timeout != objectReadStatementTimeout || !readOnly {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %t where the object pass's read ran, want its own bound, %s, read-only",
			timeout, readOnly, objectReadStatementTimeout)
	}

	if timeout, readOnly := objectReadSettings(t, database.Pool, "on the pool after the read"); timeout != store.RoleStatementTimeout || readOnly {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %t on the pool after the read, want the role's default %s, read-write: neither must follow a pooled connection",
			timeout, readOnly, store.RoleStatementTimeout)
	}
}

// objectReadSettingsSQL reads the statement_timeout in force, in milliseconds, and whether the
// transaction is read-only.
const objectReadSettingsSQL = `select (select setting::bigint from pg_settings where name = 'statement_timeout'), current_setting('transaction_read_only') = 'on'`

// scanObjectReadSettings scans objectReadSettingsSQL's row into timeout and readOnly.
func scanObjectReadSettings(row pgx.Row, timeout *time.Duration, readOnly *bool) error {
	var milliseconds int64
	if err := row.Scan(&milliseconds, readOnly); err != nil {
		return err
	}
	*timeout = time.Duration(milliseconds) * time.Millisecond
	return nil
}

// objectReadSettings reads objectReadSettingsSQL on q; where says where for a failure.
func objectReadSettings(t *testing.T, q store.Queryer, where string) (timeout time.Duration, readOnly bool) {
	t.Helper()
	if err := scanObjectReadSettings(q.QueryRow(context.Background(), objectReadSettingsSQL), &timeout, &readOnly); err != nil {
		t.Fatalf("read statement_timeout and transaction_read_only %s: %v", where, err)
	}
	return timeout, readOnly
}
