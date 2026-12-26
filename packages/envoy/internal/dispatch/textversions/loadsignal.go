package textversions

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const LoadSignalStatement = `
select count(*)::int, clock_timestamp()
  from pg_catalog.pg_stat_activity a
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and ` + store.ClientBackend + `
   and exists (select from pg_catalog.pg_locks l where l.locktype = 'virtualxid' and l.granted and l.pid = a.pid)`

func ReadLoadSignal(ctx context.Context, q store.Queryer) (backends int, at time.Time, err error) {
	err = q.QueryRow(ctx, LoadSignalStatement).Scan(&backends, &at)
	return backends, at.UTC(), err
}

// NewLoadSignal reads database load through a connection its caller already counts.
func NewLoadSignal(q store.Queryer) LoadSignal {
	return databaseLoadSignal{queryer: q}
}

type databaseLoadSignal struct {
	queryer store.Queryer
}

func (s databaseLoadSignal) Read(ctx context.Context) (int, error) {
	backends, _, err := ReadLoadSignal(ctx, s.queryer)
	return backends, err
}
