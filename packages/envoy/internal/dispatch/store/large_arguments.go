package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

const largeArgumentBytes = 64 << 10

const keptArgumentSlots = 64

const leftBehindKey = "dispatch.store.leftBehind"

type leftBehind struct {
	largeArguments bool
	preparation    bool
	statements     int
	cached         int
}

func leftBehindOn(conn *pgx.Conn) *leftBehind {
	custom := conn.PgConn().CustomData()
	left, ok := custom[leftBehindKey].(*leftBehind)
	if !ok {
		left = &leftBehind{cached: conn.Config().StatementCacheCapacity}
		custom[leftBehindKey] = left
	}
	return left
}

func (left *leftBehind) any() bool { return left.largeArguments || left.preparation }

// ClearArguments is the text a tracer sees when a connection gives back, at its release or before a
// COMMIT, what its statements left on it: a large statement's arguments, and the prepared statements
// that an error ended or a full cache evicted. PostgreSQL never gets it: in QueryExecModeExec pgx
// writes a statement's arguments over the last ones it kept before it sends anything, so nil arguments
// ahead of one that does not encode clear them on this side. The pool's own mode would prepare the
// text first.
//
// pgx closes such a prepared statement only at the connection's next use, in a round trip on that
// caller's context, and closes the connection where BEGIN or COMMIT then meets a context that ended
// meanwhile. On a pool that serves requests (cancelOnRequestAbort) the release and a transaction's Commit
// take that round trip themselves, so no request loses the connection by leaving during it: the release
// within AbortedStatementBound, and Commit on its caller's context, whose deadline it must not outlast and
// whose client's end the abort handler meets. pgx tells no tracer that it evicted a statement, so each
// of the two clears once the connection has sent more statements than its cache holds. The other pools
// close a connection on an ended context anyway, and a health probe must not wait past its own bound.
const ClearArguments = "clear the connection's kept arguments"

var errUnsent = errors.New("store: the argument that keeps ClearArguments from being sent")

type unsentArgument struct{}

func (unsentArgument) Value() (driver.Value, error) { return nil, errUnsent }

type argumentReleaser struct{}

func withArgumentRelease(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return argumentReleaser{}
	}
	return multitracer.New(tracer, argumentReleaser{})
}

func (argumentReleaser) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	markLargeArguments(conn, data.Args)
	markFullStatementCache(conn, 1)
	return ctx
}

func (argumentReleaser) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	noteCommitStored(ctx, data)
	markFailedStatement(conn, data.Err)
}

func (argumentReleaser) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			markLargeArguments(conn, queued.Arguments)
		}
		markFullStatementCache(conn, data.Batch.Len())
	}
	return ctx
}

func (argumentReleaser) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (argumentReleaser) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	markFailedStatement(conn, data.Err)
}

func (argumentReleaser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if left, ok := data.Conn.PgConn().CustomData()[leftBehindKey].(*leftBehind); !ok || !left.any() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), AbortedStatementBound)
	defer cancel()
	if err := clearConnection(ctx, data.Conn, 'I'); err != nil {
		slog.Warn("dispatch: a released connection could not give back what its statements left, so it is closed",
			"error", err)
		closeTransportFirst(data.Conn)
	}
}

func clearConnection(ctx context.Context, conn *pgx.Conn, status byte) error {
	left, ok := conn.PgConn().CustomData()[leftBehindKey].(*leftBehind)
	if !ok || !left.any() || conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != status {
		return nil
	}
	args := []any{pgx.QueryExecModeExec}
	if left.largeArguments {
		args = append(args, make([]any, keptArgumentSlots)...)
	}
	args = append(args, unsentArgument{})
	if _, err := conn.Exec(ctx, ClearArguments, args...); !errors.Is(err, errUnsent) {
		return err
	}
	left.largeArguments, left.preparation = false, false
	return nil
}

func largeArguments(args []any) bool {
	size := 0
	for _, arg := range args {
		counted, _ := knownArgumentBytes(arg, 0)
		size += counted
	}
	return size > largeArgumentBytes
}

func markLargeArguments(conn *pgx.Conn, args []any) {
	if largeArguments(args) {
		leftBehindOn(conn).largeArguments = true
	}
}

func knownArgumentBytes(arg any, elementBytes int) (int, bool) {
	switch value := arg.(type) {
	case string:
		return len(value), true
	case []byte:
		return len(value), true
	case json.RawMessage:
		return len(value), true
	case *string:
		if value == nil {
			return 0, true
		}
		return len(*value), true
	case *[]byte:
		if value == nil {
			return 0, true
		}
		return len(*value), true
	case textWithRoom:
		return len(value.text), true
	case []string:
		size := 0
		for _, element := range value {
			size += elementBytes + len(element)
		}
		return size, true
	case []*string:
		size := 0
		for _, element := range value {
			size += elementBytes
			if element != nil {
				size += len(*element)
			}
		}
		return size, true
	case [][]byte:
		size := 0
		for _, element := range value {
			size += elementBytes + len(element)
		}
		return size, true
	}
	return 0, false
}

func markFailedStatement(conn *pgx.Conn, err error) {
	if err != nil && servesRequests(conn) {
		leftBehindOn(conn).preparation = true
	}
}

func markFullStatementCache(conn *pgx.Conn, statements int) {
	if !servesRequests(conn) {
		return
	}
	left := leftBehindOn(conn)
	left.statements += statements
	if left.statements > left.cached {
		left.preparation = true
	}
}

func servesRequests(conn *pgx.Conn) bool {
	_, serves := conn.PgConn().CustomData()[requestAbortKey]
	return serves
}
