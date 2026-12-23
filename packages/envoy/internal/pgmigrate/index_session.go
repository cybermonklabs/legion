package pgmigrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// BuildSettings are the memory and parallel workers a concurrent rebuild, or an HNSW IndexBuild,
// runs with. The index upkeep gives every build of one cycle the same memory: a parallel HNSW build
// asks the host for one shared-memory segment of nearly all of it whatever the index's size, so the
// cycle's first build tells whether the host grants the segment the others will ask for. The
// meaning graph builder gives each graph build the memory its row count needs (IndexBuild.Settings).
type BuildSettings struct {
	MaintenanceWorkMem string // a PostgreSQL size; "" keeps indexBuildSettings' rule
	ParallelWorkers    int    // max_parallel_maintenance_workers, 0 to 8
}

// maxBuildWorkers is the most parallel maintenance workers a BuildSettings takes.
const maxBuildWorkers = 8

// rebuildSessionSettings sets a pinned rebuild's session: maintenance_work_mem to $1 where it is not
// empty, else indexBuildSettings' rule, IndexBuildMaintenanceWorkMem ($2) or the session's own,
// whichever is larger; max_parallel_maintenance_workers to $3; statement_timeout and, where it
// exists, transaction_timeout to 0; client_min_messages to error; and
// client_connection_check_interval to 0. indexBuildSettings states why each of the middle three
// holds for a build that outlives its client; with a check of its client, Postgres would end such a
// build once the client has gone (store's acquireIndexBuildSession sets it for the same reason).
const rebuildSessionSettings = `select set_config('maintenance_work_mem',
         case when $1::text <> '' then $1::text
              when pg_size_bytes(current_setting('maintenance_work_mem')) >= pg_size_bytes($2) then current_setting('maintenance_work_mem')
              else $2 end, false),
       set_config('max_parallel_maintenance_workers', $3::int::text, false),
       set_config('statement_timeout', '0', false),
       case when current_setting('transaction_timeout', true) is null then null
            else set_config('transaction_timeout', '0', false) end,
       set_config('client_min_messages', 'error', false),
       set_config('client_connection_check_interval', '0', false)`

// PinConcurrentIndexSession prepares an idle, dedicated connection for a concurrent rebuild: the
// runner's pinned session (PinSession), each lock wait bounded by l's IndexBuildTimeout, and build's
// memory and workers with rebuildSessionSettings' bounds. A worker count outside 0 to 8 is refused
// before the session is touched. These are session settings, which nothing gives back: the caller
// closes the connection when it is done.
func (l Locking) PinConcurrentIndexSession(ctx context.Context, conn *pgx.Conn, build BuildSettings) error {
	if build.ParallelWorkers < 0 || build.ParallelWorkers > maxBuildWorkers {
		return fmt.Errorf("a concurrent rebuild takes 0 to %d parallel workers, not %d", maxBuildWorkers, build.ParallelWorkers)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return errors.New("a concurrent index session must be idle")
	}
	if err := l.PinSession(ctx, conn); err != nil {
		return err
	}
	bound, args := setConfig(false, []setting{{"lock_timeout", l.indexBuildTimeoutSetting()}})
	if _, err := conn.Exec(ctx, bound, args...); err != nil {
		return fmt.Errorf("set the concurrent rebuild's lock_timeout: %w", err)
	}
	if _, err := conn.Exec(ctx, rebuildSessionSettings, build.MaintenanceWorkMem, IndexBuildMaintenanceWorkMem, build.ParallelWorkers); err != nil {
		return fmt.Errorf("set the concurrent rebuild's settings: %w", err)
	}
	return nil
}

// ExecConcurrentReindexOutlivingCancel runs REINDEX INDEX CONCURRENTLY of index, which names its
// schema and its name, on a dedicated idle connection pinned with build (PinConcurrentIndexSession),
// under the lock watch of a non-transactional migration, which reads every watchInterval of l's
// IndexBuildTimeout. Once sent is called, the end of ctx no longer cancels the statement, which
// ExecNonTransactionalOutlivingCancel states whole; with sent nil it keeps ctx's cancellation.
func (l Locking) ExecConcurrentReindexOutlivingCancel(ctx context.Context, conn *pgx.Conn, index pgx.Identifier, build BuildSettings, sent func()) error {
	if len(index) != 2 || index[0] == "" || index[1] == "" {
		return fmt.Errorf("a concurrent reindex names its index's schema and name, not %q", index.Sanitize())
	}
	if err := l.PinConcurrentIndexSession(ctx, conn, build); err != nil {
		return err
	}
	migration := Migration{Name: "reindex " + index.Sanitize(), SQL: "reindex index concurrently " + index.Sanitize(), NonTransactional: true}
	return l.execWatched(ctx, conn, migration, nil, sent)
}
