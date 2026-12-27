package store

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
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
	select pg_catalog.to_regclass('pg_temp.comment_hydration_due') is not null`

// setUpForWrites is the pool's PrepareConn. It readies a connection once, in a transaction of its
// own, before the first transaction that begin opens on it to write. The triggers would otherwise
// make the tables inside that write, while every other writer of its issue waits for its lock. They
// still do for a connection that this does not reach or could not ready.
func setUpForWrites(ctx context.Context, conn *pgx.Conn) (bool, error) {
	if forWrites, _ := ctx.Value(forWritesKey{}).(bool); !forWrites {
		return true, nil
	}
	custom := conn.PgConn().CustomData()
	if _, done := custom[keptValuesSetUpKey]; done {
		return true, nil
	}
	results, err := conn.PgConn().Exec(ctx, setUpKeptValues).ReadAll()
	if err != nil {
		if conn.IsClosed() {
			return false, nil
		}
		slog.Warn("dispatch: a connection's tables of the kept list values were not made ahead of its first write, which makes them itself", "error", err)
		return true, nil
	}
	if last := results[len(results)-1]; len(last.Rows) == 1 && string(last.Rows[0][0]) == "t" {
		custom[keptValuesSetUpKey] = true
	}
	return true, nil
}
