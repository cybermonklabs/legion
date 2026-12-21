package store

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
)

// StorageGuardRefused is the SQLSTATE the storage guard raises (migration
// 20261221193000_document_storage_guard) when it refuses a write to a document's rows from a
// connection whose declared schema version (WithSchemaVersion) is below the document's read floor.
// Its error names the guarded table as its table (pgconn.PgError.TableName) and no document.
const StorageGuardRefused = "DSG01"

// GuardRefusedSchema is the schema of the line WriteGuardRefusedLine writes, in its schema field.
const GuardRefusedSchema = "dispatch-storage-guard-refused/v1"

// GuardRefusedMessage is the message of that line.
const GuardRefusedMessage = "dispatch_storage_guard_refused"

// WriteGuardRefusedLine writes to log the GuardRefusedSchema line of a statement the storage guard
// refused at at: the guarded table, and revision, the build of the process that sent it, and no
// document. It is a WARN line handed to log's handler whatever the handler's level, as the native
// cost receipts and the creation hold's lines are (creationhold's write), since a reader of the
// deployment's log judges by them.
func WriteGuardRefusedLine(log *slog.Logger, revision, table string, at time.Time) {
	at = at.UTC()
	line := slog.NewRecord(at, slog.LevelWarn, GuardRefusedMessage, 0)
	line.AddAttrs(
		slog.String("schema", GuardRefusedSchema),
		slog.String("table", table),
		slog.String("revision", revision),
		slog.Time("at", at),
	)
	_ = log.Handler().Handle(context.Background(), line)
}

// guardLog is the tracer WithGuardLog installs: it writes one line (WriteGuardRefusedLine) for each
// statement that ends with StorageGuardRefused, whichever writer sent it, since every pool Open
// creates copies the shared pool's tracer, and so does every connection opened from Pool.Config. A
// statement is an Exec, a Query or QueryRow once its rows close, or one query of a batch, which
// pgx traces with its own error: a batch's later queries, which pgx answers with the first one's
// error, are traced with none, and the batch's end, which carries that error again, writes nothing.
// A refusal inside a transaction ends that statement alone: the statements after it fail with
// 25P02, which is not the guard's. A test pool that storetest.Traced opens replaces the tracer, so
// it writes no line.
type guardLog struct {
	logger   *slog.Logger
	revision string
}

// withGuardLog returns tracer with log beside it, or tracer where log is nil.
func withGuardLog(tracer pgx.QueryTracer, log *guardLog) pgx.QueryTracer {
	if log == nil {
		return tracer
	}
	if tracer == nil {
		return log
	}
	return multitracer.New(tracer, log)
}

func (*guardLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (g *guardLog) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	g.write(data.Err)
}

func (*guardLog) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (g *guardLog) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	g.write(data.Err)
}

func (*guardLog) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// write writes the line where err is the storage guard's refusal.
func (g *guardLog) write(err error) {
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != StorageGuardRefused {
		return
	}
	WriteGuardRefusedLine(g.logger, g.revision, refusal.TableName, time.Now())
}
