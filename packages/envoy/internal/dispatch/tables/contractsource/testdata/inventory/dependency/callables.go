package dependency

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

var Initialized = ordinary()

var Registered = func() func() {
	return func() { ordinary() }
}()

func ordinary() int { return 1 }

func init() { ordinary() }

func initializerClosures() func() {
	return func() { ordinary() }
}

func ordinaryValues() func() int {
	return ordinary
}

func direct(ctx context.Context, db Executor) error {
	return db.Exec(ctx, "SELECT id FROM entries")
}

func expression(ctx context.Context, db Executor) error {
	return Executor.Exec(db, ctx, "SELECT id FROM entries")
}

func methodValue(ctx context.Context, db Executor) error {
	execute := db.Exec
	return execute(ctx, "SELECT id FROM entries")
}

func sameLine(ctx context.Context, db Executor) { db.Exec(ctx, "SELECT id FROM entries"); db.Exec(ctx, "SELECT label FROM entries") }

func prepared(conn *pgconn.PgConn) {
	conn.ExecPrepared("statement")
}

func batch(conn *pgconn.PgConn, protocol *pgconn.Batch, queued *pgx.Batch) {
	protocol.ExecPrepared("statement")
	conn.ExecBatch(protocol)
	queued.Queue("SELECT id FROM entries").Exec(func() error { ordinary(); return nil })
}

func raw(conn *pgconn.PgConn) {
	frontend := conn.Frontend()
	frontend.Send(&pgproto3.Query{String: "SELECT label FROM entries"})
	frontend.Flush()
}

func callbacks(callback func(), holder struct{ Run func() }) func() {
	callback()
	holder.Run()
	return holder.Run
}

func dispatch(callback func()) {
	defer callback()
	go callback()
}

func generic[T any](value T) T { ordinary(); return value }

func instantiate() int { return generic(1) }

func iterator(yield func(int) bool) { yield(1) }

func rangeBody() {
	for range iterator {
		ordinary()
	}
}

func native()

func bodylessCall() { native() }

func dead() {
	return
	ordinary()
}
