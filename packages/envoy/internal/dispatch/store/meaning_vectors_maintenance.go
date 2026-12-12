package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

type meaningVectorDeletionSnapshot struct {
	count    int64
	cutoff   int64
	snapshot string
}

// The snapshot and cutoff are read by one autocommit statement. The rebuild connection holds
// no transaction or table lock from this read when REINDEX CONCURRENTLY starts.
func meaningVectorDeletions(ctx context.Context, conn *pgx.Conn, project string) (meaningVectorDeletionSnapshot, error) {
	var value meaningVectorDeletionSnapshot
	err := conn.QueryRow(ctx, `select count(*), coalesce(max(id), 0), pg_current_snapshot()::text
		from public.meaning_vectors_deletions where project_key = $1`, project).
		Scan(&value.count, &value.cutoff, &value.snapshot)
	return value, err
}

// Only events visible in the pre-build snapshot are removed. A transaction can allocate a
// lower sequence number and commit after that snapshot, so the cutoff alone is not enough.
func completeMeaningVectorBuild(ctx context.Context, conn *pgx.Conn, project string, before meaningVectorDeletionSnapshot, vacuum bool) error {
	_, err := conn.Exec(ctx, `with removed as (
		delete from public.meaning_vectors_deletions
		 where project_key = $1 and id <= $2 and pg_visible_in_snapshot(event_xid, $3::pg_snapshot)
		 returning 1
	)
	insert into public.meaning_vectors_index_maintenance as m (project_key, vacuum_pending, rebuild_cutoff)
	values ($1, $4, $2) on conflict (project_key) do update
	set vacuum_pending = m.vacuum_pending or excluded.vacuum_pending,
	    rebuild_cutoff = case when excluded.vacuum_pending then excluded.rebuild_cutoff else m.rebuild_cutoff end,
	    rebuild_in_progress = false,
	    rebuild_snapshot = null,
	    old_index_oid = null`, project, before.cutoff, before.snapshot, vacuum)
	return err
}

type meaningVectorRebuildState struct {
	active bool
	before meaningVectorDeletionSnapshot
	oldOID uint32
}

func beginMeaningVectorRebuild(ctx context.Context, conn *pgx.Conn, project string, before meaningVectorDeletionSnapshot, oid uint32) error {
	_, err := conn.Exec(ctx, `insert into public.meaning_vectors_index_maintenance
		(project_key, rebuild_in_progress, rebuild_cutoff, rebuild_snapshot, old_index_oid)
		values ($1, true, $2, $3::pg_snapshot, $4)
		on conflict (project_key) do update set rebuild_in_progress=true,
			rebuild_cutoff=excluded.rebuild_cutoff, rebuild_snapshot=excluded.rebuild_snapshot,
			old_index_oid=excluded.old_index_oid`, project, before.cutoff, before.snapshot, oid)
	return err
}

func readMeaningVectorRebuild(ctx context.Context, conn *pgx.Conn, project string) (meaningVectorRebuildState, error) {
	var state meaningVectorRebuildState
	err := conn.QueryRow(ctx, `select coalesce((select rebuild_in_progress from public.meaning_vectors_index_maintenance where project_key=$1), false),
		coalesce((select rebuild_cutoff from public.meaning_vectors_index_maintenance where project_key=$1), 0),
		coalesce((select rebuild_snapshot::text from public.meaning_vectors_index_maintenance where project_key=$1), ''),
		coalesce((select old_index_oid from public.meaning_vectors_index_maintenance where project_key=$1), 0::oid)`, project).
		Scan(&state.active, &state.before.cutoff, &state.before.snapshot, &state.oldOID)
	return state, err
}

func clearMeaningVectorRebuild(ctx context.Context, conn *pgx.Conn, project string) error {
	_, err := conn.Exec(ctx, `update public.meaning_vectors_index_maintenance
		set rebuild_in_progress=false, rebuild_snapshot=null, old_index_oid=null where project_key=$1`, project)
	return err
}

func meaningVectorReindexActive(ctx context.Context, conn *pgx.Conn, table, index string) (bool, error) {
	return meaningVectorBuildActive(ctx, conn, table, index, false)
}

func meaningVectorBuildActive(ctx context.Context, conn *pgx.Conn, table, index string, create bool) (bool, error) {
	command, prefix := "REINDEX CONCURRENTLY", "reindex index concurrently%"
	if create {
		command, prefix = "CREATE INDEX CONCURRENTLY", "create index concurrently%"
	}
	var active bool
	err := conn.QueryRow(ctx, `select exists(
		select 1 from pg_stat_progress_create_index p
		join pg_stat_activity a on a.pid=p.pid and a.datid=p.datid
		where p.datid=(select oid from pg_database where datname=current_database())
		  and p.relid=to_regclass($1) and p.command=$3
		  and a.state='active' and a.query ilike $4
		  and position(lower($2) in lower(a.query))>0)
		or exists(select 1 from pg_stat_activity where datname=current_database() and pid<>pg_backend_pid()
			and state='active' and query ilike $4 and position(lower($2) in lower(query))>0)`,
		table, index, command, prefix).Scan(&active)
	return active, err
}

func meaningVectorVacuumPending(ctx context.Context, conn *pgx.Conn, project string) (bool, error) {
	var pending bool
	err := conn.QueryRow(ctx, `select coalesce((select vacuum_pending from public.meaning_vectors_index_maintenance where project_key=$1), false)`, project).Scan(&pending)
	return pending, err
}

func (s *Store) vacuumMeaningVectorPartition(ctx context.Context, conn *pgx.Conn, project, table string) error {
	if conn.PgConn().TxStatus() != 'I' {
		return fmt.Errorf("vacuum meaning vector partition %s requires an idle connection", table)
	}
	if err := s.locking.PinConcurrentIndexSession(ctx, conn); err != nil {
		return err
	}
	start := time.Now()
	slog.Info("dispatch: vacuuming a rebuilt meaning vector partition", "partition", table)
	if _, err := conn.Exec(ctx, `vacuum (index_cleanup on) `+table); err != nil {
		return fmt.Errorf("vacuum rebuilt meaning vector partition %s: %w", table, err)
	}
	var cutoff, pastCutoff, remaining int64
	if err := conn.QueryRow(ctx, `with done as (
		update public.meaning_vectors_index_maintenance set vacuum_pending=false where project_key=$1
		returning rebuild_cutoff
	)
	select done.rebuild_cutoff, count(d.id) filter (where d.id > done.rebuild_cutoff), count(d.id)
	  from done left join public.meaning_vectors_deletions d on d.project_key=$1
	 group by done.rebuild_cutoff`, project).Scan(&cutoff, &pastCutoff, &remaining); err != nil {
		return fmt.Errorf("record meaning vector vacuum %s: %w", table, err)
	}
	slog.Info("dispatch: vacuumed a rebuilt meaning vector partition", "partition", table,
		"cutoff", cutoff, "events_past_cutoff", pastCutoff, "remaining_events", remaining, "took", time.Since(start).String())
	return nil
}

func (s *Store) cleanupMeaningVectorReindexLeftovers(ctx context.Context, conn *pgx.Conn, table, index string) error {
	rows, err := conn.Query(ctx, `select c.relname, i.indisvalid
		from pg_class c join pg_index i on i.indexrelid=c.oid
		where i.indrelid=to_regclass($1) and c.relname ~ ('^' || $2 || '_cc(new|old)[0-9]*$')
		order by c.relname`, table, index)
	if err != nil {
		return err
	}
	var leftovers []string
	for rows.Next() {
		var name string
		var valid bool
		if err := rows.Scan(&name, &valid); err != nil {
			rows.Close()
			return err
		}
		if valid {
			rows.Close()
			return fmt.Errorf("refusing to drop valid reindex-named index %s", name)
		}
		leftovers = append(leftovers, name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(leftovers) == 0 {
		return err
	}
	active, err := meaningVectorReindexActive(ctx, conn, table, index)
	if err != nil {
		return err
	}
	if active {
		return fmt.Errorf("index build is active on %s; retaining reindex leftovers", table)
	}
	if err := s.locking.PinConcurrentIndexSession(ctx, conn); err != nil {
		return err
	}
	for _, name := range leftovers {
		slog.Info("dispatch: dropping invalid meaning vector reindex leftover", "index", name)
		if _, err := conn.Exec(ctx, `drop index concurrently if exists `+pgx.Identifier{"public", name}.Sanitize()); err != nil {
			return fmt.Errorf("drop invalid meaning vector reindex leftover %s: %w", name, err)
		}
	}
	return nil
}
