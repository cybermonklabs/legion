package textversions

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var LoadSignalStatement = `
with in_transaction as materialized (
       select distinct l.pid from pg_catalog.pg_locks l where l.locktype = 'virtualxid' and l.granted)
select count(*)::int, clock_timestamp()
  from pg_catalog.pg_stat_activity a
  join in_transaction t on t.pid = a.pid
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and ` + store.WritingClientBackend

func ReadLoadSignal(ctx context.Context, q store.Queryer) (backends int, at time.Time, err error) {
	err = q.QueryRow(ctx, LoadSignalStatement).Scan(&backends, &at)
	return backends, at.UTC(), err
}

func NewLoadSignal(database store.Queryer) LoadSignal {
	return databaseLoadSignal{database: database}
}

type databaseLoadSignal struct {
	database store.Queryer
}

func (s databaseLoadSignal) Read(ctx context.Context) (int, error) {
	backends, _, err := ReadLoadSignal(ctx, s.database)
	return backends, err
}
