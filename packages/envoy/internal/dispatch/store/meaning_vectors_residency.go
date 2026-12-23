package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MeaningVectorGraph names a partition's files and its graph's: the partition's and the HNSW
// index's OIDs and their current filenodes. A REINDEX CONCURRENTLY swaps in an index of the same
// name and another OID; a plain REINDEX, a VACUUM FULL or a CLUSTER keeps the OID and writes a new
// file. Either leaves the pages a prewarm read behind, so the four together are what tells a
// prewarmed graph from its replacement.
type MeaningVectorGraph struct {
	PartitionOID, PartitionFilenode, OID, Filenode uint32
}

// MeaningVectorIndex is one graph of a named partition of meaning_vectors that is valid, ready and
// live: the project whose partition it is, its graph kind (MeaningGraphKind.Key), the partition's
// table and the graph's name, the files of both, the graph's size in blocks, and whether a prewarm
// pass has recorded it read into shared buffers in the server's current epoch
// (meaning_vectors_residency), which a search reads as walkable (ReadMeaningReach).
type MeaningVectorIndex struct {
	Project  string
	Kind     string
	Table    string
	Index    string
	Graph    MeaningVectorGraph
	Blocks   int64
	Resident bool
}

// MeaningReachState is how a meaning arm of one graph kind reaches one project's slice: the copies
// of the kind in the project's partition.
type MeaningReachState int

const (
	// MeaningReachExact is a slice small enough to read exactly (meaningSliceExact), whatever its
	// graph's state.
	MeaningReachExact MeaningReachState = iota + 1
	// MeaningReachWalked is a larger slice whose graph is valid, ready and live and recorded read
	// into shared buffers by its and its partition's current files in the epoch of the server's
	// current start.
	MeaningReachWalked
	// MeaningReachCold is a larger slice whose graph is valid, ready and live and not so recorded.
	MeaningReachCold
	// MeaningReachMissing is a larger slice with no valid, ready and live graph: none is built, or
	// the project has no partition and its copies sit in the default one.
	MeaningReachMissing
)

// MeaningReach is one slice's state and its copies: the partition's statistics' estimate, uncapped,
// or, for a partition never analyzed and for copies in the default partition, a count of them
// capped at the kind's bound and one more.
type MeaningReach struct {
	State  MeaningReachState
	Copies int64
}

// meaningVectorResidentSQL is true of the partition c and its graph x where a prewarm pass recorded
// the graph, by its and the partition's current files, in the epoch of the server's current start
// (RecordMeaningVectorResidency). Crash recovery truncates both unlogged tables, and a clean
// restart leaves an epoch whose start no longer matches, so after either no graph is resident.
const meaningVectorResidentSQL = `exists (select from public.meaning_vectors_residency r
         join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch and e.server_started = pg_postmaster_start_time()
        where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
          and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))`

// MeaningVectorGraphOf is true of graph, a pg_class row, where it is the one graph of every kind of
// partition, the pg_class row of a meaning_vectors partition: the relation of partition's namespace
// named partition's name and MeaningVectorGraphSuffix. ReadMeaningVectorReach and api's gate
// (meaningVectorGraphsSQL) find a partition's graph through it.
func MeaningVectorGraphOf(partition, graph string) string {
	return graph + ".relnamespace = " + partition + ".relnamespace and " + graph + ".relname = " + partition + ".relname || '" + MeaningVectorGraphSuffix + "'"
}

// meaningGraphNameSQL is MeaningGraphName in SQL: the text expression naming the graph of the kind
// whose key the text expression key gives on the partition whose name partition gives, built from
// MeaningGraphName itself so the two cannot name different graphs.
func meaningGraphNameSQL(partition, key string) string {
	return "'" + MeaningGraphName("' || "+partition+" || '", "' || "+key+" || '") + "'"
}

// meaningGraphOf is true of graph, a pg_class row, where it is the graph of the kind whose key the
// text expression key gives on partition, the pg_class row of a meaning_vectors partition.
func meaningGraphOf(partition, graph, key string) string {
	return graph + ".relnamespace = " + partition + ".relnamespace and " + graph + ".relname = " + meaningGraphNameSQL(partition+".relname", key)
}

// meaningVectorGraphIndexSQL joins the pg_index row i of the graph x of the partition c, which
// searchIndexReadable reads; the pass's read and the search's reach read join it.
const meaningVectorGraphIndexSQL = `join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid`

// meaningVectorIndexesSQL lists each graph of the kinds at $2, in their order, of each named
// partition of a project that exists, that is valid, ready and live, with its files, its size in
// blocks and whether a pass recorded it, smallest first. $1 null lists every project; a list names
// the projects to read.
var meaningVectorIndexesSQL = `select p.key, k.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(x.oid) / 8192, ` + meaningVectorResidentSQL + `
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  cross join unnest($2::text[]) with ordinality as k(key, place)
  join pg_class x on ` + meaningGraphOf("c", "x", "k.key") + `
  ` + meaningVectorGraphIndexSQL + `
 where h.inhparent = 'public.meaning_vectors'::regclass
   and ` + searchIndexReadable + `
   and ($1::text[] is null or p.key = any($1::text[]))
 order by 9, 1, k.place`

// ReadMeaningVectorIndexes answers, on q, every graph of MeaningGraphKinds of the named partitions
// of projects (every project's where projects is nil) that is valid, ready and live, smallest
// first, with all the prewarm pass needs of it: its files and size, and whether it is resident.
func ReadMeaningVectorIndexes(ctx context.Context, q Queryer, projects []string) ([]MeaningVectorIndex, error) {
	keys := make([]string, len(MeaningGraphKinds))
	for i, kind := range MeaningGraphKinds {
		keys[i] = kind.Key
	}
	rows, err := q.Query(ctx, meaningVectorIndexesSQL, projects, keys)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningVectorIndex, error) {
		var index MeaningVectorIndex
		var partition, partitionFile, graph, graphFile int64
		err := row.Scan(&index.Project, &index.Kind, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Blocks, &index.Resident)
		index.Graph = MeaningVectorGraph{PartitionOID: uint32(partition), PartitionFilenode: uint32(partitionFile), OID: uint32(graph), Filenode: uint32(graphFile)}
		return index, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	return indexes, nil
}

// MeaningVectorExactWindows is the most copies of one kind in one project's partition that a
// meaning arm reads exactly rather than through the partition's graph: every copy of the kind,
// ordered by its full vector's distance, its owner's tests read in that order until the arm's
// candidates are found (api's exact read). Below it a project needs no resident graph, and its
// answer is the exact one; above it the arm walks the graph where a search may walk it, and skips
// the project, marked degraded, where it may not.
//
// Measured on 2026-12-19 on INFRA's comment copies of the production-shaped seeded corpus of
// 2026-12-09, 20 queries each, sorting the first N copies by their full halfvec(1536) distance:
// 10,000 took 42.9 ms at the median and 55.6 ms at the p95, and 20,000 took 193.9 and 224.2 ms, as
// much as a whole search statement of a walked project. The box's load average was about 1,100 on
// 288 CPUs, so a quiet server reads faster (the store README's "Exact reads of small projects").
const MeaningVectorExactWindows = 10000

// MeaningVectorRebuildCopies is the count of removed copies of one partition, summed over the
// removals a finished rebuild has not covered (meaning_vectors_hidden_since_rebuild), at which the
// removing transaction asks the index upkeep (INFRA-8789) to rebuild that partition's graph
// (meaning_vectors_count_removal, called by meaning_vectors_delete_copies and
// meaning_vectors_embedding_delete_stmt, migration 20261222230001). It is the count at which a walk
// near the removed copies' content was measured to collapse, not a safety margin: on the
// production-shaped seeded corpus's INFRA windows (149,457, graph m 48, ef_construction 400, the
// arm's walk), 100 and 110 dead copies of one owner nearer the queries than every readable window
// left recall@100 at 1.000 and 0.994, and 150 left the walk one document row and no comment; two
// hides of 50 left it whole and four hides of 50 trapped it as one of 200 did (2026-12-19, store
// README "Dead graph entries and recall"). So the count is a sum over removals, not one removal's.
const MeaningVectorRebuildCopies = 100

// MeaningVectorRemovalMinimumCopies is the fewest copies one removal - one owner's copies that one
// transaction removed from one partition - must hold to count toward MeaningVectorRebuildCopies
// (meaning_vectors_hidden_since_rebuild). It filters the scattered churn of one- and two-window
// posts, which leaves dead entries spread over the graph rather than packed near one topic, while
// the sum still catches several medium removals near one topic. Production's read (INFRA's
// controller, 2026-12-19): comment deletes 58 and message deletes 23 a week (events of the seven days
// to 2026-12-19T02:19Z), and 17 artifact rows deleted in the 52 days since 2026-10-28
// (pg_stat_user_tables); with the owner sizes of the same read, about 2.9 owner removals a week
// across every project hold 10 copies or more, against 83 at 1, and a median document (12 windows)
// still counts.
const MeaningVectorRemovalMinimumCopies = 10

// MeaningVectorShrinkObservedCopies is the net windows a statement must remove from an owner that
// is still of its partition for the statement-level delete to write one meaning_vectors_shrink_seen
// row (migration 20261222230010): an observation, not a count. A surviving owner's large shrink
// leaves its old entries dead with no live near-duplicate beside them, the shape that traps a walk
// (store README "Dead graph entries and recall"), but how often it happens could not be read from
// production within its read bound on 2026-12-19, so the write path records it instead. Which
// design follows depends on what the table records in production (INFRA-8556's dated plan names
// when it is read):
//   - rare: wire meaning_vectors_net_removed into meaning_vectors_count_removal, so a surviving
//     owner's shrink feeds the rebuild want too, with a per-partition cooldown;
//   - frequent: a rebuild-rate design instead of a count.
//
// The read: rows a day by partition, and the size distribution (removed 10-49, 50-99, 100+).
const MeaningVectorShrinkObservedCopies = 10

// MeaningVectorShrinkRetentionDays is how long a meaning_vectors_shrink_seen row is kept: the
// maintenance pass deletes rows older than this (SweepMeaningVectorShrinkSeen).
const MeaningVectorShrinkRetentionDays = 30

// MeaningVectorReach is how a search's meaning arm of one kind reaches one project's copies.
type MeaningVectorReach int

const (
	// MeaningVectorSkipped: the project holds more copies of the kind than MeaningVectorExactWindows
	// and no graph of it a search may walk, so the arm leaves it out and the search is degraded.
	MeaningVectorSkipped MeaningVectorReach = iota
	// MeaningVectorExact: the project holds at most MeaningVectorExactWindows copies of the kind,
	// and the arm reads every one of them by its full vector's distance.
	MeaningVectorExact
	// MeaningVectorWalked: the project holds more copies of the kind than MeaningVectorExactWindows
	// and its graph is one a search may walk: valid, ready and live, and read into shared buffers
	// by its current files in the epoch of the server's current start.
	MeaningVectorWalked
)

// meaningVectorReachSQL answers, for each project at $1 (every project where $1 is null) and each
// kind at $2, how many copies of the kind the project's partition holds, capped at one past the
// bound at $3, and whether its graph is one a search may walk. The count is the partition's
// statistics where it has them (pg_class.reltuples times the kind's share in pg_stats), which reads
// no row; for a partition never analyzed, and for a project whose copies sit in the default
// partition, it counts the copies through the primary key's (project_key, kind) prefix, at most the
// bound and one more. Hidden rows are in no partition, so neither count holds one.
//
// The count also names the projects at $1 as constants (project_key = any($1)), so a search's
// custom plan (searchMeaningScan's plan_cache_mode) prunes meaning_vectors to their partitions as
// it plans and locks no other: a lock on another project's partition, or on the default one, would
// make a rebuild of a graph the search does not walk wait for it
// (api.TestARebuildInPlaceWaitsForASearchThatReadItsGraph).
var meaningVectorReachSQL = `select p.key, k.kind,
       coalesce(
         (select least(round(c.reltuples * f.frequency), $3::bigint + 1)::bigint
            from pg_stats s
            cross join lateral (select coalesce((select m.frequency
                                                   from unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(value, frequency)
                                                  where m.value = k.kind), 0) as frequency) f
           where c.oid is not null and c.reltuples >= 0
             and s.schemaname = 'public' and s.tablename = c.relname and s.attname = 'kind'),
         (select count(*) from (select from public.meaning_vectors v
                                 where (v.project_key = any($1::text[]) or $1::text[] is null)
                                   and v.project_key = p.key and v.kind = k.kind limit $3::bigint + 1) n)) as copies,
       coalesce((select ` + searchIndexReadable + ` and ` + meaningVectorResidentSQL + `
                   from pg_class x ` + meaningVectorGraphIndexSQL + `
                  where ` + MeaningVectorGraphOf("c", "x") + `), false) as walkable
  from unnest(coalesce($1::text[], array(select p.key from public.projects p))) as p(key)
  cross join unnest($2::text[]) as k(kind)
  left join lateral (select c.oid, c.relname, c.relnamespace, c.reltuples
                       from pg_inherits h
                       join pg_class c on c.oid = h.inhrelid
                       join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
                      where h.inhparent = 'public.meaning_vectors'::regclass
                        and c.relname = public.meaning_vectors_partition_name(p.key)) c on true`

// ReadMeaningVectorReach answers, read on q, how a meaning arm of each of kinds reaches each of
// projects (meaningVectorReachSQL): exactly where the project's partition holds at most exact
// copies of the kind, through its graph where it holds more and the graph is one a search may walk,
// and not at all otherwise. A search reads it in its own transaction (meaningVectorReachIn in
// api), so the graphs it walks are the ones its snapshot's catalog names; ExplainSearch reads it in
// the explain's. The answer holds every project and kind asked for.
func ReadMeaningVectorReach(ctx context.Context, q Queryer, projects, kinds []string, exact int64) (map[string]map[string]MeaningVectorReach, error) {
	rows, err := q.Query(ctx, meaningVectorReachSQL, projects, kinds, exact)
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	reach := map[string]map[string]MeaningVectorReach{}
	var project, kind string
	var copies int64
	var walkable bool
	_, err = pgx.ForEachRow(rows, []any{&project, &kind, &copies, &walkable}, func() error {
		if reach[kind] == nil {
			reach[kind] = map[string]MeaningVectorReach{}
		}
		switch {
		case copies <= exact:
			reach[kind][project] = MeaningVectorExact
		case walkable:
			reach[kind][project] = MeaningVectorWalked
		default:
			reach[kind][project] = MeaningVectorSkipped
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	return reach, nil
}

// meaningReachSQL answers, for each project at $1 (every project where $1 is null) and each graph
// kind of the keys at $2, the meaning_vectors kinds at $3 and the bounds at $4, how many copies of
// the kind the project's partition holds, whether the kind's graph of the partition is valid, ready
// and live, and whether a pass recorded it (meaningVectorResidentSQL). The count is the partition's
// statistics where it has them (pg_class.reltuples times the kind's share in pg_stats), which reads
// no row and is not capped, so a caller can cost an exact read of a large slice; for a partition
// never analyzed, and for a project whose copies sit in the default partition, it counts the copies
// through the primary key's (project_key, kind) prefix, at most the bound and one more, which is
// enough to tell an exact slice from one past it. Hidden rows are in no partition, so neither count
// holds one.
//
// The count names the projects at $1 as constants (project_key = any($1)), so a search's custom
// plan prunes meaning_vectors to their partitions as it plans and locks no other: a lock on another
// project's partition, or on the default one, would make a rebuild of a graph the search does not
// walk wait for it.
var meaningReachSQL = `select p.key, k.key,
       coalesce(
         (select round(c.reltuples * f.frequency)::bigint
            from pg_stats s
            cross join lateral (select coalesce((select m.frequency
                                                   from unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(value, frequency)
                                                  where m.value = k.kind), 0) as frequency) f
           where c.oid is not null and c.reltuples >= 0
             and s.schemaname = 'public' and s.tablename = c.relname and s.attname = 'kind'),
         (select count(*) from (select from public.meaning_vectors v
                                 where (v.project_key = any($1::text[]) or $1::text[] is null)
                                   and v.project_key = p.key and v.kind = k.kind limit greatest(k.bound + 1, 0)) n)) as copies,
       coalesce(g.built, false), coalesce(g.warm, false)
  from unnest(coalesce($1::text[], array(select p.key from public.projects p))) as p(key)
  cross join unnest($2::text[], $3::text[], $4::bigint[]) as k(key, kind, bound)
  left join lateral (select c.oid, c.relname, c.relnamespace, c.reltuples
                       from pg_inherits h
                       join pg_class c on c.oid = h.inhrelid
                       join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
                      where h.inhparent = 'public.meaning_vectors'::regclass
                        and c.relname = public.meaning_vectors_partition_name(p.key)) c on true
  left join lateral (select true as built, ` + meaningVectorResidentSQL + ` as warm
                       from pg_class x ` + meaningVectorGraphIndexSQL + `
                      where ` + meaningGraphOf("c", "x", "k.key") + `
                        and ` + searchIndexReadable + `) g on true`

// ReadMeaningReach answers, read on q, how a meaning arm of each of kinds reaches each of projects
// (every project where projects is nil), by kind key and project, with each slice's copies
// (meaningReachSQL): exactly where the slice is small enough for its kind (meaningSliceExact),
// walked where it is larger and its graph is recorded warm, cold where its graph is built and not
// recorded, and missing where it has none. Each kind's ExactBound is its bound, so a caller that
// lowers one passes a copy. A search reads it in its own transaction, so the graphs it walks are
// the ones its snapshot's catalog names. The answer holds every project and kind asked for.
func ReadMeaningReach(ctx context.Context, q Queryer, projects []string, kinds []MeaningGraphKind) (map[string]map[string]MeaningReach, error) {
	keys, vectorKinds, bounds := make([]string, len(kinds)), make([]string, len(kinds)), make([]int64, len(kinds))
	byKey := make(map[string]MeaningGraphKind, len(kinds))
	reach := make(map[string]map[string]MeaningReach, len(kinds))
	for i, kind := range kinds {
		keys[i], vectorKinds[i], bounds[i] = kind.Key, kind.VectorKind, int64(kind.ExactBound)
		byKey[kind.Key] = kind
		reach[kind.Key] = map[string]MeaningReach{}
	}
	rows, err := q.Query(ctx, meaningReachSQL, projects, keys, vectorKinds, bounds)
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	var project, key string
	var copies int64
	var built, warm bool
	_, err = pgx.ForEachRow(rows, []any{&project, &key, &copies, &built, &warm}, func() error {
		state := MeaningReachMissing
		switch {
		case meaningSliceExact(byKey[key], copies):
			state = MeaningReachExact
		case warm:
			state = MeaningReachWalked
		case built:
			state = MeaningReachCold
		}
		reach[key][project] = MeaningReach{State: state, Copies: copies}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	return reach, nil
}

// meaningSliceExact is whether a slice of copies of kind is read exactly. A prefix kind's bound is
// its crossover, below which an exact read is the faster; a bit kind's is the most copies an exact
// read stays within its budget at.
func meaningSliceExact(kind MeaningGraphKind, copies int64) bool {
	if kind.Predicate != "" {
		return copies < int64(kind.ExactBound)
	}
	return copies <= int64(kind.ExactBound)
}

// MeaningVectorResidencyEpoch answers the residency epoch of the server's current start, making
// it where none is recorded or the one recorded is of an earlier start (a clean restart keeps the
// unlogged tables' rows). A pass records each graph it reads under the epoch it read at its start
// (RecordMeaningVectorResidency), and a crash during the pass truncates the epoch, so no graph read
// before the crash counts after it.
func (s *Store) MeaningVectorResidencyEpoch(ctx context.Context) (string, error) {
	var epoch string
	err := s.Pool.QueryRow(ctx, `with made as (
		  insert into public.meaning_vectors_residency_epochs (singleton, epoch, server_started)
		  values (true, gen_random_uuid(), pg_postmaster_start_time())
		  on conflict (singleton) do update set epoch = excluded.epoch, server_started = excluded.server_started
		   where meaning_vectors_residency_epochs.server_started is distinct from excluded.server_started
		  returning epoch
		)
		select coalesce((select epoch from made),
		                (select epoch from public.meaning_vectors_residency_epochs where server_started = pg_postmaster_start_time()))::text`).Scan(&epoch)
	if err != nil {
		return "", fmt.Errorf("read the meaning vector residency epoch: %w", err)
	}
	return epoch, nil
}

// RecordMeaningVectorResidency records index's graph as read into shared buffers under epoch, by
// the files the pass read, and answers whether it recorded it. It records nothing where epoch is no
// longer the server's (a crash since the pass began truncated it, or the server restarted), or
// where the partition's or the graph's file is no longer the one index names (a rebuild since the
// pass read it): the pages the pass read are then not the ones a walk reads. In the same statement
// it removes each row of the partition whose graph is no longer one of its valid, ready and live
// indexes, as REINDEX INDEX CONCURRENTLY leaves the graph it replaced, so no row names a graph
// that is gone.
func (s *Store) RecordMeaningVectorResidency(ctx context.Context, index MeaningVectorIndex, epoch string) (bool, error) {
	graph := index.Graph
	tag, err := s.Pool.Exec(ctx, `with gone as (
		  delete from public.meaning_vectors_residency r
		   where r.partition_oid = $1::oid and r.graph_oid <> $3::oid
		     and not exists (select from pg_index i
		                      where i.indexrelid = r.graph_oid and i.indrelid = r.partition_oid
		                        and i.indisvalid and i.indisready and i.indislive))
		insert into public.meaning_vectors_residency
		  (graph_oid, graph_filenode, partition_oid, partition_filenode, epoch, read_at)
		select $3::oid, $4::oid, $1::oid, $2::oid, $5::uuid, now()
		 where exists (select from public.meaning_vectors_residency_epochs e
		                where e.epoch = $5::uuid and e.server_started = pg_postmaster_start_time())
		   and pg_relation_filenode($1::oid::regclass) = $2::oid and pg_relation_filenode($3::oid::regclass) = $4::oid
		on conflict (graph_oid) do update set graph_filenode = excluded.graph_filenode, partition_oid = excluded.partition_oid,
		   partition_filenode = excluded.partition_filenode, epoch = excluded.epoch, read_at = excluded.read_at`,
		int64(graph.PartitionOID), int64(graph.PartitionFilenode), int64(graph.OID), int64(graph.Filenode), epoch)
	if err != nil {
		return false, fmt.Errorf("record meaning vector graph %s as read: %w", index.Index, err)
	}
	return tag.RowsAffected() == 1, nil
}

// SetMeaningVectorPassApplicationName names the transaction tx as one of the prewarm pass's own
// (MeaningVectorPassApplicationName, in the maintenance identity registry), until it ends.
func SetMeaningVectorPassApplicationName(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, MeaningVectorPassApplicationName)
	return err
}

// ErrMeaningVectorPrewarmUnavailable is a database where pg_prewarm is not installed and this
// login may not install it, so no meaning vector graph can be prewarmed.
var ErrMeaningVectorPrewarmUnavailable = errors.New("pg_prewarm is not installed and this login may not create it")

// EnsureMeaningVectorPrewarm makes pg_prewarm where it is missing. It ships with PostgreSQL but is
// not a trusted extension: Cloud SQL's dispatch login (a member of cloudsqlsuperuser) and a
// superuser may create it; elsewhere it answers ErrMeaningVectorPrewarmUnavailable.
func (s *Store) EnsureMeaningVectorPrewarm(ctx context.Context) error {
	var installed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_prewarm')`).Scan(&installed); err != nil {
		return fmt.Errorf("read whether pg_prewarm is installed: %w", err)
	}
	if installed {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `create extension if not exists pg_prewarm`); err != nil {
		return fmt.Errorf("%w: %w", ErrMeaningVectorPrewarmUnavailable, err)
	}
	return nil
}

// MeaningPrewarmRelation is one relation a prewarm reads in block ranges: its OID, its current
// file node, the blocks of its main fork, and its name.
type MeaningPrewarmRelation struct {
	OID, Filenode uint32
	Blocks        int64
	Name          string
}

// MeaningPrewarmPartition is one partition's relations a prewarm reads beside its graphs.
type MeaningPrewarmPartition struct {
	OID       uint32
	Relations []MeaningPrewarmRelation
}

// MeaningVectorPrewarmSet is what a prewarm reads beside the graphs (ReadMeaningVectorPrewarmSet):
// the owner tables' keys every walk probes, and each partition's own relations, smallest partition
// first.
type MeaningVectorPrewarmSet struct {
	OwnerKeys  []MeaningPrewarmRelation
	Partitions []MeaningPrewarmPartition
}

// meaningPrewarmOwnerTables are the tables whose primary key a walk probes for each row it visits:
// the window's source row, its owner and the owner's issue, project and document, the document's
// deletion mark, the owner's node and each covered block's, and the owner item's search row. The
// artifacts' text key, which the page's reads probe, is read beside them.
var meaningPrewarmOwnerTables = []string{
	"public.embeddings", "public.artifacts", "public.issues", "public.projects", "public.document_search",
	"public.artifact_deletions", "public.comments", "public.messages", "public.asks", "public.graph_nodes", "public.search_items",
}

// ReadMeaningVectorPrewarmSet answers, read on q, what a prewarm reads beside the graphs of the
// partitions whose OIDs it names: the owner tables' primary keys and the artifacts' text key, and
// each partition's heap and btrees, its primary key among them, with, where rerank, its TOAST
// relation and that relation's index, which the rerank and the exact reads detoast.
func ReadMeaningVectorPrewarmSet(ctx context.Context, q Queryer, partitions []uint32, rerank bool) (MeaningVectorPrewarmSet, error) {
	var set MeaningVectorPrewarmSet
	scan := func(rows pgx.Rows, each func(partition int64, relation MeaningPrewarmRelation)) error {
		var partition, oid, filenode, blocks int64
		var name string
		_, err := pgx.ForEachRow(rows, []any{&partition, &oid, &filenode, &blocks, &name}, func() error {
			each(partition, MeaningPrewarmRelation{OID: uint32(oid), Filenode: uint32(filenode), Blocks: blocks, Name: name})
			return nil
		})
		return err
	}
	rows, err := q.Query(ctx, `select 0::bigint, i.indexrelid::bigint, pg_relation_filenode(i.indexrelid)::bigint,
		       pg_relation_size(i.indexrelid) / 8192, i.indexrelid::regclass::text
		  from pg_index i
		 where (i.indisprimary and i.indrelid = any(array(select to_regclass(t) from unnest($1::text[]) t)))
		    or i.indexrelid = to_regclass('public.artifacts_id_text')
		 order by 5`, meaningPrewarmOwnerTables)
	if err == nil {
		err = scan(rows, func(_ int64, relation MeaningPrewarmRelation) { set.OwnerKeys = append(set.OwnerKeys, relation) })
	}
	if err != nil {
		return MeaningVectorPrewarmSet{}, fmt.Errorf("read the meaning vector prewarm's owner keys: %w", err)
	}
	oids := make([]int64, len(partitions))
	for i, partition := range partitions {
		oids[i] = int64(partition)
	}
	rows, err = q.Query(ctx, `select c.oid::bigint, r.oid::bigint, pg_relation_filenode(r.oid)::bigint,
		       pg_relation_size(r.oid) / 8192, r.oid::regclass::text
		  from pg_class c
		  cross join lateral (
		    select c.oid, 1, c.relname::text
		    union all
		    select i.indexrelid, 2, x.relname::text
		      from pg_index i
		      join pg_class x on x.oid = i.indexrelid
		      join pg_am am on am.oid = x.relam and am.amname = 'btree'
		     where i.indrelid = c.oid
		    union all
		    select c.reltoastrelid, 3, '' where $2 and c.reltoastrelid <> 0
		    union all
		    select t.indexrelid, 4, '' from pg_index t where $2 and c.reltoastrelid <> 0 and t.indrelid = c.reltoastrelid
		  ) r(oid, step, name)
		 where c.oid::bigint = any($1::bigint[])
		 order by sum(pg_relation_size(r.oid)) over (partition by c.oid), 1, r.step, r.name`, oids, rerank)
	if err == nil {
		err = scan(rows, func(partition int64, relation MeaningPrewarmRelation) {
			if n := len(set.Partitions); n == 0 || set.Partitions[n-1].OID != uint32(partition) {
				set.Partitions = append(set.Partitions, MeaningPrewarmPartition{OID: uint32(partition)})
			}
			last := &set.Partitions[len(set.Partitions)-1]
			last.Relations = append(last.Relations, relation)
		})
	}
	if err != nil {
		return MeaningVectorPrewarmSet{}, fmt.Errorf("read the meaning vector prewarm's partition relations: %w", err)
	}
	return set, nil
}

// PrewarmMeaningVectorBlocks reads blocks first to last of relation's main fork into shared buffers
// with pg_prewarm's buffer mode, under the prewarm's application name
// (MeaningVectorPassApplicationName), and answers the blocks it read. A relation that has since
// shrunk is read to its end, and one that is gone reads nothing.
func PrewarmMeaningVectorBlocks(ctx context.Context, q Queryer, relation uint32, first, last int64) (int64, error) {
	var blocks int64
	err := q.QueryRow(ctx, `with named as materialized (select set_config('application_name', $4, true))
		select coalesce((select pg_prewarm($1::oid::regclass, 'buffer', 'main', $2,
		                                   least($3, pg_relation_size($1::oid::regclass) / 8192 - 1))
		                  where $2 < pg_relation_size($1::oid::regclass) / 8192), 0)::bigint
		  from named`, int64(relation), first, last, MeaningVectorPassApplicationName).Scan(&blocks)
	if err != nil {
		return 0, fmt.Errorf("prewarm blocks %d to %d of relation %d: %w", first, last, relation, err)
	}
	return blocks, nil
}

// ReadMeaningVectorPrewarmReads answers what the backend of q, one connection, has read from
// storage since it began: the bytes, and the time spent reading, which is zero unless
// track_io_timing is on. It first asks the backend to flush its own statistics, which it does once
// that statement ends, since a backend otherwise flushes them at most once a second and may hold
// them for seconds; so the reading counts every statement q ran before it.
func ReadMeaningVectorPrewarmReads(ctx context.Context, q Queryer) (int64, time.Duration, error) {
	var flushed int
	if err := q.QueryRow(ctx, `select 1 from (select pg_stat_force_next_flush()) f`).Scan(&flushed); err != nil {
		return 0, 0, fmt.Errorf("flush the prewarm session's statistics: %w", err)
	}
	var bytes int64
	var milliseconds float64
	if err := q.QueryRow(ctx, `select coalesce(sum(read_bytes), 0)::bigint, coalesce(sum(read_time), 0)::float8
		  from pg_stat_get_backend_io(pg_backend_pid())`).Scan(&bytes, &milliseconds); err != nil {
		return 0, 0, fmt.Errorf("read the prewarm session's reads: %w", err)
	}
	return bytes, time.Duration(milliseconds * float64(time.Millisecond)), nil
}

// MeaningGraphStatio is one reading of a graph's blocks read from outside shared buffers and found
// in them, and its partition's heap's.
type MeaningGraphStatio struct {
	Graph                                  uint32
	IndexRead, IndexHit, HeapRead, HeapHit int64
}

// ReadMeaningGraphStatio answers, read on q, the statistics of the graphs whose OIDs it names
// (pg_statio_all_indexes) and of their partitions (pg_statio_all_tables). It reads no graph.
func ReadMeaningGraphStatio(ctx context.Context, q Queryer, graphs []uint32) ([]MeaningGraphStatio, error) {
	oids := make([]int64, len(graphs))
	for i, graph := range graphs {
		oids[i] = int64(graph)
	}
	rows, err := q.Query(ctx, `select x.indexrelid::bigint, x.idx_blks_read, x.idx_blks_hit,
		       coalesce(t.heap_blks_read, 0), coalesce(t.heap_blks_hit, 0)
		  from pg_statio_all_indexes x
		  left join pg_statio_all_tables t on t.relid = x.relid
		 where x.indexrelid::bigint = any($1::bigint[])`, oids)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs' statistics: %w", err)
	}
	readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningGraphStatio, error) {
		var reading MeaningGraphStatio
		var graph int64
		err := row.Scan(&graph, &reading.IndexRead, &reading.IndexHit, &reading.HeapRead, &reading.HeapHit)
		reading.Graph = uint32(graph)
		return reading, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs' statistics: %w", err)
	}
	return readings, nil
}
