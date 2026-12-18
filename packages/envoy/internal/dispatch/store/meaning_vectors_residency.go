package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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

// MeaningVectorIndex is a named meaning_vectors partition whose HNSW index is valid, ready and live:
// the project whose partition it is, the partition's table, the index's name, the files of both,
// and whether a search may walk it (Resident): a prewarm pass has read the partition into shared
// buffers in the server's current epoch (meaning_vectors_residency), and its graph is not out of
// search (OutOfSearch). Bytes is the partition's heap, its TOAST and the HNSW index together, which
// a prewarm reads.
//
// Dirty is the ids of the project's dirty rows (meaning_vectors_dirty, migration 20261215200438):
// each a write since a build of the partition's graph last passed it that hid an owner, or a
// repair that deleted a copy there, whose copies' entries, live or dead, the graph may still hold.
// HiddenCopies is the sum of the copies they count, and HiddenUncounted whether one of them counts
// none (copies null). OutOfSearch is whether those rows take the graph out of search
// (meaningVectorOutOfSearch). DirtyThrough is the newest xid of those rows. RepairsPending is
// whether a repair that the transaction of one of those rows queued, or one queued before migration
// 20261215200438 with no queued_xid, has not yet swept the owner's copies (swept_at). DirtySince
// and DirtyLatest are when the oldest and the newest of those rows were written, zero where there
// is none: a partition out of search has waited for its rebuild since DirtyLatest, the write that
// took it out, where its older rows may have stood below the cap for days.
type MeaningVectorIndex struct {
	Project         string
	Table           string
	Index           string
	Graph           MeaningVectorGraph
	Bytes           int64
	Resident        bool
	Dirty           []int64
	HiddenCopies    int64
	HiddenUncounted bool
	OutOfSearch     bool
	DirtyThrough    uint64
	RepairsPending  bool
	DirtySince      time.Time
	DirtyLatest     time.Time
}

// MeaningVectorHiddenCopiesCap is how many hidden copies a partition's graph may hold, summed over
// every hidden owner since a build of the graph last passed them, before the graph is out of
// search (meaningVectorOutOfSearch). It is an absolute count, not a share of the partition's
// windows: each hidden copy near a query takes one of pgvector's hnsw.max_scan_tuples (20,000)
// visits before the walk reaches the readable windows, so the loss follows the copies near one
// query, whatever the partition's size.
//
// Measured with #9339's real statement and its access checks (head 4a662df8) on the
// production-shaped seeded corpus's INFRA partition (149,057 windows; graph at m 48,
// ef_construction 400), 20 queries, K copies of one hidden owner each nearer the query than every
// readable window, live or deleted and not vacuumed alike: top-100 recall holds at 1.000 up to
// 16,000 copies, is 0.999 at 17,000, and collapses at 19,000 (0.095 for comments, 0.015 for
// documents) against the 20,000-visit cap. At 2,000 copies the document walk's top 3,000, already
// cut by the visit cap to 0.65 with no copy, falls to about 0.61 in the worst case, and the
// comment walk's does not move; a cap of 1,000 would take partitions out of search for hides that
// cost nothing visible. Record: dispatch://INFRA-8556/artifact/meaning-arm-threshold-t-md.
const MeaningVectorHiddenCopiesCap = 2000

// meaningVectorOutOfSearch is whether index's dirty rows take its partition's graph out of search:
// one of them is uncounted, its copies unknown (a path that could not count them, or migration
// 20261216122529's rows), or their counts sum to MeaningVectorHiddenCopiesCap or more. Below the
// cap, the walk's live-row
// re-check keeps every hidden copy out of every answer, and their entries, live or dead, too few to
// use up the walk's visits before the readable windows, go at the index upkeep's next rebuild of the
// graph.
func meaningVectorOutOfSearch(index MeaningVectorIndex) bool {
	return len(index.Dirty) > 0 && (index.HiddenUncounted || index.HiddenCopies >= MeaningVectorHiddenCopiesCap)
}

// meaningVectorResidentSQL is true of the partition c and its graph x where a prewarm pass recorded
// both, by their current files, in the epoch of the server's current start
// (RecordMeaningVectorResidency). Crash recovery truncates both unlogged tables, and a clean
// restart leaves an epoch whose start no longer matches, so after either no partition is resident.
const meaningVectorResidentSQL = `exists (select from public.meaning_vectors_residency r
         join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch and e.server_started = pg_postmaster_start_time()
        where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
          and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))`

// meaningVectorGraphJoinSQL joins the graph x of the partition c, and x's pg_index row i, as the
// pass's read and the graphless mark both join them; a reader keeps only a graph a search may walk
// by adding searchIndexReadable, so the two never drift apart.
const meaningVectorGraphJoinSQL = `join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '` + MeaningVectorGraphSuffix + `'
  join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid`

// meaningVectorRepairPendingSQL is true where a repair the transaction xids names queued, or one
// queued before migration 20261215200438 with no queued_xid, has not swept the owner's copies yet.
// xids is the SQL for those transactions: the pass's read gives the array of its rows' xids, and
// the graphless mark one row's.
func meaningVectorRepairPendingSQL(xids string) string {
	return `exists (select from public.meaning_vectors_owner_repairs q
          where (q.queued_xid = ` + xids + ` or q.queued_xid is null) and q.swept_at is null)`
}

// meaningVectorIndexesSQL lists, smallest first, each named partition of a project that exists
// whose graph (MeaningVectorGraphSuffix) is valid, ready and live, with its files, whether a pass
// recorded it, its project's dirty rows, the newest of their xids, whether a repair that a dirty
// row's transaction queued is still unswept, when the oldest and the newest dirty rows were
// written, the sum of the rows' copies, and whether one of them is uncounted. A repair queued
// before migration 20261215200438 has no queued_xid, so no transaction names it: every dirty
// partition waits on it until it is swept. $1 null lists every project; a list names the projects
// to read.
var meaningVectorIndexesSQL = `select p.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid),
       ` + meaningVectorResidentSQL + `,
       coalesce(d.ids, '{}'), coalesce(d.through, '0'),
       coalesce(d.ids is not null and ` + meaningVectorRepairPendingSQL("any(d.xids)") + `, false),
       d.since, d.latest, coalesce(d.copies, 0), coalesce(d.uncounted, false)
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  ` + meaningVectorGraphJoinSQL + `
  left join lateral (select array_agg(d.id order by d.id) as ids, array_agg(d.xid) as xids,
                            max(d.xid::text::numeric)::text as through,
                            min(d.marked_at) as since, max(d.marked_at) as latest,
                            sum(d.copies) as copies, bool_or(d.copies is null) as uncounted
                       from public.meaning_vectors_dirty d where d.project_key = p.key) d on true
 where h.inhparent = 'public.meaning_vectors'::regclass
   and ` + searchIndexReadable + `
   and ($1::text[] is null or p.key = any($1::text[]))
 order by 8, 1`

// ReadMeaningVectorIndexes answers the graphs of projects (every project's where projects is nil)
// that a search may walk, on q, smallest partition first, each with whether it is resident. A
// search reads it in its own snapshot, so the hidden copies it walks a partition by are the ones
// its own snapshot's hiding writes counted: a write it sees counts, and a write it does not see hid
// nothing from it.
func ReadMeaningVectorIndexes(ctx context.Context, q Queryer, projects []string) ([]MeaningVectorIndex, error) {
	rows, err := q.Query(ctx, meaningVectorIndexesSQL, projects)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningVectorIndex, error) {
		var index MeaningVectorIndex
		var partition, partitionFile, graph, graphFile int64
		var recorded bool
		var through string
		var since, latest *time.Time
		err := row.Scan(&index.Project, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Bytes,
			&recorded, &index.Dirty, &through, &index.RepairsPending, &since, &latest, &index.HiddenCopies, &index.HiddenUncounted)
		if err != nil {
			return index, err
		}
		if since != nil {
			index.DirtySince, index.DirtyLatest = *since, *latest
		}
		index.Graph = MeaningVectorGraph{PartitionOID: uint32(partition), PartitionFilenode: uint32(partitionFile), OID: uint32(graph), Filenode: uint32(graphFile)}
		index.OutOfSearch = meaningVectorOutOfSearch(index)
		index.Resident = recorded && !index.OutOfSearch
		index.DirtyThrough, err = strconv.ParseUint(through, 10, 64)
		return index, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	return indexes, nil
}

// walkableMeaningVectorProjectsSQL answers, of the projects $1 names, those whose graph a search
// may walk now: the catalog names it valid, ready and live, the database records the partition and
// the graph as read into shared buffers by their current files under the epoch of the server's
// current start, and the project's dirty rows are all counted and count fewer than
// MeaningVectorHiddenCopiesCap copies. $1 null answers every project's, as the pass's read lists
// every project. It is the pass's read (meaningVectorIndexesSQL) narrowed to what the walk itself
// turns on, so a search reads no partition size, no row ids and no repair.
var walkableMeaningVectorProjectsSQL = `select p.key
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  ` + meaningVectorGraphJoinSQL + `
  left join lateral (select sum(d.copies) as copies, bool_or(d.copies is null) as uncounted
                       from public.meaning_vectors_dirty d where d.project_key = p.key) d on true
 where h.inhparent = 'public.meaning_vectors'::regclass
   and ($1::text[] is null or p.key = any($1::text[]))
   and ` + searchIndexReadable + `
   and ` + meaningVectorResidentSQL + `
   and not coalesce(d.uncounted, false)
   and coalesce(d.copies, 0) < ` + strconv.Itoa(MeaningVectorHiddenCopiesCap) + `
 order by p.key`

// ReadWalkableMeaningVectorProjects answers, of projects, those whose graphs a search may walk,
// read on q in the search's own snapshot (walkableMeaningVectorProjectsSQL): the hidden copies it
// walks a partition by are the ones its own snapshot's hiding writes counted.
func ReadWalkableMeaningVectorProjects(ctx context.Context, q Queryer, projects []string) ([]string, error) {
	rows, err := q.Query(ctx, walkableMeaningVectorProjectsSQL, projects)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs a search may walk: %w", err)
	}
	walkable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs a search may walk: %w", err)
	}
	return walkable, nil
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
// pass read it): the pages the pass read are then not the ones a walk reads. Dirty rows that reach
// the cap keep the partition out of search while they stand (CleanMeaningVectorPartition).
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

// MeaningVectorCleanOutcome is what CleanMeaningVectorPartition found. Its zero value is no
// outcome, so a clean that failed never reads as one that cleaned.
type MeaningVectorCleanOutcome int

const (
	meaningVectorCleanNone MeaningVectorCleanOutcome = iota
	// MeaningVectorCleaned: the partition's horizon (meaningVectorCleanHorizon, the newer of the
	// index upkeep's rebuilds and the store's first build) is at or past the mark of every dirty
	// row the read found: a build of each of its graphs began after every transaction below the
	// mark had ended, so no graph of it holds an entry of a copy those rows cover. The clean
	// deleted them, and deleted the partition's remaining wants.
	MeaningVectorCleaned
	// MeaningVectorCleanBelowCap: the partition's dirty rows were below the cap
	// (MeaningVectorIndex.OutOfSearch false), so its graph stays walked; the clean marked them,
	// deleted those a build has passed, and asked for no rebuild: the rest wait for the upkeep's
	// own next rebuild of the graph.
	MeaningVectorCleanBelowCap
	// MeaningVectorCleanCovered: the partition was out of search, and a build has passed some of
	// its dirty rows, which the clean deleted, though not the newest mark: the copies the read
	// counted are no longer the partition's, so the clean asked for no rebuild, and the next read
	// counts the copies the rest hide.
	MeaningVectorCleanCovered
	// MeaningVectorCleanHeld: the partition is out of search, and a transaction older than the mark
	// still runs, so a rebuild begun now could still hold a copy the dirty rows cover; the clean
	// asked for none.
	MeaningVectorCleanHeld
	// MeaningVectorCleanWanted: the partition is out of search, and the clean asked the index upkeep
	// to rebuild its graphs before its other work (WantIndexUpkeep), or a want at or past the mark
	// already stood, so it asked for none and waits for that one.
	MeaningVectorCleanWanted
	// MeaningVectorCleanNoUpkeep: the partition is out of search, and no index upkeep owns it, so
	// nothing rebuilds its graph or records a horizon for it; it stays out of search.
	MeaningVectorCleanNoUpkeep
)

// String names the outcome, so a log line or a failure reads it as a word.
func (o MeaningVectorCleanOutcome) String() string {
	switch o {
	case MeaningVectorCleaned:
		return "cleaned"
	case MeaningVectorCleanBelowCap:
		return "below the cap"
	case MeaningVectorCleanCovered:
		return "covered in part"
	case MeaningVectorCleanHeld:
		return "held"
	case MeaningVectorCleanWanted:
		return "wanted"
	case MeaningVectorCleanNoUpkeep:
		return "no upkeep"
	default:
		return "no outcome"
	}
}

// MeaningVectorClean is CleanMeaningVectorPartition's answer: its outcome, the newest mark of the
// dirty rows the read found, the partition's horizon (meaningVectorCleanHorizon, 0 where none is
// known), the dirty rows the clean deleted, the oldest transaction still running when the clean
// read it (0 where it did not read it), and, where it ends wanted, when the oldest want of the
// partition that still stands was recorded, which is how long the rebuild has been waited for.
type MeaningVectorClean struct {
	Outcome     MeaningVectorCleanOutcome
	Mark        uint64
	Horizon     uint64
	Forgotten   int64
	Xmin        uint64
	WantedSince time.Time
}

// CleanMeaningVectorPartition settles index's dirty rows against the builds of the partition's
// graph, the store's first and the index upkeep's rebuilds: it deletes each row a build has passed,
// and, where the rows took the graph out of search (MeaningVectorIndex.OutOfSearch), asks the upkeep
// for the rebuild that passes the rest. Call it once no repair those rows' transactions queued is
// unswept (RepairsPending): a swept repair has deleted the hidden owner's copies, and the rows then
// wait only for their dead graph entries to go.
//
// The mark: the first clean that reads a dirty row sets the row's clean_after to the xmax of its
// own snapshot, which is past every transaction that committed before it, the hiding write and the
// repair's delete among them, whatever order their xids were taken in. A row keeps its mark, so a
// later pass, another process or a restart compares with the same one. The partition's mark is
// its rows' newest.
//
// The horizon is the newer of the index upkeep's (IndexUpkeepCleanHorizon), the oldest of the
// snapshot xmins its last rebuild of each graph of the partition began at, and the store's first
// build of the graph (meaning_vectors_graph_builds, createMeaningVectorIndex), the snapshot xmin its
// build connection read just before the build, each only while it names the graph as it stands: a
// copy deleted by a transaction below it is in no graph. So a row whose mark the horizon reaches
// covers nothing a graph holds, and the clean deletes it, by the id its read named: a row a writer
// committed since stays, whatever its id. The partition is clean once the horizon reaches its mark.
// A VACUUM gives no horizon: one that does not freeze leaves a page it cannot lock for cleanup
// unpruned, and that page's dead copies keep their graph entries.
//
// Below the cap, the graph stays walked, and its rows wait for the upkeep's own next rebuild: the
// clean asks for none. Out of search, where the horizon does not reach the mark, the clean asks for
// a rebuild only once the oldest transaction still running is at or past the mark: the upkeep serves
// the want only with a rebuild whose horizon is above the want's own transaction, so at or past the
// mark, which cleans the partition; a rebuild asked for while an older transaction runs could not,
// and would cost a rebuild for nothing.
//
// It asks once for each mark, and no more: where the partition already has a want at or past the
// mark (meaningVectorStandingWant), the rebuild that serves that want cleans the partition, so this
// clean adds none. A want is one row for each asking transaction, and the upkeep deletes only those
// below the horizon it recorded, so a want made while that rebuild ran would outlive it and cost a
// second rebuild of the same graph. For the same reason a clean that ends cleaned deletes the
// partition's remaining wants: the pass is the only caller that wants these partitions, and it asks
// again at its next call where rows still stand. That also covers the upkeep's own routine rebuild
// cleaning the partition before a want of ours was served.
func (s *Store) CleanMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex) (MeaningVectorClean, error) {
	table := "public." + index.Table
	mark, err := s.markMeaningVectorDirtyRows(ctx, index)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	// The floor: another process's pass can delete every row this read named between that read and
	// this mark, and markMeaningVectorDirtyRows then answers 0. The rows it deleted covered
	// transactions at or below DirtyThrough, so one past that xid is a mark no horizon reaches
	// before those transactions have ended, where 0 would read as reached by every horizon.
	clean := MeaningVectorClean{Mark: max(mark, index.DirtyThrough+1)}
	horizon, known, err := s.meaningVectorCleanHorizon(ctx, index)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	if known {
		clean.Horizon = horizon
		if clean.Forgotten, err = s.forgetPassedMeaningVectorDirtyRows(ctx, index, horizon); err != nil {
			return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
		}
		if horizon >= clean.Mark {
			if _, err := s.forgetMeaningVectorWants(ctx, table); err != nil {
				return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
			}
			clean.Outcome = MeaningVectorCleaned
			return clean, nil
		}
	}
	if !index.OutOfSearch {
		clean.Outcome = MeaningVectorCleanBelowCap
		return clean, nil
	}
	if clean.Forgotten > 0 {
		clean.Outcome = MeaningVectorCleanCovered
		return clean, nil
	}
	var xmin string
	if err := s.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xmin); err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: read the oldest running transaction: %w", index.Table, err)
	}
	if clean.Xmin, err = strconv.ParseUint(xmin, 10, 64); err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: read the oldest running transaction %q: %w", index.Table, xmin, err)
	}
	if clean.Xmin < clean.Mark {
		clean.Outcome = MeaningVectorCleanHeld
		return clean, nil
	}
	standing, since, err := s.meaningVectorStandingWant(ctx, table, clean.Mark)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	if standing {
		clean.Outcome, clean.WantedSince = MeaningVectorCleanWanted, since
		return clean, nil
	}
	var owned bool
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		owned, err = WantIndexUpkeep(ctx, tx, table)
		return err
	})
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: want a rebuild of its graphs: %w", index.Table, err)
	}
	if !owned {
		clean.Outcome = MeaningVectorCleanNoUpkeep
		return clean, nil
	}
	if _, clean.WantedSince, err = s.meaningVectorStandingWant(ctx, table, clean.Mark); err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	clean.Outcome = MeaningVectorCleanWanted
	return clean, nil
}

// meaningVectorStandingWant answers whether table has a want of a rebuild at or past mark, which
// the upkeep serves with a rebuild whose horizon is above it, and when the oldest want of the table
// that still stands was recorded.
func (s *Store) meaningVectorStandingWant(ctx context.Context, table string, mark uint64) (bool, time.Time, error) {
	var standing bool
	var since *time.Time
	if err := s.Pool.QueryRow(ctx, `select coalesce(bool_or(w.wanted_xid >= $2::text::xid8), false), min(w.wanted_at)
		  from public.index_upkeep_wants w where w.table_name = $1`,
		table, strconv.FormatUint(mark, 10)).Scan(&standing, &since); err != nil {
		return false, time.Time{}, fmt.Errorf("read the wants of %s: %w", table, err)
	}
	if since == nil {
		return standing, time.Time{}, nil
	}
	return standing, *since, nil
}

// forgetMeaningVectorWants deletes the wants of table, which a clean that found the partition clean
// does: a want the upkeep has not served yet would cost a rebuild of a graph that holds no copy any
// dirty row covers. It answers how many it deleted.
func (s *Store) forgetMeaningVectorWants(ctx context.Context, table string) (int64, error) {
	var forgotten int64
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1`, table)
		forgotten = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("forget the wants of %s: %w", table, err)
	}
	return forgotten, nil
}

// meaningVectorCleanHorizon answers the horizon of index's partition and whether one is known: the
// newer of the index upkeep's (IndexUpkeepCleanHorizon) and the one meaning_vectors_graph_builds
// keeps for the store's first build of the graph, the latter only while the graph of index's name
// is still the one that build made, by its OID and its file node.
func (s *Store) meaningVectorCleanHorizon(ctx context.Context, index MeaningVectorIndex) (uint64, bool, error) {
	horizon, known, err := IndexUpkeepCleanHorizon(ctx, s.Pool, "public."+index.Table)
	if err != nil {
		return 0, false, fmt.Errorf("read the index upkeep's horizon: %w", err)
	}
	var built string
	err = s.Pool.QueryRow(ctx, `select b.horizon::text from public.meaning_vectors_graph_builds b
		  join pg_class x on x.oid = b.graph_oid
		 where b.partition_oid = $1::oid and x.relname = $2 and pg_relation_filenode(x.oid) = b.graph_filenode`,
		int64(index.Graph.PartitionOID), index.Index).Scan(&built)
	if errors.Is(err, pgx.ErrNoRows) {
		return horizon, known, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the horizon of its graph's first build: %w", err)
	}
	first, err := strconv.ParseUint(built, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("read the horizon %q of its graph's first build: %w", built, err)
	}
	return max(horizon, first), true, nil
}

// MarkGraphlessMeaningVectorDirtyRows sets clean_after, to the xmax of its own snapshot, on each
// dirty row that has none of a project whose partition has no valid graph, once no repair the row's
// transaction queued, nor one queued before migration 20261215200438 with no queued_xid, is unswept,
// and answers how many rows it marked. The prewarm pass reads only partitions with a graph
// (ReadMeaningVectorIndexes), so it would mark such a row only after the graph's first build, past
// that build's horizon; marked before the build begins, the row is one the build covers
// (meaningVectorCleanHorizon), as the graph holds no entry of a copy deleted before it.
func (s *Store) MarkGraphlessMeaningVectorDirtyRows(ctx context.Context) (int64, error) {
	var marked int64
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update public.meaning_vectors_dirty d set clean_after = pg_snapshot_xmax(pg_current_snapshot())
			 where d.clean_after is null
			   and not `+meaningVectorRepairPendingSQL("d.xid")+`
			   and not exists (select from pg_class c
			                     join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
			                     `+meaningVectorGraphJoinSQL+`
			                    where c.relname = public.meaning_vectors_partition_name(d.project_key) and `+searchIndexReadable+`)`)
		marked = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("mark the dirty rows of meaning vector partitions with no graph: %w", err)
	}
	return marked, nil
}

// markMeaningVectorDirtyRows sets clean_after on each of index's dirty rows that has none, to the
// xmax of its own snapshot, and answers the newest mark of those rows, 0 where another process's
// pass has deleted them all since the read.
func (s *Store) markMeaningVectorDirtyRows(ctx context.Context, index MeaningVectorIndex) (uint64, error) {
	var mark string
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `with marked as (
			  update public.meaning_vectors_dirty set clean_after = pg_snapshot_xmax(pg_current_snapshot())
			   where id = any($1::bigint[]) and clean_after is null
			  returning clean_after
			)
			select coalesce(greatest((select max(clean_after) from marked),
			                         (select max(clean_after) from public.meaning_vectors_dirty
			                           where id = any($1::bigint[]) and clean_after is not null))::text, '0')`, index.Dirty).Scan(&mark)
	})
	if err != nil {
		return 0, fmt.Errorf("mark its dirty rows: %w", err)
	}
	value, err := strconv.ParseUint(mark, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("mark its dirty rows: read the mark %q: %w", mark, err)
	}
	return value, nil
}

// forgetPassedMeaningVectorDirtyRows deletes each of index's dirty rows, by the ids its read named,
// whose mark horizon has reached, and answers how many it deleted.
func (s *Store) forgetPassedMeaningVectorDirtyRows(ctx context.Context, index MeaningVectorIndex, horizon uint64) (int64, error) {
	var forgotten int64
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from public.meaning_vectors_dirty
			 where id = any($1::bigint[]) and clean_after <= $2::text::xid8`, index.Dirty, strconv.FormatUint(horizon, 10))
		forgotten = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("forget the dirty rows its horizon passed: %w", err)
	}
	return forgotten, nil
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
