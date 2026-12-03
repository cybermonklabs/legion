package textversions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LoadSignalStatement counts other client backends of this database that hold a virtualxid
// lock. An idle connection counts nothing; a statement running, or a transaction open between
// statements, counts one. Without pg_read_all_stats, Postgres hides another login's backend_type
// but still shows usesysid. A parallel worker of another login then looks like its client and
// counts as one more transaction. Dispatch processes use one login, so their workers do not count.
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

// NewLoadSignal reads the fill's signal on the lease pool, apart from its batch transaction.
func NewLoadSignal(leases *pgxpool.Pool) LoadSignal {
	return databaseLoadSignal{leases: leases}
}

type databaseLoadSignal struct {
	leases *pgxpool.Pool
}

func (s databaseLoadSignal) Read(ctx context.Context) (int, error) {
	backends, _, err := ReadLoadSignal(ctx, s.leases)
	return backends, err
}
