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

var ErrMeaningVectorIndexBuildHeld = errors.New("another process holds the meaning vector index build lock")

// MeaningVectorGraphSuffix ends the name of a partition's graph: the HNSW index of
// meaning_vectors_p_<project> is meaning_vectors_p_<project>_hnsw. Every reader that finds a
// graph by its partition's name, in Go or in SQL (`<partition> || '` + MeaningVectorGraphSuffix +
// `'`), builds the name with it.
const MeaningVectorGraphSuffix = "_hnsw"

// meaningVectorPartitionAwaitsGraph is true while a project's partition of meaning_vectors still
// lacks a readable graph: no index named after it (MeaningVectorGraphSuffix) that is valid, ready
// and live.
const meaningVectorPartitionAwaitsGraph = `exists (select 1 from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		  and not exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || '` + MeaningVectorGraphSuffix + `' and i.indrelid = c.oid
			  and ` + searchIndexReadable + `))`

// meaningVectorIndexesPending reads, in one statement, whether the fill is done and unpaused,
// whether a project's partition still lacks a valid graph, and how many rows the default
// partition holds (counted only once the fill is done and unpaused).
const meaningVectorIndexesPending = `select f.done and not f.paused,
	` + meaningVectorPartitionAwaitsGraph + `,
	case when f.done and not f.paused then (select count(*) from public.meaning_vectors_default) else 0 end
	from public.meaning_vectors_fill f where f.singleton`

// MeaningVectorWorkSettled reports whether the meaning vectors owe nothing a server does on its
// own: every project has its partition (EnsureMeaningVectorPartitions makes the rest), and the
// fill is paused, which only an operator ends, or it is done and every project's partition holds a
// readable graph, the state in which BuildMeaningVectorIndexes builds nothing. While the fill runs,
// a project lacks its partition, or a partition awaits its graph after the fill, it reports false.
// It reads one statement without the fill's lease or the build lock, so a caller can poll it beside
// a serving process.
func (s *Store) MeaningVectorWorkSettled(ctx context.Context) (bool, error) {
	var settled bool
	if err := s.Pool.QueryRow(ctx, `select not exists (select 1 from public.projects p where not `+meaningVectorProjectHasPartition+`)
		and (f.paused or (f.done and not `+meaningVectorPartitionAwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return settled, nil
}

// BuildMeaningVectorIndexes builds named partitions' HNSW indexes after the fill.
// It is safe to call again to discover partitions created since a previous pass.
// It first reads meaningVectorIndexesPending on a pooled connection, and takes the build
// session, which pins one connection and closes it at the end, only when a partition awaits
// its graph: a pass while the fill runs or is paused, or once every graph is built, ends there.
func (s *Store) BuildMeaningVectorIndexes(ctx context.Context) (built []string, err error) {
	var ready, pending bool
	var defaultRows int64
	if err := s.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(&ready, &pending, &defaultRows); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if defaultRows != 0 {
		slog.Warn("dispatch: meaning vector default partition contains rows; use an exact scan", "rows", defaultRows)
	}
	if !ready || !pending {
		return nil, nil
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
	rows, err := conn.Query(ctx, `select c.relname, coalesce(p.key, ''), coalesce(`+searchIndexReadable+`, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '`+MeaningVectorGraphSuffix+`'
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
			slog.Debug("dispatch: skipping a meaning vector partition with no project", "partition", name)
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
	locking := s.IndexBuildLocking()
	for _, part := range partitions {
		name := part + MeaningVectorGraphSuffix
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

// createMeaningVectorIndex builds the index name on the partition part through the runner's
// IndexBuild, which writes the statement from its parts rather than reading it with libpg_query:
// the parser's first call would leave this serving process holding its compiled module, about
// 60 MiB of heap, for good (pgmigrate.IndexBuild).
//
// Just before each try of the statement, the one RetryMaintenanceDeadlocks runs again after a
// deadlock with a maintenance rebuild among them, it reads, on the build's own connection, the
// snapshot xmin, the build's horizon; once the try that made the graph valid has ended, it records
// that try's horizon with the graph's OID and file node in meaning_vectors_graph_builds: a
// concurrent build indexes the rows live in a snapshot it takes after that read, so the graph holds
// no entry of a copy whose delete committed before it, and a dirty row whose mark the horizon
// reaches covers nothing the graph holds (CleanMeaningVectorPartition). A build that outlives ctx
// records nothing, and a record that fails is logged: either leaves the partition's dirty rows to
// the index upkeep's horizon.
func (s *Store) createMeaningVectorIndex(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, part, name string) (meaningVectorIndexResult, error) {
	conn := pooled.Conn()
	table := pgx.Identifier{"public", part}.Sanitize()
	state, err := searchIndexStateOn(ctx, conn, table, name)
	if err != nil || state == searchIndexValid {
		return meaningVectorIndexResult{}, err
	}
	var done, paused bool
	if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
		return meaningVectorIndexResult{}, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if !done || paused {
		return meaningVectorIndexResult{paused: true}, nil
	}
	// A plain column with no predicate: PostgreSQL then sets the build's safe flag, and other
	// concurrent index builds in the database do not wait for this one.
	build := pgmigrate.IndexBuild{
		Name: "meaning vector index " + name, Schema: "public", Table: part, Index: name,
		Definition: fmt.Sprintf(`using hnsw (embedding_prefix halfvec_cosine_ops)
		with (m = %d, ef_construction = %d)`, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction),
	}
	start := time.Now()
	slog.Info("dispatch: building a meaning vector index", "index", name, "leftover", state == searchIndexLeftover)
	var outlived bool
	var horizon string
	try := 0
	// A build that meets a maintenance rebuild in a deadlock is tried again, so its watch gives way
	// (pgmigrate.DeadlockWithMaintenanceError); a build left to outlive ctx ends the retries.
	err = locking.RetryMaintenanceDeadlocks(ctx, build.Name, func(ctx context.Context) error {
		try++
		if err := conn.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&horizon); err != nil {
			return fmt.Errorf("read the horizon of meaning vector index %s: %w", name, err)
		}
		if s.meaningVectorBuildTry != nil {
			if err := s.meaningVectorBuildTry(try, horizon); err != nil {
				return err
			}
		}
		var err error
		outlived, err = s.buildOutlivingContext(ctx, pooled, name, table, func(sent func()) error {
			return locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, sent)
		})
		return err
	})
	if err != nil {
		return meaningVectorIndexResult{outlived: outlived}, fmt.Errorf("build meaning vector index %s: %w", name, err)
	}
	slog.Info("dispatch: built a meaning vector index", "index", name, "took", time.Since(start).String())
	if _, err := conn.Exec(ctx, `insert into public.meaning_vectors_graph_builds (partition_oid, graph_oid, graph_filenode, horizon)
		select i.indrelid, i.indexrelid, pg_relation_filenode(i.indexrelid), $2::text::xid8
		  from pg_index i where i.indexrelid = to_regclass($1)::oid and i.indisvalid
		on conflict (partition_oid) do update set graph_oid = excluded.graph_oid, graph_filenode = excluded.graph_filenode,
		   horizon = excluded.horizon, built_at = excluded.built_at`, pgx.Identifier{"public", name}.Sanitize(), horizon); err != nil {
		slog.Warn(meaningVectorGraphBuildUnrecordedLine, "index", name, "horizon", horizon, "error", err)
	}
	return meaningVectorIndexResult{created: true, outlived: outlived}, nil
}

const meaningVectorGraphBuildUnrecordedLine = "dispatch: recording a meaning vector index's build horizon failed; its partition's dirty rows wait for the index upkeep's rebuild of it"
