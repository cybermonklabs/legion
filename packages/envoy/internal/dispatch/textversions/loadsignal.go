package textversions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// LoadSignalStatement counts other client backends of this database that hold a virtualxid
// lock. An idle connection counts nothing; a statement running, or a transaction open between
// statements, counts one. Without pg_read_all_stats, another login's client is shown with
// backend_type null but usesysid set, and still counts.
const LoadSignalStatement = `
select count(*)::int, clock_timestamp()
  from pg_catalog.pg_stat_activity a
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
   and exists (select from pg_catalog.pg_locks l where l.locktype = 'virtualxid' and l.granted and l.pid = a.pid)`

// ReadLoadSignal reads the number of concurrent transactions and the database's time.
func ReadLoadSignal(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (backends int, at time.Time, err error) {
	err = q.QueryRow(ctx, LoadSignalStatement).Scan(&backends, &at)
	return backends, at.UTC(), err
}
