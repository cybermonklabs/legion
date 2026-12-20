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

// meaningVectorOwnerSeekSuffix names a partition's owner seek index after the partition, as
// meaning_vectors_repair_owner_batch (migration 20261220161500) looks it up, and
// meaningVectorOwnerSeekKey is its key: an owner's copies in id order, so a repair's batch seeks from
// its cursor and reads at most its batch.
const (
	meaningVectorOwnerSeekSuffix = "_owner_seek"
	meaningVectorOwnerSeekKey    = "(kind, owner_id, id)"
)

// meaningVectorPartitionAwaits is true while a project's partition of meaning_vectors lacks a
// readable index named after it with suffix: valid, ready and live.
func meaningVectorPartitionAwaits(suffix string) string {
	return `exists (select 1 from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		  and not exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || '` + suffix + `' and i.indrelid = c.oid
			  and ` + searchIndexReadable + `))`
}

var (
	meaningVectorPartitionAwaitsGraph = meaningVectorPartitionAwaits("_hnsw")
	meaningVectorPartitionAwaitsSeek  = meaningVectorPartitionAwaits(meaningVectorOwnerSeekSuffix)
)

// meaningVectorIndexesPending reads, in one statement, whether the fill is done and unpaused,
// whether a project's partition still lacks a valid graph, whether one lacks a valid owner seek
// index, and how many rows the default partition holds by its planner estimate (read only once the
// fill is done and unpaused). The estimate is pg_class's, which takes no lock of the partition: a
// count would wait behind an attach that holds it, and queue every later writer of the partition
// behind that wait.
var meaningVectorIndexesPending = `select f.done and not f.paused,
	` + meaningVectorPartitionAwaitsGraph + `,
	` + meaningVectorPartitionAwaitsSeek + `,
	case when f.done and not f.paused then (select greatest(c.reltuples, 0)::bigint from pg_class c
		where c.oid = 'public.meaning_vectors_default'::regclass) else 0 end
	from public.meaning_vectors_fill f where f.singleton`

// MeaningVectorWorkSettled reports whether the meaning vectors owe nothing a server does on its
// own: every project has its partition (EnsureMeaningVectorPartitions makes the rest), each with a
// valid owner seek index, and the fill is paused, which only an operator ends, or it is done and
// every project's partition holds a readable graph, the state in which BuildMeaningVectorIndexes
// builds nothing. While the fill runs, a project lacks its partition, or a partition awaits its
// seek index or, after the fill, its graph, it reports false.
// It reads one statement without the fill's lease or the build lock, so a caller can poll it beside
// a serving process.
func (s *Store) MeaningVectorWorkSettled(ctx context.Context) (bool, error) {
	var settled bool
	if err := s.Pool.QueryRow(ctx, `select not exists (select 1 from public.projects p where not `+meaningVectorProjectHasPartition+`)
		and not `+meaningVectorPartitionAwaitsSeek+`
		and (f.paused or (f.done and not `+meaningVectorPartitionAwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return settled, nil
}

// BuildMeaningVectorIndexes builds, on each project's partition, its owner seek index whatever the
// fill's state, and its HNSW index once the fill is done and unpaused.
// It is safe to call again to discover partitions created since a previous pass.
// It first reads meaningVectorIndexesPending on a pooled connection, and takes the build
// session, which pins one connection and closes it at the end, only when a partition awaits its
// seek index, or awaits its graph once the fill is done: otherwise the pass ends there.
// It builds a partition's seek index before its graph, so that partition's owner repairs seek
// (migration 20261220161500) before the longer graph build begins. A build that fails leaves an
// INVALID index, which the next pass drops and builds again (pgmigrate.IndexBuild).
func (s *Store) BuildMeaningVectorIndexes(ctx context.Context) (built []string, err error) {
	var ready, graphPending, seekPending bool
	var defaultRows int64
	if err := s.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(&ready, &graphPending, &seekPending, &defaultRows); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if defaultRows != 0 {
		slog.Warn("dispatch: meaning vector default partition contains rows; use an exact scan", "rows", defaultRows)
	}
	if !seekPending && (!ready || !graphPending) {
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
	graphs := done && !paused
	// The default partition is listed by name alone: pg_relation_size opens the relation it
	// measures, and on the default partition it would wait behind an attach.
	rows, err := conn.Query(ctx, `select c.relname, coalesce(p.key, ''), coalesce(`+searchIndexReadable+`, false)
		from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		left join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		order by case when c.relname = 'meaning_vectors_default' then 0
			else pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) end, c.relname`)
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
	if graphs && len(missing) != 0 {
		slog.Info("dispatch: meaning vector partitions awaiting indexes", "partitions", missing)
	}
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	graph := fmt.Sprintf(`using hnsw (embedding_prefix halfvec_cosine_ops)
		with (m = %d, ef_construction = %d)`, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction)
	for _, part := range partitions {
		for _, index := range []struct {
			name, definition string
			afterFill        bool
		}{
			{part + meaningVectorOwnerSeekSuffix, meaningVectorOwnerSeekKey, false},
			{part + "_hnsw", graph, true},
		} {
			if index.afterFill && !graphs {
				continue
			}
			result, err := s.createMeaningVectorIndex(ctx, pooled, locking, part, index.name, index.definition, index.afterFill)
			outlived = result.outlived
			if err != nil {
				return built, err
			}
			if result.paused {
				graphs = false
				continue
			}
			if result.created {
				built = append(built, index.name)
			}
		}
	}
	return built, nil
}

type meaningVectorIndexResult struct {
	created  bool
	outlived bool
	paused   bool
}

// createMeaningVectorIndex builds the index name, of definition, on the partition part through the
// runner's IndexBuild, which writes the statement from its parts rather than reading it with
// libpg_query: the parser's first call would leave this serving process holding its compiled
// module, about 60 MiB of heap, for good (pgmigrate.IndexBuild). An index built only after the fill
// (afterFill) answers paused, building nothing, while the fill runs or is paused.
func (s *Store) createMeaningVectorIndex(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, part, name, definition string, afterFill bool) (meaningVectorIndexResult, error) {
	conn := pooled.Conn()
	table := pgx.Identifier{"public", part}.Sanitize()
	state, err := searchIndexStateOn(ctx, conn, table, name)
	if err != nil || state == searchIndexValid {
		return meaningVectorIndexResult{}, err
	}
	if afterFill {
		var done, paused bool
		if err := conn.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused); err != nil {
			return meaningVectorIndexResult{}, fmt.Errorf("read meaning vector fill: %w", err)
		}
		if !done || paused {
			return meaningVectorIndexResult{paused: true}, nil
		}
	}
	// Plain columns with no predicate: PostgreSQL then sets the build's safe flag, and other
	// concurrent index builds in the database do not wait for this one.
	build := pgmigrate.IndexBuild{
		Name: "meaning vector index " + name, Schema: "public", Table: part, Index: name, Definition: definition,
	}
	start := time.Now()
	slog.Info("dispatch: building a meaning vector index", "index", name, "leftover", state == searchIndexLeftover)
	outlived, err := s.buildOutlivingContext(ctx, pooled, name, table, func(building context.Context, sent func()) error {
		return locking.ExecIndexBuildOutlivingCancel(building, conn, build, nil, sent)
	})
	if err != nil {
		return meaningVectorIndexResult{outlived: outlived}, fmt.Errorf("build meaning vector index %s: %w", name, err)
	}
	slog.Info("dispatch: built a meaning vector index", "index", name, "took", time.Since(start).String())
	return meaningVectorIndexResult{created: true, outlived: outlived}, nil
}
