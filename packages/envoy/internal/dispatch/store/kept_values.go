package store

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type forWritesKey struct{}

const keptValuesSetUpKey = "dispatch-kept-values-set-up"

// setUpKeptValues makes the connection's tables of what its writes owe the kept list values. It asks
// for the function first, since a release opens this pool before it runs the migrations.
const setUpKeptValues = `
	do $$ begin
		if pg_catalog.to_regprocedure('public.kept_values_begin()') is not null then
			perform public.kept_values_begin();
		end if;
	end $$;
	select pg_catalog.to_regclass('pg_temp.user_agent_unread_parents') is not null`

const warmKeptValues = `select public.kept_values_warm()`

// setUpForWrites is the pool's PrepareConn. It readies a connection once, in transactions of its
// own, before the first transaction that begin opens on it to write. The connection would otherwise
// make the tables and plan their settlement inside that write, while every other writer of its issue
// waits for its lock. It still does where this does not reach it or could not ready it.
func setUpForWrites(ctx context.Context, conn *pgx.Conn) (bool, error) {
	if forWrites, _ := ctx.Value(forWritesKey{}).(bool); !forWrites {
		return true, nil
	}
	custom := conn.PgConn().CustomData()
	if _, done := custom[keptValuesSetUpKey]; done {
		return true, nil
	}
	results, err := conn.PgConn().Exec(ctx, setUpKeptValues).ReadAll()
	if err == nil {
		if last := results[len(results)-1]; len(last.Rows) != 1 || string(last.Rows[0][0]) != "t" {
			return true, nil
		}
		custom[keptValuesSetUpKey] = true
		_, err = conn.PgConn().Exec(ctx, warmKeptValues).ReadAll()
	}
	if err != nil {
		if conn.IsClosed() {
			if ctx.Err() == nil {
				slog.Warn("dispatch: a connection closed while it was readied for the kept list values, and the pool drops it", "error", err)
			}
			return false, nil
		}
		slog.Warn("dispatch: a connection was not readied for the kept list values ahead of its first write, which does that itself", "error", err)
	}
	return true, nil
}

// resetSession is pgmigrate.ResetSession for a connection of the pool. The reset drops the tables
// that setUpForWrites made, so the connection has to be readied again before its next write.
func resetSession(ctx context.Context, conn *pgx.Conn) error {
	delete(conn.PgConn().CustomData(), keptValuesSetUpKey)
	return pgmigrate.ResetSession(ctx, conn)
}
