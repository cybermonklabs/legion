package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
)

const foreignStatementKey = "dispatch.store.foreign_statement"

// preparedWatch marks a connection on which pgx may keep a statement that is not what its text says to
// ClassOf: pgx looks each text up among the names of its prepared statements, so one that a borrower
// prepared under another text's name, or while the text settings differed, runs for whoever sends that text
// next.
type preparedWatch struct{}

func withPreparedWatch(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return preparedWatch{}
	}
	return multitracer.New(tracer, preparedWatch{})
}

func keepsForeignStatement(conn *pgx.Conn) bool {
	_, marked := conn.PgConn().CustomData()[foreignStatementKey]
	return marked
}

func (preparedWatch) mark(conn *pgx.Conn, foreign bool) {
	if foreign {
		conn.PgConn().CustomData()[foreignStatementKey] = true
	}
}

func (w preparedWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// pgx prepares nothing for a statement without arguments.
	w.mark(conn, len(data.Args) > 0 && refuseTextSettings(conn) != nil || statementClasses.of(data.SQL).forPgx)
	return ctx
}

func (preparedWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w preparedWatch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	w.mark(conn, refuseTextSettings(conn) != nil)
	if data.Batch != nil {
		for _, item := range data.Batch.QueuedQueries {
			w.mark(conn, statementClasses.of(item.SQL).forPgx)
		}
	}
	return ctx
}

func (preparedWatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (preparedWatch) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (w preparedWatch) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	w.mark(conn, !namesItsText(data.Name, data.SQL) || refuseTextSettings(conn) != nil)
	return ctx
}

func (preparedWatch) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

func namesItsText(name, sql string) bool {
	if name == "" || name == sql {
		return true
	}
	// The name that pgx's statement cache gives sql (stmtcache.StatementName).
	digest := sha256.Sum256([]byte(sql))
	return name == "stmtcache_"+hex.EncodeToString(digest[:24])
}
