package alphastore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func writes(ctx context.Context, tx pgx.Tx, batch *pgx.Batch, wb *store.WriteBatch, pool *store.Pool) {
	_ = "insert into entry_log values (1)"                                               // want `sqlowner owner: .* func writes: module "alpha" writes table "entry_log" \(owner "beta"\)`
	_ = "update entry_log set id = 1"                                                    // want `sqlowner owner: .*entry_log`
	_ = "delete from entry_log"                                                          // want `sqlowner owner: .*entry_log`
	_ = "merge into entry_log d using entries s on d.id = s.id when matched then delete" // want `sqlowner owner: .*entry_log`
	_ = "copy entry_log from stdin"                                                      // want `sqlowner owner: .*entry_log`
	_ = "copy entry_log to stdout"
	_ = "truncate entries, entry_log"                                           // want `sqlowner owner: .*entry_log`
	_ = "truncate entries cascade"                                              // want `sqlowner dynamic: .*TRUNCATE CASCADE`
	_ = "with wrote as (delete from entry_log returning *) select * from wrote" // want `sqlowner owner: .*entry_log`
	_ = "select public.record_log()"                                            // want `sqlowner owner: .*entry_log`
	_ = " select read_entries()"
	_ = " select pg_catalog.now()"
	_ = "select public.vector_dims($1)"
	_ = "select vector_dims($1)"
	_ = "select pg_catalog.vector_dims($1)" // want `sqlowner dynamic: .*unresolved SQL function pg_catalog.vector_dims`
	_ = " select count(*) from entry_log"
	_ = "insert into entries values (1)"
	const table = "entry_log"
	tx.CopyFrom(ctx, pgx.Identifier{"public", table}, nil, nil) // want `sqlowner owner: .*entry_log`
	batch.Queue("delete from entry_log")                        // want `sqlowner owner: .*entry_log`
	wb.Queue("entry", "update entry_log set id = 1")            // want `sqlowner owner: .*entry_log`
	wb.QueueBuilt("entry", "delete from entry_log", nil)        // want `sqlowner owner: .*entry_log`
	_ = pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error {
		return (*pgxpool.Conn).Exec(c, ctx, "delete from entry_log") // want `sqlowner owner: .* func writes:.*entry_log`
	})
}

type runner interface {
	Query(context.Context, string, ...any) error
}

func dynamic(ctx context.Context, r runner, suffix string, tx pgx.Tx, id pgx.Identifier) {
	r.Query(ctx, "select * from "+suffix)       // want `sqlowner dynamic: .* func dynamic:.*not a compile-time string constant`
	r.Query(ctx, "select from where")           // want `sqlowner dynamic: .*cannot parse SQL argument`
	r.Query(ctx, "call unresolved_procedure()") // want `sqlowner dynamic: .*unresolved SQL function unresolved_procedure`
	r.Query(ctx, "delete from missing_table")   // want `sqlowner dynamic: .*write target "missing_table" has no table record`
	r.Query(ctx, "execute prepared_stmt")       // want `sqlowner dynamic: .*SQL EXECUTE`
	tx.CopyFrom(ctx, id, nil, nil)              // want `sqlowner dynamic: .*CopyFrom needs a constant pgx.Identifier`
}

func methodValues(ctx context.Context, conn *pgxpool.Conn, r runner, pool *store.Pool, take func(any)) {
	f := conn.Exec // want `sqlowner dynamic: .*SQL method Exec taken as a value`
	f(ctx, "select 1")
	take(r.Query)              // want `sqlowner dynamic: .*SQL method Query taken as a value`
	take((*pgxpool.Conn).Exec) // want `sqlowner dynamic: .*SQL method Exec taken as a value`
	(conn.Exec)(ctx, "select 1")
	take(pool.AcquireFunc)
}
