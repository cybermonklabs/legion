package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every graph of meaning_vectors builds at m 16 and ef_construction 64: at m 48 and
// ef_construction 400 a build took about ten times as long and its walks were 1.6 to 2.3 times
// slower, at the same recall.
const (
	meaningGraphM              = 16
	meaningGraphEFConstruction = 64
)

// MeaningVectorGraphSuffix ends the name of each HNSW graph of meaning_vectors (MeaningGraphName).
// A partition's name followed by it alone names the partition's one graph of every kind, which no
// release builds any longer and RetireIndexes drops.
const MeaningVectorGraphSuffix = "_hnsw"

// meaningGraphSuffixesSQL is the end of each graph's name after its partition's (MeaningGraphName),
// as an SQL array.
var meaningGraphSuffixesSQL = func() string {
	quoted := make([]string, len(MeaningGraphKinds))
	for i, kind := range MeaningGraphKinds {
		quoted[i] = QuoteLiteral(MeaningGraphName("", kind.Key))
	}
	return "array[" + strings.Join(quoted, ", ") + "]"
}()

// meaningVectorPartitionAwaitsGraph is true while a project's partition of meaning_vectors still
// lacks a readable graph of one of MeaningGraphKinds: no index of its name that is valid, ready and
// live.
var meaningVectorPartitionAwaitsGraph = `exists (select 1 from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		cross join unnest(` + meaningGraphSuffixesSQL + `) s(suffix)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		  and not exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid
			  and ` + searchIndexReadable + `))`

// meaningVectorIndexesPending reads, in one statement, whether the fill is done and unpaused,
// whether a project's partition still lacks a readable graph, and how many rows the default
// partition holds (counted only once the fill is done and unpaused).
var meaningVectorIndexesPending = `select f.done and not f.paused,
	` + meaningVectorPartitionAwaitsGraph + `,
	case when f.done and not f.paused then (select count(*) from public.meaning_vectors_default) else 0 end
	from public.meaning_vectors_fill f where f.singleton`

// meaningVectorPartitionHasGraph is true where the partition that the text expression partition
// names holds any of its graphs, readable or not: from the first graph build of a partition on, the
// repeat pass keeps its text_repeat marks, and before it markPartitionRepeats sets them all.
func meaningVectorPartitionHasGraph(partition string) string {
	return `exists (select from pg_class x where x.relnamespace = 'public'::regnamespace
		and x.relname = any(array(select ` + partition + ` || g from unnest(` + meaningGraphSuffixesSQL + `) g)))`
}

// meaningVectorGraphsSQL lists, smallest partition first and then in MeaningGraphKinds' order, each
// graph of each partition of meaning_vectors, with its partition's project (empty for none),
// whether it is valid, ready and live, and whether the partition holds any of its graphs.
var meaningVectorGraphsSQL = `select c.relname::text, coalesce(p.key, ''), s.suffix,
		coalesce((select ` + searchIndexReadable + ` from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid), false),
		` + meaningVectorPartitionHasGraph("c.relname") + `
	from pg_inherits h
	join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
	left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
	cross join unnest(` + meaningGraphSuffixesSQL + `) with ordinality s(suffix, place)
	where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
	order by pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0), c.relname, s.place`

// MeaningVectorWorkSettled reports whether the meaning vectors owe nothing a server does on its
// own: every project has its partition (EnsureMeaningVectorPartitions makes the rest), and the
// fill is paused, which only an operator ends, or it is done and every project's partition holds
// each of its graphs readable, the state in which BuildMeaningVectorIndexes builds nothing. While
// the fill runs, a project lacks its partition, or a partition awaits a graph after the fill, it
// reports false. It reads one statement without the fill's lease or the build lock, so a caller can
// poll it beside a serving process.
func (s *Store) MeaningVectorWorkSettled(ctx context.Context) (bool, error) {
	var settled bool
	if err := s.Pool.QueryRow(ctx, `select not exists (select 1 from public.projects p where not `+meaningVectorProjectHasPartition+`)
		and (f.paused or (f.done and not `+meaningVectorPartitionAwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return settled, nil
}

// MeaningGraphBuild is one graph that awaits its build, as BuildMeaningVectorIndexes lists it for
// runMeaningGraphBuilds.
type MeaningGraphBuild struct {
	Partition string
	Kind      MeaningGraphKind
	// Rows is the partition's rows of the graph's kind, by which the build is sized.
	Rows int64
	// Index is the build itself, with no Settings: runMeaningGraphBuilds sizes them.
	Index pgmigrate.IndexBuild
}

// meaningGraphIndexBuild is the concurrent build of kind's graph on partition. It goes through the
// migration runner's IndexBuild, which writes the statement from its parts rather than reading it
// with libpg_query: the parser's first call would leave this serving process holding its compiled
// module, about 60 MiB of heap, for good.
func meaningGraphIndexBuild(partition string, kind MeaningGraphKind) pgmigrate.IndexBuild {
	name := MeaningGraphName(partition, kind.Key)
	definition := fmt.Sprintf("using hnsw (%s %s) with (m = %d, ef_construction = %d)",
		kind.Column, kind.OpClass, meaningGraphM, meaningGraphEFConstruction)
	if kind.Predicate != "" {
		definition += " where " + kind.Predicate
	}
	return pgmigrate.IndexBuild{Name: "meaning graph " + name, Schema: "public", Table: partition, Index: name, Definition: definition}
}

// BuildMeaningVectorIndexes builds, once the fill is done and unpaused, each graph of
// MeaningGraphKinds that a project's partition of meaning_vectors lacks or holds unreadable, and
// answers the names it built. It is safe to call again to discover partitions created since a
// previous pass. It first reads meaningVectorIndexesPending on a pooled connection and ends there
// while the fill runs or is paused, or once every graph is built. Otherwise it lists every graph
// that awaits its build, with its partition's rows of its kind, sets the text_repeat marks of each
// partition before its first build (markPartitionRepeats), and hands the list to
// runMeaningGraphBuilds under budget.
func (s *Store) BuildMeaningVectorIndexes(ctx context.Context, budget GraphBuildBudget) (built []string, err error) {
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
	builds, first, err := s.awaitedMeaningGraphs(ctx)
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	for _, partition := range first {
		if err := s.markPartitionRepeats(ctx, partition); err != nil {
			return nil, err
		}
	}
	return s.runMeaningGraphBuilds(ctx, budget, builds)
}

// awaitedMeaningGraphs lists each graph of a project's partition that is not valid, ready and live,
// with its partition's rows of its kind, and each partition of them that holds none of its graphs
// yet, whose first build it is.
func (s *Store) awaitedMeaningGraphs(ctx context.Context) (builds []MeaningGraphBuild, first []string, err error) {
	rows, err := s.Pool.Query(ctx, meaningVectorGraphsSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("list meaning vector graphs: %w", err)
	}
	type graph struct {
		partition, project, suffix string
		ready, partitionBuilt      bool
	}
	graphs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graph, error) {
		var g graph
		err := row.Scan(&g.partition, &g.project, &g.suffix, &g.ready, &g.partitionBuilt)
		return g, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list meaning vector graphs: %w", err)
	}
	foundDefault := false
	var awaiting []string
	for _, g := range graphs {
		switch {
		case g.partition == "meaning_vectors_default":
			foundDefault = true
		case g.project == "":
			slog.Debug("dispatch: skipping a meaning vector partition with no project", "partition", g.partition)
		case !g.ready:
			kind, ok := meaningGraphKindOfSuffix(g.suffix)
			if !ok {
				return nil, nil, fmt.Errorf("no graph kind ends %q", g.suffix)
			}
			var count int64
			if err := s.Pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", g.partition}.Sanitize()+` where kind = $1`,
				kind.VectorKind).Scan(&count); err != nil {
				return nil, nil, fmt.Errorf("count %s's %s rows: %w", g.partition, kind.VectorKind, err)
			}
			builds = append(builds, MeaningGraphBuild{Partition: g.partition, Kind: kind, Rows: count, Index: meaningGraphIndexBuild(g.partition, kind)})
			awaiting = append(awaiting, MeaningGraphName(g.partition, kind.Key))
			if !g.partitionBuilt && (len(first) == 0 || first[len(first)-1] != g.partition) {
				first = append(first, g.partition)
			}
		}
	}
	if !foundDefault {
		return nil, nil, errors.New("meaning vector table has no default partition")
	}
	if len(awaiting) != 0 {
		slog.Info("dispatch: meaning vector graphs awaiting their builds", "graphs", awaiting)
	}
	return builds, first, nil
}

// meaningGraphKindOfSuffix is the graph kind whose graphs' names end suffix.
func meaningGraphKindOfSuffix(suffix string) (MeaningGraphKind, bool) {
	for _, kind := range MeaningGraphKinds {
		if MeaningGraphName("", kind.Key) == suffix {
			return kind, true
		}
	}
	return MeaningGraphKind{}, false
}

// meaningVectorRepeatRanges is how many ranges of owners markPartitionRepeats sets a partition's
// marks in, one transaction each: the ranges of an owner id's first two hex digits.
const meaningVectorRepeatRanges = 256

// markPartitionRepeats sets the text_repeat mark of every document and comment window of partition
// before its first graph build, so the bit graphs are built without the windows that repeat
// another of their owner's: the fill writes millions of windows, which no per-owner pass could take
// before that build. It runs meaning_vectors_set_repeats over each range of owners in a REPEATABLE
// READ transaction of its own under a 2-second lock_timeout, and deletes in it the queue rows of
// those owners: both statements read the one snapshot, so the delete takes only rows the marks
// already answer, and a row a writer commits later stays for the repeat pass. A range that meets a
// lock timeout or a serialization failure runs again. A partition with no document or comment
// window costs one read.
func (s *Store) markPartitionRepeats(ctx context.Context, partition string) error {
	var project string
	var windows bool
	if err := s.Pool.QueryRow(ctx, `select p.key, exists (select from `+pgx.Identifier{"public", partition}.Sanitize()+`
			where kind in ('document_block', 'comment_block'))
		from public.projects p where public.meaning_vectors_partition_name(p.key) = $1`, partition).Scan(&project, &windows); err != nil {
		return fmt.Errorf("read %s's windows: %w", partition, err)
	}
	if !windows {
		return nil
	}
	start := time.Now()
	for i := range meaningVectorRepeatRanges {
		lo := fmt.Sprintf("%02x", i)
		if i == 0 {
			lo = ""
		}
		var hi *string
		if i+1 < meaningVectorRepeatRanges {
			next := fmt.Sprintf("%02x", i+1)
			hi = &next
		}
		for {
			err := markRepeatRange(ctx, s.Pool, project, lo, hi)
			if err == nil {
				break
			}
			if state := ReadSQLState(err); ctx.Err() != nil || !state.Is(pgerrcode.LockNotAvailable) && !state.Is(pgerrcode.SerializationFailure) {
				return fmt.Errorf("mark %s's repeats of owners from %q: %w", partition, lo, err)
			}
		}
	}
	slog.Info("dispatch: marked a meaning vector partition's repeated windows before its first graph build", "partition", partition, "took", time.Since(start).String())
	return nil
}

// markRepeatRange is one range of markPartitionRepeats.
func markRepeatRange(ctx context.Context, pool *Pool, project, lo string, hi *string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	batch := &pgx.Batch{}
	QueueExec(batch, "bound the range", `set local lock_timeout = '2s'`)
	QueueExec(batch, "mark the range", `select public.meaning_vectors_set_repeats($1, null, $2, $3)`, project, lo, hi)
	QueueExec(batch, "delete the range's queue rows", `delete from public.meaning_vectors_repeat_queue q
		where q.project_key = $1 and q.kind in ('document_block', 'comment_block')
		  and q.owner_id >= $2 and ($3::text is null or q.owner_id < $3)`, project, lo, hi)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
