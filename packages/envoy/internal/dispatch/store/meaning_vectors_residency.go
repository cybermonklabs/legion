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
// buffers in the server's current epoch (meaning_vectors_residency), and no dirty row of the
// project stands (meaning_vectors_dirty, migration 20261215200438). Bytes is the partition's heap,
// its TOAST and the HNSW index together, which a prewarm reads.
//
// Dirty is the ids of the project's dirty rows: each a write since the partition was last cleaned
// that hid an owner, or a repair that deleted a copy there, whose copies' dead graph entries the
// partition may still hold. DirtyThrough is the newest xid of those rows. RepairsPending is whether
// a repair that the transaction of one of those rows queued, or one queued before migration
// 20261215200438 with no queued_xid, has not yet swept the owner's copies (swept_at). DirtySince is
// when the oldest of those rows was written, zero where there is none.
type MeaningVectorIndex struct {
	Project        string
	Table          string
	Index          string
	Graph          MeaningVectorGraph
	Bytes          int64
	Resident       bool
	Dirty          []int64
	DirtyThrough   uint64
	RepairsPending bool
	DirtySince     time.Time
}

// meaningVectorResidentSQL is true of the partition c and its graph x where a prewarm pass recorded
// both, by their current files, in the epoch of the server's current start
// (RecordMeaningVectorResidency). Crash recovery truncates both unlogged tables, and a clean
// restart leaves an epoch whose start no longer matches, so after either no partition is resident.
const meaningVectorResidentSQL = `exists (select from public.meaning_vectors_residency r
         join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch and e.server_started = pg_postmaster_start_time()
        where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
          and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))`

// meaningVectorIndexesSQL lists, smallest first, each named partition of a project that exists
// whose graph (MeaningVectorGraphSuffix) is valid, ready and live, with its files, whether a pass
// recorded it, its project's dirty rows, the newest of their xids, whether a repair that a dirty
// row's transaction queued is still unswept, and when the oldest dirty row was written. A repair
// queued before migration 20261215200438 has no queued_xid, so no transaction names it: every
// dirty partition waits on it until it is swept. $1 null lists every project; a list names the
// projects to read.
const meaningVectorIndexesSQL = `select p.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid),
       ` + meaningVectorResidentSQL + `,
       coalesce(d.ids, '{}'), coalesce(d.through, '0'), coalesce(d.ids is not null and exists (
         select from public.meaning_vectors_owner_repairs q
          where (q.queued_xid = any(d.xids) or q.queued_xid is null) and q.swept_at is null), false),
       d.since
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '` + MeaningVectorGraphSuffix + `'
  join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
  left join lateral (select array_agg(d.id order by d.id) as ids, array_agg(d.xid) as xids,
                            max(d.xid::text::numeric)::text as through, min(d.marked_at) as since
                       from public.meaning_vectors_dirty d where d.project_key = p.key) d on true
 where h.inhparent = 'public.meaning_vectors'::regclass
   and ` + searchIndexReadable + `
   and ($1::text[] is null or p.key = any($1::text[]))
 order by 8, 1`

// ReadMeaningVectorIndexes answers the graphs of projects (every project's where projects is nil)
// that a search may walk, on q, smallest partition first, each with whether it is resident. A
// search reads it in its own snapshot, so it walks a partition only where no write that snapshot
// sees has hidden an owner since a pass cleaned the partition, and a write it does not see hid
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
		var since *time.Time
		err := row.Scan(&index.Project, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Bytes,
			&recorded, &index.Dirty, &through, &index.RepairsPending, &since)
		if err != nil {
			return index, err
		}
		if since != nil {
			index.DirtySince = *since
		}
		index.Graph = MeaningVectorGraph{PartitionOID: uint32(partition), PartitionFilenode: uint32(partitionFile), OID: uint32(graph), Filenode: uint32(graphFile)}
		index.Resident = recorded && len(index.Dirty) == 0
		index.DirtyThrough, err = strconv.ParseUint(through, 10, 64)
		return index, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	return indexes, nil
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
// pass read it): the pages the pass read are then not the ones a walk reads. A dirty row of the
// project keeps the partition out of search while it stands (ForgetMeaningVectorDirtyRows).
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

// MeaningVectorPassApplicationName is the application_name of the prewarm pass's own
// transactions: its partition and rows prewarms and its marks and wants of a dirty partition
// (CleanMeaningVectorPartition). None of them writes an embeddings row or a copy. It begins with
// MaintenanceApplicationPrefix, so the owner repair's wait for older transactions of the dispatch
// login leaves them out, as it leaves out every maintenance backend (meaningVectorRepairWaitsFor);
// R10's give-way cancels none of them, since none holds the index upkeep's key.
const MeaningVectorPassApplicationName = MaintenanceApplicationPrefix + "meaning-vector-pass"

// SetMeaningVectorPassApplicationName names the transaction tx as one of the prewarm pass's own
// (MeaningVectorPassApplicationName), until it ends.
func SetMeaningVectorPassApplicationName(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, MeaningVectorPassApplicationName)
	return err
}

// MeaningVectorCleanOutcome is what CleanMeaningVectorPartition found. Its zero value is no
// outcome, so a clean that failed never reads as one that cleaned.
type MeaningVectorCleanOutcome int

const (
	meaningVectorCleanNone MeaningVectorCleanOutcome = iota
	// MeaningVectorCleaned: the index upkeep's horizon for the partition is at or past its mark: a
	// rebuild of each of its graphs began after every transaction below the mark had ended, so no
	// graph of it holds an entry of a copy its dirty rows cover.
	MeaningVectorCleaned
	// MeaningVectorCleanHeld: a transaction older than the mark still runs, so a rebuild begun now
	// could still hold a copy the dirty rows cover; the clean asked for none.
	MeaningVectorCleanHeld
	// MeaningVectorCleanWanted: the clean asked the index upkeep to rebuild the partition's graphs
	// before its other work (WantIndexUpkeep), or it had asked already, and no rebuild has passed
	// the mark yet.
	MeaningVectorCleanWanted
	// MeaningVectorCleanNoUpkeep: no index upkeep owns the partition, so nothing rebuilds its graph
	// or records a horizon for it; it stays out of search.
	MeaningVectorCleanNoUpkeep
)

// MeaningVectorClean is CleanMeaningVectorPartition's answer: its outcome, the partition's mark,
// the index upkeep's horizon for it (0 where none is known) and the oldest transaction still
// running when the clean read it (0 where it did not read it).
type MeaningVectorClean struct {
	Outcome MeaningVectorCleanOutcome
	Mark    uint64
	Horizon uint64
	Xmin    uint64
}

// CleanMeaningVectorPartition answers whether index's partition holds a graph entry of no copy its
// dirty rows cover, and asks the index upkeep for a rebuild that makes it so where none does yet.
// Call it once no repair those rows' transactions queued is unswept (RepairsPending): a swept
// repair has deleted the hidden owner's copies, and the clean then waits only for their dead graph
// entries to go.
//
// The mark: the first clean that reads a dirty row sets the row's clean_after to the xmax of its
// own snapshot, which is past every transaction that committed before it, the hiding write and the
// repair's delete among them, whatever order their xids were taken in. A row keeps its mark, so a
// later pass, another process or a restart compares with the same one. The partition's mark is
// its rows' newest.
//
// The horizon (IndexUpkeepCleanHorizon) is the oldest of the snapshot xmins the upkeep's last
// rebuild of each graph of the partition began at: a copy deleted by a transaction below it is in
// no graph. So the partition is clean once the horizon reaches the mark. A VACUUM gives no horizon:
// one that does not freeze leaves a page it cannot lock for cleanup unpruned, and that page's dead
// copies keep their graph entries.
//
// Where the horizon does not reach the mark, the clean asks for a rebuild only once the oldest
// transaction still running is at or past the mark: the upkeep serves the want only with a rebuild
// whose horizon is above the want's own transaction, so at or past the mark, which cleans the
// partition; a rebuild asked for while an older transaction runs could not, and would cost a
// rebuild for nothing.
func (s *Store) CleanMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex) (MeaningVectorClean, error) {
	table := "public." + index.Table
	mark, err := s.markMeaningVectorDirtyRows(ctx, index)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	clean := MeaningVectorClean{Mark: max(mark, index.DirtyThrough+1)}
	horizon, known, err := IndexUpkeepCleanHorizon(ctx, s.Pool, table)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: read the index upkeep's horizon: %w", index.Table, err)
	}
	if known {
		clean.Horizon = horizon
		if horizon >= clean.Mark {
			clean.Outcome = MeaningVectorCleaned
			return clean, nil
		}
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
	clean.Outcome = MeaningVectorCleanWanted
	return clean, nil
}

// markMeaningVectorDirtyRows sets clean_after on each of index's dirty rows that has none, to the
// xmax of its own snapshot, and answers the newest mark of those rows.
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
			select greatest((select max(clean_after) from marked),
			                (select max(clean_after) from public.meaning_vectors_dirty
			                  where id = any($1::bigint[]) and clean_after is not null))::text`, index.Dirty).Scan(&mark)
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

// ForgetMeaningVectorDirtyRows deletes index's dirty rows, the ones its read named
// (MeaningVectorIndex.Dirty), once its partition is cleaned and recorded: a row a writer committed
// since stays, whatever its id, and keeps the partition out of search until a later pass cleans it.
func (s *Store) ForgetMeaningVectorDirtyRows(ctx context.Context, index MeaningVectorIndex) error {
	if _, err := s.Pool.Exec(ctx, `delete from public.meaning_vectors_dirty where id = any($1::bigint[])`, index.Dirty); err != nil {
		return fmt.Errorf("forget the dirty rows of meaning vector partition %s: %w", index.Table, err)
	}
	return nil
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
