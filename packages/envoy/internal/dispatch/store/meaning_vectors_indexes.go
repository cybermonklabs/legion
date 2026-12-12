package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const meaningVectorsIndexLockKey int64 = 0x4d56454349445842

const (
	meaningVectorsHNSWM                    = 48
	meaningVectorsHNSWEFConstruction       = 400
	meaningVectorsRebuildDivisor     int64 = 10
)

var ErrMeaningVectorIndexBuildHeld = errors.New("another process holds the meaning vector index build lock")

// BuildMeaningVectorIndexes builds and maintains named partitions' HNSW indexes after the fill.
// It is safe to call again to discover partitions created since a previous pass.
func (s *Store) BuildMeaningVectorIndexes(ctx context.Context) (built []string, err error) {
	if err := s.EnsureMeaningVectorPartitions(ctx); err != nil {
		return nil, fmt.Errorf("ensure meaning vector partitions: %w", err)
	}
	pooled, err := s.acquireIndexBuildSession(ctx, meaningVectorsIndexLockKey, ErrMeaningVectorIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
	var outlived bool
	defer func() {
		if !outlived {
			err = s.finishIndexBuildSession(ctx, pooled, meaningVectorsIndexLockKey, "the meaning vector index build lock", err)
		}
	}()
	var done, paused bool
	if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if !done || paused {
		return nil, nil
	}
	rows, err := conn.Query(ctx, `select c.relname, coalesce(p.key, ''), coalesce(i.indisvalid and i.indisready and i.indislive, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		left join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		order by pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0), c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list meaning vector partitions: %w", err)
	}
	type partitionInfo struct{ name, project string }
	var partitions []partitionInfo
	var missing []string
	foundDefault := false
	for rows.Next() {
		var name, project string
		var ready bool
		if err := rows.Scan(&name, &project, &ready); err != nil {
			rows.Close()
			return nil, err
		}
		if name == "meaning_vectors_default" {
			foundDefault = true
			continue
		}
		if project == "" {
			slog.Debug("dispatch: skipping a meaning vector partition with no project", "partition", name)
			continue
		}
		partitions = append(partitions, partitionInfo{name, project})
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
	for _, part := range partitions {
		if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
			return built, fmt.Errorf("read meaning vector fill: %w", err)
		}
		if !done || paused {
			return built, nil
		}
		project := part.project
		name := part.name + "_hnsw"
		table := pgx.Identifier{"public", part.name}.Sanitize()
		active, err := s.recoverMeaningVectorBuild(ctx, conn, project, table, name)
		if err != nil {
			return built, err
		}
		if active {
			continue
		}
		created, detached, err := s.createMeaningVectorIndex(ctx, pooled, locking, project, table, name)
		outlived = detached
		if err != nil {
			return built, err
		}
		if created {
			built = append(built, name)
		}
		rebuilt, detached, err := s.rebuildMeaningVectorIndex(ctx, pooled, locking, project, table, name)
		outlived = detached
		if rebuilt {
			built = append(built, name)
		}
		if err != nil {
			return built, err
		}
	}
	return built, nil
}

func (s *Store) recoverMeaningVectorBuild(ctx context.Context, conn *pgx.Conn, project, table, name string) (bool, error) {
	rebuild, err := readMeaningVectorRebuild(ctx, conn, project)
	if err != nil {
		return false, fmt.Errorf("read meaning vector rebuild state for %s: %w", project, err)
	}
	if rebuild.active {
		active, err := meaningVectorBuildActive(ctx, conn, table, name, rebuild.oldOID == 0)
		if err != nil || active {
			return active, err
		}
		var currentOID uint32
		if err := conn.QueryRow(ctx, `select coalesce(to_regclass($1)::oid, 0::oid)`, "public."+name).Scan(&currentOID); err != nil {
			return false, err
		}
		state, err := searchIndexStateOn(ctx, conn, table, name)
		if err != nil {
			return false, err
		}
		if currentOID != 0 && currentOID != rebuild.oldOID && state == searchIndexValid {
			if err := completeMeaningVectorBuild(ctx, conn, project, rebuild.before, rebuild.oldOID != 0); err != nil {
				return false, fmt.Errorf("recover meaning vector index %s: %w", name, err)
			}
		} else {
			if err := s.cleanupMeaningVectorReindexLeftovers(ctx, conn, table, name); err != nil {
				return false, err
			}
			if err := clearMeaningVectorRebuild(ctx, conn, project); err != nil {
				return false, err
			}
		}
	}
	if err := s.cleanupMeaningVectorReindexLeftovers(ctx, conn, table, name); err != nil {
		return false, fmt.Errorf("clean meaning vector reindex leftovers for %s: %w", name, err)
	}
	return false, nil
}

func (s *Store) createMeaningVectorIndex(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, project, table, name string) (bool, bool, error) {
	conn := pooled.Conn()
	var done, paused bool
	if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
		return false, false, err
	}
	if !done || paused {
		return false, false, nil
	}
	state, err := searchIndexStateOn(ctx, conn, table, name)
	if err != nil || state == searchIndexValid {
		return false, false, err
	}
	before, err := meaningVectorDeletions(ctx, conn, project)
	if err != nil {
		return false, false, fmt.Errorf("read deletion count for %s: %w", project, err)
	}
	if err := beginMeaningVectorRebuild(ctx, conn, project, before, 0); err != nil {
		return false, false, fmt.Errorf("record initial meaning vector build %s: %w", name, err)
	}
	statement := fmt.Sprintf(`create index concurrently if not exists %s on %s using hnsw
		((subvector(embedding, 1, 1024)::halfvec(1024)) halfvec_cosine_ops)
		with (m = %d, ef_construction = %d)`,
		pgx.Identifier{name}.Sanitize(), table, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction)
	start := time.Now()
	slog.Info("dispatch: building a meaning vector index", "index", name, "leftover", state == searchIndexLeftover)
	outlived, err := s.buildOutlivingContext(ctx, pooled, name, table, func(sent func()) error {
		migration := pgmigrate.Migration{Name: "meaning vector index " + name, SQL: statement, NonTransactional: true}
		return locking.ExecNonTransactionalOutlivingCancel(ctx, conn, migration, nil, sent)
	})
	if err != nil {
		return false, outlived, fmt.Errorf("build meaning vector index %s: %w", name, err)
	}
	if err := completeMeaningVectorBuild(ctx, conn, project, before, false); err != nil {
		return false, false, fmt.Errorf("record meaning vector index %s: %w", name, err)
	}
	slog.Info("dispatch: built a meaning vector index", "index", name, "took", time.Since(start).String())
	return true, false, nil
}

func (s *Store) rebuildMeaningVectorIndex(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, project, table, name string) (bool, bool, error) {
	conn := pooled.Conn()
	var done, paused bool
	if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
		return false, false, err
	}
	if !done || paused {
		return false, false, nil
	}
	pending, err := meaningVectorVacuumPending(ctx, conn, project)
	if err != nil {
		return false, false, fmt.Errorf("read meaning vector vacuum state for %s: %w", project, err)
	}
	if pending {
		if err := s.vacuumMeaningVectorPartition(ctx, conn, project, table); err != nil {
			return false, false, err
		}
	}
	before, err := meaningVectorDeletions(ctx, conn, project)
	if err != nil {
		return false, false, fmt.Errorf("read deletion count for %s: %w", project, err)
	}
	if before.count == 0 {
		return false, false, nil
	}
	var liveRows int64
	if err := conn.QueryRow(ctx, `select greatest(reltuples, 0)::bigint from pg_class where oid=to_regclass($1)`, table).Scan(&liveRows); err != nil {
		return false, false, fmt.Errorf("estimate meaning vectors in %s: %w", table, err)
	}
	threshold := (liveRows + meaningVectorsRebuildDivisor - 1) / meaningVectorsRebuildDivisor
	if before.count < threshold {
		return false, false, nil
	}
	var oldOID uint32
	if err := conn.QueryRow(ctx, `select to_regclass($1)::oid`, "public."+name).Scan(&oldOID); err != nil {
		return false, false, err
	}
	if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
		return false, false, err
	}
	if !done || paused {
		return false, false, nil
	}
	if err := beginMeaningVectorRebuild(ctx, conn, project, before, oldOID); err != nil {
		return false, false, fmt.Errorf("record meaning vector rebuild %s: %w", name, err)
	}
	start := time.Now()
	slog.Info("dispatch: rebuilding a meaning vector index", "index", name, "cutoff", before.cutoff, "deletions", before.count, "rows", liveRows)
	outlived, err := s.buildOutlivingContext(ctx, pooled, name, table, func(sent func()) error {
		return locking.ExecConcurrentReindexOutlivingCancel(ctx, conn, pgx.Identifier{"public", name}, sent)
	})
	if err != nil {
		return false, outlived, fmt.Errorf("reindex meaning vector index %s: %w", name, err)
	}
	if err := completeMeaningVectorBuild(ctx, conn, project, before, true); err != nil {
		return false, false, fmt.Errorf("record rebuilt meaning vector index %s: %w", name, err)
	}
	slog.Info("dispatch: rebuilt a meaning vector index", "index", name, "cutoff", before.cutoff, "took", time.Since(start).String())
	if err := s.vacuumMeaningVectorPartition(ctx, conn, project, table); err != nil {
		return true, false, err
	}
	return true, false, nil
}
