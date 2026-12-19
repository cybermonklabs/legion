package store

import (
	"context"
	"errors"
	"fmt"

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

// MeaningVectorIndex is a named meaning_vectors partition whose HNSW index is valid, ready and live:
// the project whose partition it is, the partition's table, the index's name, the files of both,
// and whether a search may walk it (Resident): a prewarm pass has read the partition into shared
// buffers in the server's current epoch (meaning_vectors_residency). Bytes is the partition's heap,
// its TOAST and the HNSW index together, which a prewarm reads.
type MeaningVectorIndex struct {
	Project  string
	Table    string
	Index    string
	Graph    MeaningVectorGraph
	Bytes    int64
	Resident bool
}

// meaningVectorResidentSQL is true of the partition c and its graph x where a prewarm pass recorded
// both, by their current files, in the epoch of the server's current start
// (RecordMeaningVectorResidency). Crash recovery truncates both unlogged tables, and a clean
// restart leaves an epoch whose start no longer matches, so after either no partition is resident.
const meaningVectorResidentSQL = `exists (select from public.meaning_vectors_residency r
         join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch and e.server_started = pg_postmaster_start_time()
        where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
          and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))`

// MeaningVectorGraphOf is true of graph, a pg_class row, where it is the graph of partition, the
// pg_class row of a meaning_vectors partition: the relation of partition's namespace named
// partition's name and MeaningVectorGraphSuffix. The pass's read of the graphs
// (meaningVectorIndexesSQL), the search's read of its reach (meaningVectorReachSQL) and api's gate
// (meaningVectorGraphsSQL) each find a partition's graph through it, so the three never drift apart.
func MeaningVectorGraphOf(partition, graph string) string {
	return graph + ".relnamespace = " + partition + ".relnamespace and " + graph + ".relname = " + partition + ".relname || '" + MeaningVectorGraphSuffix + "'"
}

// meaningVectorGraphIndexSQL joins the pg_index row i of the graph x of the partition c, which
// searchIndexReadable reads; the pass's read and the search's reach read join it.
const meaningVectorGraphIndexSQL = `join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid`

// meaningVectorIndexesSQL lists, smallest first, each named partition of a project that exists
// whose graph (MeaningVectorGraphSuffix) is valid, ready and live, with its files and whether a
// pass recorded it. $1 null lists every project; a list names the projects to read.
var meaningVectorIndexesSQL = `select p.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid),
       ` + meaningVectorResidentSQL + `
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  join pg_class x on ` + MeaningVectorGraphOf("c", "x") + `
  ` + meaningVectorGraphIndexSQL + `
 where h.inhparent = 'public.meaning_vectors'::regclass
   and ` + searchIndexReadable + `
   and ($1::text[] is null or p.key = any($1::text[]))
 order by 8, 1`

// ReadMeaningVectorIndexes answers, on q, every named partition of projects (every project's where
// projects is nil) whose graph is valid, ready and live, smallest first, with all the prewarm pass
// needs of it: its files and size, and whether it is resident. The pass reads it; a search reads
// ReadMeaningVectorReach.
func ReadMeaningVectorIndexes(ctx context.Context, q Queryer, projects []string) ([]MeaningVectorIndex, error) {
	rows, err := q.Query(ctx, meaningVectorIndexesSQL, projects)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningVectorIndex, error) {
		var index MeaningVectorIndex
		var partition, partitionFile, graph, graphFile int64
		err := row.Scan(&index.Project, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Bytes, &index.Resident)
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
// meaning_vectors_embedding_delete_stmt, migration 20261215200438). It is the count at which a walk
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
// row (migration 20261219021500): an observation, not a count. A surviving owner's large shrink
// leaves its old entries dead with no live near-duplicate beside them, the shape that traps a walk
// (store README "Dead graph entries and recall"), but how often it happens could not be read from
// production within its read bound on 2026-12-19, so the write path records it instead. The
// decision it waits on, read from the table through INFRA's controller after #9339 deploys (the
// dated plan line on INFRA-8556):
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

// MeaningVectorResidencyEpoch answers the residency epoch of the server's current start, making
// it where none is recorded or the one recorded is of an earlier start (a clean restart keeps the
// unlogged tables' rows). A pass records each partition it reads under the epoch it read at its
// start (RecordMeaningVectorResidency), and a crash during the pass truncates the epoch, so no
// partition read before the crash counts after it.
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

// RecordMeaningVectorResidency records index's partition as read into shared buffers under epoch,
// by the files the pass read, and answers whether it recorded it. It records nothing where epoch is
// no longer the server's (a crash since the pass began truncated it, or the server restarted), or
// where the partition's or the graph's file is no longer the one index names (a rebuild since the
// pass read it): the pages the pass read are then not the ones a walk reads.
func (s *Store) RecordMeaningVectorResidency(ctx context.Context, index MeaningVectorIndex, epoch string) (bool, error) {
	graph := index.Graph
	tag, err := s.Pool.Exec(ctx, `insert into public.meaning_vectors_residency
		  (partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
		select $1::oid, $2::oid, $3::oid, $4::oid, $5::uuid, now()
		 where exists (select from public.meaning_vectors_residency_epochs e
		                where e.epoch = $5::uuid and e.server_started = pg_postmaster_start_time())
		   and pg_relation_filenode($1::oid::regclass) = $2::oid and pg_relation_filenode($3::oid::regclass) = $4::oid
		on conflict (partition_oid) do update set partition_filenode = excluded.partition_filenode,
		   graph_oid = excluded.graph_oid, graph_filenode = excluded.graph_filenode, epoch = excluded.epoch, read_at = excluded.read_at`,
		int64(graph.PartitionOID), int64(graph.PartitionFilenode), int64(graph.OID), int64(graph.Filenode), epoch)
	if err != nil {
		return false, fmt.Errorf("record meaning vector partition %s as read: %w", index.Table, err)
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
// login may not install it, so no meaning vector partition can be prewarmed.
var ErrMeaningVectorPrewarmUnavailable = errors.New("pg_prewarm is not installed and this login may not create it")

// PrewarmMeaningVectorPartition reads index's partition into shared buffers with pg_prewarm's
// buffer mode: its heap, which the walk reads for each candidate's owner and kind, its TOAST table
// and that table's index, which hold the vector each candidate's walk distance detoasts, and the
// HNSW index itself, last. It answers the blocks read. The OID must still name the index: a graph
// a rebuild replaced since index was read fails the call rather than warming the new one under the
// old one's name.
//
// pg_prewarm ships with PostgreSQL but is not a trusted extension. Where it is missing, the call
// creates it, as Cloud SQL's dispatch login (a member of cloudsqlsuperuser) and a superuser may;
// elsewhere it answers ErrMeaningVectorPrewarmUnavailable.
func (s *Store) PrewarmMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex) (int64, error) {
	var installed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_prewarm')`).Scan(&installed); err != nil {
		return 0, fmt.Errorf("read whether pg_prewarm is installed: %w", err)
	}
	if !installed {
		if _, err := s.Pool.Exec(ctx, `create extension if not exists pg_prewarm`); err != nil {
			return 0, fmt.Errorf("%w: %w", ErrMeaningVectorPrewarmUnavailable, err)
		}
	}
	var blocks int64
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select coalesce(sum(pg_prewarm(r.oid::regclass, 'buffer')), 0)::bigint
		  from pg_index i
		  join pg_class c on c.oid = i.indrelid
		  cross join lateral (values (1, c.oid), (2, c.reltoastrelid),
		         (3, (select t.indexrelid from pg_index t where t.indrelid = c.reltoastrelid and c.reltoastrelid <> 0 limit 1)),
		         (4, i.indexrelid)) r(step, oid)
		 where i.indexrelid = $1::oid and c.relname = $2 and r.oid is not null and r.oid <> 0
		   and `+searchIndexReadable, int64(index.Graph.OID), index.Table).Scan(&blocks)
	})
	if err != nil {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: %w", index.Table, err)
	}
	if blocks == 0 {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: index %s (OID %d) is no longer its valid graph", index.Table, index.Index, index.Graph.OID)
	}
	return blocks, nil
}
