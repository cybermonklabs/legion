package store

import (
	"cmp"
	"context"
	"fmt"
)

// OpenWriters reads the virtual transactions that the other clients of this database hold open now,
// without those of a concurrent index build, a compaction step or a VACUUM, which write no row
// (WritingClientBackend). A transaction whose session the activity view does not show counts as one of
// them. An empty activity reads pg_stat_activity.
func OpenWriters(ctx context.Context, q Queryer, activity string) ([]string, error) {
	var writers []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(l.virtualxid), '{}')
		from pg_catalog.pg_locks l left join `+cmp.Or(activity, "pg_catalog.pg_stat_activity")+` a on a.pid = l.pid
		where l.pid <> pg_backend_pid()
		and (a.pid is null or (a.datname = current_database() and `+WritingClientBackend+`))
		and l.locktype = 'virtualxid' and l.granted and l.mode = 'ExclusiveLock'`).Scan(&writers); err != nil {
		return nil, fmt.Errorf("read the open transactions: %w", err)
	}
	return writers, nil
}

// WritersEnded answers whether none of writers is open any more and this database holds no prepared
// transaction. It reads the locks first, so a writer that prepares between the two reads counts.
func WritersEnded(ctx context.Context, q Queryer, writers []string) (bool, error) {
	var ended bool
	if err := q.QueryRow(ctx, `select case when exists (
		select from pg_catalog.pg_locks where locktype = 'virtualxid' and granted
		and mode = 'ExclusiveLock' and virtualxid = any($1)) then false
		else not exists (select from pg_catalog.pg_prepared_xacts where database = current_database()) end`,
		writers).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether the open transactions ended: %w", err)
	}
	return ended, nil
}
