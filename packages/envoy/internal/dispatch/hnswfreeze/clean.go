package hnswfreeze

import (
	"cmp"
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// cleanDeadRows is a group of dead copies that can trap a walk of a meaning graph, so that a
	// search finds nothing near it (store/README.md, "Meaning vectors"). It is a count and no share
	// of the rows: in a small partition an autovacuum can come weeks after such a group.
	cleanDeadRows = 150
	// cleanRest leaves a partition whose autovacuums come at least daily to them. With a pass each
	// hour, no partition keeps cleanDeadRows for longer than about a day.
	cleanRest = 20 * time.Hour

	cleanCommand = `VACUUM (INDEX_CLEANUP ON, SKIP_LOCKED, PARALLEL 0, PROCESS_TOAST FALSE, VERBOSE) `
	// cleanAndFreezeCommand is for a partition whose freeze is due. The freeze of the other heaps
	// leaves the indexes out, and its VACUUM then reports to the statistics that no dead row is left,
	// so the dead entries would stay in the graphs and nothing would count them. A vacuum that is cut
	// off leaves the partition's age as it was, and the next pass takes the partition again.
	cleanAndFreezeCommand = `VACUUM (FREEZE, INDEX_CLEANUP ON, SKIP_LOCKED, PARALLEL 0, PROCESS_TOAST FALSE, VERBOSE) `
)

// meaningPartitionsToClean is the partitions of meaning_vectors whose graphs need a vacuum now, the
// smallest first, so that a deploy that cuts a long vacuum off costs no other partition its own. The
// size is the catalog's: pg_relation_size would wait behind an exclusive lock on any partition.
//
// A partition with no vacuum on record is one of them whatever its count of dead rows: a crash of the
// database takes the count and the times of the vacuums away together.
const meaningPartitionsToClean = `select c.oid, n.nspname, c.relname, pg_catalog.format('%I.%I', n.nspname, c.relname), s.n_dead_tup, c.oid = any($1::oid[])
	from pg_catalog.pg_inherits i
	join pg_catalog.pg_class c on c.oid = i.inhrelid
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
	where i.inhparent = pg_catalog.to_regclass('public.meaning_vectors')
	  and (c.oid = any($1::oid[]) or greatest(s.last_vacuum, s.last_autovacuum) is null
	    or s.n_dead_tup >= $2 and greatest(s.last_vacuum, s.last_autovacuum) < pg_catalog.now() - pg_catalog.make_interval(secs => $3))
	order by c.relpages, c.relname`

// vacuumAtAutovacuumsPace gives the session's VACUUMs the pauses of an autovacuum. By default a
// manual VACUUM makes none and reads and writes as fast as the disk allows.
const vacuumAtAutovacuumsPace = `select
	set_config('vacuum_cost_delay', coalesce(nullif(current_setting('autovacuum_vacuum_cost_delay'), '-1'), current_setting('vacuum_cost_delay')), false),
	set_config('vacuum_cost_limit', coalesce(nullif(current_setting('autovacuum_vacuum_cost_limit'), '-1'), current_setting('vacuum_cost_limit')), false)`

type worn struct {
	table
	dead   int64
	freeze bool
}

// cleanMeaningGraphs vacuums, one after the other, each partition of meaning_vectors that
// PostgreSQL's own vacuum leaves with dead entries for too long, and freezes those of due. It answers
// false where a statement failed, after which the pass closes its connection as it is.
func (w *Worker) cleanMeaningGraphs(ctx context.Context, conn *pgx.Conn, due []uint32, run func(command string, t table) (report string, locked bool, err error)) bool {
	if due == nil {
		due = []uint32{} // a nil slice is a null array, which equals nothing and differs from nothing
	}
	rows, err := conn.Query(ctx, meaningPartitionsToClean, due, cleanDeadRows, cmp.Or(w.rest, cleanRest).Seconds())
	if err != nil {
		w.log().Error("dispatch: meaning graph vacuum pass", "error", err)
		return false
	}
	partitions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p worn, err error) {
		err = row.Scan(&p.OID, &p.Schema, &p.Name, &p.Table, &p.dead, &p.freeze)
		return p, err
	})
	if err == nil && len(partitions) > 0 {
		_, err = conn.Exec(ctx, vacuumAtAutovacuumsPace)
	}
	if err != nil {
		w.log().Error("dispatch: meaning graph vacuum pass", "error", err)
		return false
	}
	ordinary := true
	for _, p := range partitions {
		command := cleanCommand
		if p.freeze {
			command = cleanAndFreezeCommand
		}
		started := time.Now()
		report, locked, err := run(command, p.table)
		fields := []any{"table", p.Table, "dead_rows", p.dead, "freeze", p.freeze, "duration", time.Since(started), "verbose", report}
		if err == nil && locked && report == "" {
			w.log().Info("dispatch: meaning graph vacuum", append(fields, "outcome", "lock_not_taken")...)
			continue
		}
		var heap heapReport
		if err == nil {
			heap, err = parseReport(report)
		}
		if err != nil {
			ordinary = false
			w.log().Warn("dispatch: meaning graph vacuum", append(fields, "outcome", "error", "error", err)...)
			if ctx.Err() != nil || conn.IsClosed() {
				return false
			}
			continue
		}
		w.log().Info("dispatch: meaning graph vacuum", append(fields, "outcome", "done", "index_scans", heap.scans)...)
	}
	return ordinary
}
