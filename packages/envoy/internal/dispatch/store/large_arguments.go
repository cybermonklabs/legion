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

// TraceBatchStart implements pgx.BatchTracer. pgx encodes a batch's queries one after another with
// the same builder, so each query is judged on its own arguments.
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
