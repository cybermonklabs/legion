package store

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

const largeArgumentBytes = 64 << 10

const keptArgumentSlots = 64

const argumentReleaseTimeout = time.Second

const largeArgumentsKey = "dispatch.store.largeArguments"

// argumentReleaser makes a pooled connection give back the encoded arguments of its last large
// statement when it returns to its pool. pgx v5.13.0 keeps them otherwise. Its builder encodes a
// statement's arguments into one buffer and keeps a slice with one pointer into that buffer per
// argument (extended_query_builder.go:118-134). Each build starts by resetting the builder, and a
// statement run on its own resets it again after it (extended_query_builder.go:21-22 and 96-116,
// from conn.go:612, 623, 634, 891 and 1083); a batch's queries are built one after another and the
// last one's arguments stay in place (conn.go:1252-1267). The reset drops a buffer over 256 bytes,
// but it keeps the slice, cut to length zero, while the slice holds 64 or fewer, and the old
// pointers in it still hold the buffer. Only the next statement that encodes at least as many
// arguments overwrites them all. A statement with no arguments encodes none: Exec runs it on the
// simple protocol (conn.go:524-525). pgxpool keeps an idle connection for 30
// minutes, so each of the shared pool's connections held its last large write that long. CI's
// dispatch-memory job found the server's live heap at rest 14.1% above its level before eight
// runs (396 MiB against 347 MiB), and the growth was in
// pgtype.encodePlanJSONCodecEitherFormatByteSlice.Encode.
//
// Measured on the test Postgres: after a statement with one 8 MiB argument, the live heap stays
// 8 MiB up, and one `select $1::int` brings it back. After a statement of three arguments whose
// second is 8 MiB, `select $1::int` leaves it 8 MiB up, and three NULL arguments bring it back. A
// statement of 100 arguments keeps nothing.
//
// So the tracer marks a connection when a statement, or a query of a batch, has arguments over
// largeArgumentBytes. The mark, in the connection's CustomData, is how many arguments that
// statement had, keptArgumentSlots at most. When the connection is released, the tracer runs one
// statement of that many NULL arguments on it. pgx encodes a NULL as nothing, so the statement
// overwrites every kept pointer and keeps nothing itself. A connection with no mark costs one map
// read at its release.
//
// It is a pgxpool.ReleaseTracer, not the pool's AfterRelease. pgxpool runs a set AfterRelease on a
// goroutine of its own at every release, and takes the connection back only when it returns
// (pgxpool/conn.go:52-66). Every release would start a goroutine and finish late, and ConnectionUseOf
// would count a released connection as still in use. TraceRelease runs at the start of Release, on
// the caller's goroutine (pgxpool/conn.go:28-30), so only a marked connection's release waits: for
// the one round trip of the overwrite, 0.35 ms mean and 1.2 ms p99 over 1000 runs on the test
// Postgres. A connection whose overwrite fails is closed, with a warning naming the error, and
// Release destroys a closed connection (pgxpool/conn.go:32-38) rather than keep its arguments.
//
// Open installs it on the shared pool's configuration (withArgumentRelease). Every pool opened from
// a copy of that configuration has it too: every purpose pool (PurposePool.Open), the ones a serving
// process opens listed in cmd/dispatch (budgetedPools) with its health pool beside them, and the
// process registry's pool (processes.Register). The listener pool's connections are hijacked
// and never released, so no overwrite runs on them. A test pool that storetest.Traced opens
// replaces the tracer, so it has no overwrite.
//
// Only arguments whose size the tracer reads cheaply count: strings, byte slices and raw JSON,
// pointers to strings and byte slices, and slices of strings, of pointers to strings or of byte
// slices (knownArgumentBytes). A value pgx encodes by marshalling it, such as a struct for a jsonb
// column, does not count. api's TestNoLargeStoreWritePassesAnArgumentTheReleaseCannotCount drives
// each write that carries a client's text, a document, an upload, a stored tree or an
// architecture note and holds them to the counted kinds; the dashboard's asset publish, which it
// cannot drive, binds each asset as bytes (dashboard.storeAssets).
type argumentReleaser struct{}

func withArgumentRelease(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return argumentReleaser{}
	}
	return multitracer.New(tracer, argumentReleaser{})
}

func (argumentReleaser) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	markLargeArguments(conn, data.Args)
	return ctx
}

func (argumentReleaser) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (argumentReleaser) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			markLargeArguments(conn, queued.Arguments)
		}
	}
	return ctx
}

func (argumentReleaser) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (argumentReleaser) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (argumentReleaser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	conn := data.Conn
	custom := conn.PgConn().CustomData()
	slots, marked := custom[largeArgumentsKey].(int)
	if !marked {
		return
	}
	delete(custom, largeArgumentsKey)
	if conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != 'I' {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), argumentReleaseTimeout)
	defer cancel()
	sql, args := overwriteArguments(slots)
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		slog.Warn("dispatch: a released connection could not give back a large statement's arguments, so it is closed",
			"error", err, "arguments", slots)
		_ = conn.Close(ctx)
	}
}

func markLargeArguments(conn *pgx.Conn, args []any) {
	size := 0
	for _, arg := range args {
		counted, _ := knownArgumentBytes(arg, 0)
		size += counted
	}
	if size <= largeArgumentBytes {
		return
	}
	slots := min(len(args), keptArgumentSlots)
	custom := conn.PgConn().CustomData()
	if marked, _ := custom[largeArgumentsKey].(int); marked >= slots {
		return
	}
	custom[largeArgumentsKey] = slots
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

func overwriteArguments(slots int) (string, []any) {
	var sql strings.Builder
	sql.WriteString("select cardinality(array[")
	for slot := 1; slot <= slots; slot++ {
		if slot > 1 {
			sql.WriteByte(',')
		}
		sql.WriteByte('$')
		sql.WriteString(strconv.Itoa(slot))
		sql.WriteString("::int")
	}
	sql.WriteString("])")
	args := make([]any, slots+1)
	args[0] = pgx.QueryExecModeExec
	return sql.String(), args
}
