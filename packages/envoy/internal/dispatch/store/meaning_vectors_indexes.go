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
	meaningVectorsHNSWM              = 48
	meaningVectorsHNSWEFConstruction = 400
)

var ErrMeaningVectorIndexBuildHeld = errors.New("another session holds the meaning vector index build lock")

const meaningVectorPartitionAwaitsGraph = `exists (select 1 from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public' and not ` + HiddenProjectSQL + `
		  and not exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw' and i.indrelid = c.oid
			  and ` + searchIndexReadable + `))`

const meaningVectorIndexesPending = `select f.done and not f.paused,
	` + meaningVectorPartitionAwaitsGraph + `,
	case when f.done and not f.paused then (select count(*) from public.meaning_vectors_default held
		where not exists (select from public.projects p where p.key = held.project_key and ` + HiddenProjectSQL + `)) else 0 end
	from public.meaning_vectors_fill f where f.singleton`

func (s *Store) MeaningVectorWorkSettled(ctx context.Context) (bool, error) {
	var settled bool
	if err := s.Pool.QueryRow(ctx, `select not exists (select 1 from public.projects p where `+meaningVectorPartitionOwed+`)
		and not exists (select 1 from public.projects p where `+meaningVectorPartitionMustGo+`)
		and (f.paused or (f.done and not `+meaningVectorPartitionAwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", ProgressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return settled, nil
}

func (s *Store) BuildMeaningVectorIndexes(ctx context.Context) (built []string, err error) {
	var ready, pending bool
	var defaultRows int64
	if err := s.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(&ready, &pending, &defaultRows); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if defaultRows != 0 {
		slog.Warn("dispatch: meaning vector default partition contains rows; use an exact scan", "rows", defaultRows)
	}
	if err := s.meaningVectorFirstTries(ctx, ready && pending); err != nil {
		return nil, err
	}
	if !ready || !pending {
		return nil, nil
	}
	conns, err := s.backgroundBuildConns()
	if err != nil {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, conns, meaningVectorsIndexLockKey, ErrMeaningVectorIndexBuildHeld)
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
	rows, err := conn.Query(ctx, `select c.relname, coalesce(p.key, ''), coalesce(`+searchIndexReadable+`, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key) and not `+HiddenProjectSQL+`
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
			slog.Debug("dispatch: skipping a meaning vector partition that gets no graph", "partition", name)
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
	if len(missing) != 0 {
		slog.Info("dispatch: meaning vector partitions awaiting indexes", "partitions", missing)
	}
	locking := s.locking
	locking.WatchConn = s.indexBuildWatchConn(conns)
	for _, part := range partitions {
		name := part + "_hnsw"
		result, err := s.createMeaningVectorIndex(ctx, pooled, locking, part, name)
		outlived = result.outlived
		if err != nil {
			return built, err
		}
		if result.paused {
			return built, nil
		}
		if result.created {
			built = append(built, name)
		}
	}
	return built, nil
}

type meaningVectorIndexResult struct {
	created  bool
	outlived bool
	paused   bool
}

func (s *Store) createMeaningVectorIndex(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, part, name string) (meaningVectorIndexResult, error) {
	conn := pooled.Conn()
	table := pgx.Identifier{"public", part}.Sanitize()
	var done, paused, takesGraph, recorded bool
	if err := conn.QueryRow(ctx, `select f.done, f.paused, exists (select from public.projects p
			where public.meaning_vectors_partition_name(p.key) = $1 and `+meaningVectorProjectHasPartition+` and not `+HiddenProjectSQL+`),
			exists (select from public.index_build_declarations d
				where d.version = 0 and d.schema = 'public' and d.index_name = $2)
		from public.meaning_vectors_fill f where f.singleton`, part, name).Scan(&done, &paused, &takesGraph, &recorded); err != nil {
		return meaningVectorIndexResult{}, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if !done || paused {
		return meaningVectorIndexResult{paused: true}, nil
	}
	if !takesGraph {
		return meaningVectorIndexResult{}, nil
	}
	state, err := searchIndexStateOn(ctx, conn, table, name)
	if err != nil || state == searchIndexValid {
		return meaningVectorIndexResult{}, err
	}
	if !recorded {
		slog.Info("dispatch: a meaning vector index waits for its first try to be recorded; the next pass builds it", "index", name)
		return meaningVectorIndexResult{}, nil
	}
	if err := deferToIndexBuildKeys(ctx, conn, owedIndexBuildKey, searchIndexBuildKey); err != nil {
		return meaningVectorIndexResult{}, err
	}
	if err := deferToPartialIndexBuilds(ctx, conn); err != nil {
		return meaningVectorIndexResult{}, err
	}
	build := pgmigrate.IndexBuild{
		Name: "meaning vector index " + name, Schema: "public", Table: part, Index: name,
		Definition: fmt.Sprintf(`using hnsw (embedding_prefix halfvec_cosine_ops)
		with (m = %d, ef_construction = %d)`, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction),
		Before: deferToPartialIndexBuilds,
	}
	start := time.Now()
	slog.Info("dispatch: building a meaning vector index", "index", name, "leftover", state == searchIndexLeftover)
	outlived, err := s.buildOutlivingContext(ctx, pooled, name, table, nil, func(sent, _ func()) error {
		return locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, sent)
	})
	if err != nil {
		return meaningVectorIndexResult{outlived: outlived}, fmt.Errorf("build meaning vector index %s: %w", name, backgroundGiveWay(err))
	}
	slog.Info("dispatch: built a meaning vector index", "index", name, "took", time.Since(start).String())
	if err := deleteFirstTry(ctx, conn, "public", name); err != nil {
		return meaningVectorIndexResult{created: true}, err
	}
	return meaningVectorIndexResult{created: true, outlived: outlived}, nil
}
