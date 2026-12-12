package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const meaningVectorsIndexLockKey int64 = 0x4d56454349445842

const (
	meaningVectorsHNSWM                    = 48
	meaningVectorsHNSWEFConstruction       = 400
	meaningVectorsRebuildDivisor     int64 = 10
)

// MeaningVectorPartitionStatus names a partition and whether its index can be read.
// ProjectKey is empty for the default partition; DefaultRows is nil for named partitions.
type MeaningVectorPartitionStatus struct {
	Partition           string
	ProjectKey          string
	Index               string
	SizeBytes           int64
	Ready               bool
	DefaultRows         *int64
	DeletedSinceRebuild int64
	VacuumPending       bool
}

// MeaningVectorIndexStatus reports every partition, including those not indexed or not yet filled.
func (s *Store) MeaningVectorIndexStatus(ctx context.Context) ([]MeaningVectorPartitionStatus, error) {
	rows, err := s.Pool.Query(ctx, `select c.relname, coalesce(p.key, ''),
		case when c.relname = 'meaning_vectors_default' then '' else c.relname || '_hnsw' end,
		pg_total_relation_size(c.oid),
		coalesce(c.relname <> 'meaning_vectors_default' and f.done and i.indisvalid and i.indisready and i.indislive, false),
		case when c.relname = 'meaning_vectors_default' then (select count(*) from public.meaning_vectors_default) end,
		(select count(*) from public.meaning_vectors_deletions d where d.project_key = p.key),
		coalesce(m.vacuum_pending, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid
		join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		left join lateral (
			select case when c.relname = 'meaning_vectors_default' then ''
			            else upper(substring(c.relname from length('meaning_vectors_p_') + 1)) end as key
		) p on true
		left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		left join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
		left join public.meaning_vectors_fill f on f.singleton
		left join public.meaning_vectors_index_maintenance m on m.project_key = p.key
		where h.inhparent = 'public.meaning_vectors'::regclass
		order by pg_total_relation_size(c.oid), c.relname`)
	if err != nil {
		return nil, fmt.Errorf("read meaning vector partition indexes: %w", err)
	}
	defer rows.Close()
	var status []MeaningVectorPartitionStatus
	foundDefault := false
	for rows.Next() {
		var item MeaningVectorPartitionStatus
		if err := rows.Scan(&item.Partition, &item.ProjectKey, &item.Index, &item.SizeBytes, &item.Ready, &item.DefaultRows, &item.DeletedSinceRebuild, &item.VacuumPending); err != nil {
			return nil, err
		}
		foundDefault = foundDefault || item.Partition == "meaning_vectors_default"
		status = append(status, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !foundDefault {
		return nil, errors.New("meaning vector table has no default partition")
	}
	return status, nil
}

var ErrMeaningVectorIndexBuildHeld = errors.New("another process holds the meaning vector index build lock")

// BuildMeaningVectorIndexes builds and maintains named partitions' HNSW indexes after the fill.
// It is safe to call again to discover partitions created since a previous pass.
func (s *Store) BuildMeaningVectorIndexes(ctx context.Context) (built []string, err error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
	var granted bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, pgx.QueryExecModeExec, meaningVectorsIndexLockKey).Scan(&granted); err != nil {
		s.closeAndDrop(ctx, pooled)
		return nil, fmt.Errorf("take meaning vector index lock: %w", err)
	}
	if !granted {
		pooled.Release()
		return nil, ErrMeaningVectorIndexBuildHeld
	}
	var outlived bool
	defer func() {
		if !outlived {
			err = errors.Join(err, s.freeKeyThenClose(ctx, pooled, meaningVectorsIndexLockKey, "the meaning vector index build lock"))
		}
	}()
	if err := s.locking.PinSession(ctx, conn); err != nil {
		return nil, fmt.Errorf("pin meaning vector index session: %w", err)
	}
	if _, err := conn.Exec(ctx, `set client_connection_check_interval = 0`); err != nil {
		return nil, err
	}
	var done bool
	if err := conn.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if !done {
		return nil, nil
	}
	rows, err := conn.Query(ctx, `select c.relname, coalesce(i.indisvalid and i.indisready and i.indislive, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		left join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		order by pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0), c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list meaning vector partitions: %w", err)
	}
	var partitions []string
	var missing []string
	foundDefault := false
	for rows.Next() {
		var name string
		var ready bool
		if err := rows.Scan(&name, &ready); err != nil {
			rows.Close()
			return nil, err
		}
		if name == "meaning_vectors_default" {
			foundDefault = true
			continue
		}
		partitions = append(partitions, name)
		if !ready {
			missing = append(missing, name)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if !foundDefault {
		return nil, errors.New("meaning vector table has no default partition")
	}
	var defaultRows int64
	if err := conn.QueryRow(ctx, `select count(*) from public.meaning_vectors_default`).Scan(&defaultRows); err != nil {
		return nil, fmt.Errorf("count default meaning vectors: %w", err)
	}
	if defaultRows != 0 {
		slog.Warn("dispatch: meaning vector default partition contains rows; use an exact scan", "rows", defaultRows)
	}
	if len(missing) != 0 {
		slog.Info("dispatch: meaning vector partitions awaiting indexes", "partitions", missing)
	}
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	for _, partition := range partitions {
		const prefix = "meaning_vectors_p_"
		if !strings.HasPrefix(partition, prefix) {
			return built, fmt.Errorf("unexpected named meaning vector partition %q", partition)
		}
		project := strings.ToUpper(strings.TrimPrefix(partition, prefix))
		name := partition + "_hnsw"
		table := pgx.Identifier{"public", partition}.Sanitize()
		rebuild, err := readMeaningVectorRebuild(ctx, conn, project)
		if err != nil {
			return built, fmt.Errorf("read meaning vector rebuild state for %s: %w", project, err)
		}
		if rebuild.active {
			active, err := meaningVectorReindexActive(ctx, conn, table, name)
			if err != nil {
				return built, err
			}
			if active {
				slog.Info("dispatch: meaning vector reindex is still running", "index", name, "cutoff", rebuild.before.cutoff)
				continue
			}
			var currentOID uint32
			if err := conn.QueryRow(ctx, `select coalesce(to_regclass($1)::oid, 0::oid)`, "public."+name).Scan(&currentOID); err != nil {
				return built, err
			}
			if currentOID != 0 && currentOID != rebuild.oldOID {
				if err := completeMeaningVectorBuild(ctx, conn, project, rebuild.before, true); err != nil {
					return built, fmt.Errorf("recover rebuilt meaning vector index %s: %w", name, err)
				}
				slog.Info("dispatch: recovered a completed meaning vector rebuild", "index", name, "cutoff", rebuild.before.cutoff)
			} else {
				if err := s.cleanupMeaningVectorReindexLeftovers(ctx, conn, table, name); err != nil {
					return built, fmt.Errorf("clean interrupted meaning vector reindex %s: %w", name, err)
				}
				if err := clearMeaningVectorRebuild(ctx, conn, project); err != nil {
					return built, err
				}
			}
		}
		if err := s.cleanupMeaningVectorReindexLeftovers(ctx, conn, table, name); err != nil {
			return built, fmt.Errorf("clean meaning vector reindex leftovers for %s: %w", name, err)
		}
		state, err := searchIndexStateOn(ctx, conn, table, name)
		if err != nil {
			return built, err
		}
		if state != searchIndexValid {
			before, err := meaningVectorDeletions(ctx, conn, project)
			if err != nil {
				return built, fmt.Errorf("read deletion count for %s: %w", project, err)
			}
			index := SearchIndex{
				Name: name,
				Statement: fmt.Sprintf(`create index concurrently if not exists %s on %s using hnsw
					((subvector(embedding, 1, 1024)::halfvec(1024)) halfvec_cosine_ops)
					with (m = %d, ef_construction = %d)`,
					pgx.Identifier{name}.Sanitize(), table, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction),
			}
			start := time.Now()
			slog.Info("dispatch: building a meaning vector index", "index", name, "leftover", state == searchIndexLeftover)
			var buildErr error
			outlived, buildErr = s.buildOutlivingContext(ctx, pooled, locking, index, table, false)
			if buildErr != nil {
				return built, fmt.Errorf("build meaning vector index %s: %w", name, buildErr)
			}
			if err := completeMeaningVectorBuild(ctx, conn, project, before, false); err != nil {
				return built, fmt.Errorf("record meaning vector index %s: %w", name, err)
			}
			slog.Info("dispatch: built a meaning vector index", "index", name, "took", time.Since(start).String())
			built = append(built, name)
		}
		pending, err := meaningVectorVacuumPending(ctx, conn, project)
		if err != nil {
			return built, fmt.Errorf("read meaning vector vacuum state for %s: %w", project, err)
		}
		if pending {
			if err := s.vacuumMeaningVectorPartition(ctx, conn, project, table); err != nil {
				return built, err
			}
		}
		before, err := meaningVectorDeletions(ctx, conn, project)
		if err != nil {
			return built, fmt.Errorf("read deletion count for %s: %w", project, err)
		}
		if before.count == 0 {
			continue
		}
		var liveRows int64
		if err := conn.QueryRow(ctx, `select count(*) from `+table).Scan(&liveRows); err != nil {
			return built, fmt.Errorf("count meaning vectors in %s: %w", table, err)
		}
		threshold := liveRows / meaningVectorsRebuildDivisor
		if liveRows%meaningVectorsRebuildDivisor != 0 {
			threshold++
		}
		if before.count < threshold {
			continue
		}
		var oldOID uint32
		if err := conn.QueryRow(ctx, `select to_regclass($1)::oid`, "public."+name).Scan(&oldOID); err != nil {
			return built, err
		}
		if err := beginMeaningVectorRebuild(ctx, conn, project, before, oldOID); err != nil {
			return built, fmt.Errorf("record meaning vector rebuild %s: %w", name, err)
		}
		start := time.Now()
		slog.Info("dispatch: rebuilding a meaning vector index", "index", name, "cutoff", before.cutoff, "deletions", before.count, "rows", liveRows)
		var buildErr error
		outlived, buildErr = s.buildOutlivingContext(ctx, pooled, locking, SearchIndex{Name: name}, table, true)
		if buildErr != nil {
			return built, fmt.Errorf("reindex meaning vector index %s: %w", name, buildErr)
		}
		if err := completeMeaningVectorBuild(ctx, conn, project, before, true); err != nil {
			return built, fmt.Errorf("record rebuilt meaning vector index %s: %w", name, err)
		}
		slog.Info("dispatch: rebuilt a meaning vector index", "index", name, "cutoff", before.cutoff, "took", time.Since(start).String())
		built = append(built, name)
		if err := s.vacuumMeaningVectorPartition(ctx, conn, project, table); err != nil {
			return built, err
		}
	}
	return built, nil
}
