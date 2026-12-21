package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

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
