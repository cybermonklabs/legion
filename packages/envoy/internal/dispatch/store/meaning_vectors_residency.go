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

// MeaningVectorIndex is a named meaning_vectors partition whose HNSW index is valid, ready and live:
// the project whose partition it is, the partition's table, the index's name, the files of both,
// and whether a search may walk it (Resident): a prewarm pass has read the partition into shared
// buffers in the server's current epoch (meaning_vectors_residency), and no dirty row of the
// project stands (meaning_vectors_dirty, migration 20261215200438). Bytes is the partition's heap,
// its TOAST and the HNSW index together, which a prewarm reads.
//
// Dirty is the ids of the project's dirty rows: each a write since the partition was last cleaned
// that hid an owner whose copies, or whose copies' dead graph entries, the partition may still hold.
// RepairsPending is whether an owner repair those writes queued is still queued.
type MeaningVectorIndex struct {
	Project        string
	Table          string
	Index          string
	Graph          MeaningVectorGraph
	Bytes          int64
	Resident       bool
	Dirty          []int64
	RepairsPending bool
}

// MeaningVectorQuerier is a pool or a transaction a catalog read of the graphs runs on.
type MeaningVectorQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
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
// whose `<partition>_hnsw` index is valid, ready and live, with its files, whether a pass recorded
// it, its project's dirty rows and whether a repair they wait for is still queued. $1 null lists
// every project; a list names the projects to read.
const meaningVectorIndexesSQL = `select p.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid),
       ` + meaningVectorResidentSQL + `,
       coalesce(d.ids, '{}'), coalesce(d.repair_through is not null and exists (
         select from public.meaning_vectors_owner_repairs q where q.id <= d.repair_through), false)
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
  join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
  left join lateral (select array_agg(d.id order by d.id) as ids, max(d.repair_through) as repair_through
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
func ReadMeaningVectorIndexes(ctx context.Context, q MeaningVectorQuerier, projects []string) ([]MeaningVectorIndex, error) {
	rows, err := q.Query(ctx, meaningVectorIndexesSQL, projects)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningVectorIndex, error) {
		var index MeaningVectorIndex
		var partition, partitionFile, graph, graphFile int64
		var recorded bool
		err := row.Scan(&index.Project, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Bytes,
			&recorded, &index.Dirty, &index.RepairsPending)
		index.Graph = MeaningVectorGraph{PartitionOID: uint32(partition), PartitionFilenode: uint32(partitionFile), OID: uint32(graph), Filenode: uint32(graphFile)}
		index.Resident = recorded && len(index.Dirty) == 0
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

// meaningVectorCleanLock is the first key of the session advisory lock a process holds on a
// partition while it cleans it (CleanMeaningVectorPartition), the partition's OID the second, so
// two processes' passes never VACUUM one partition at once.
const meaningVectorCleanLock = 8556

// meaningVectorHorizonPoll is how often CleanMeaningVectorPartition reads whether a snapshot older
// than the repairs it cleans up after is still open.
const meaningVectorHorizonPoll = time.Second

// CleanMeaningVectorPartition removes from index's partition the graph entries of every copy
// deleted since its last VACUUM, those of the owners its dirty rows hid among them, and answers
// whether it did. Call it only once the repairs those rows wait for have run (RepairsPending): each
// deletes its owner's copies. VACUUM removes a deleted row only where no open snapshot may still read
// it, so the call first waits, up to wait, until no transaction of this login that began before the
// call holds a snapshot, as the owner repair waits for its own horizon (RepairMeaningVectorOwners),
// and for no prepared transaction older than the call; a VACUUM, which no other VACUUM waits for,
// is not waited for. It then VACUUMs the partition with index cleanup on. It answers false, having
// cleaned nothing, where another process is cleaning the partition or the wait passed: a later
// pass tries again. A snapshot of another login, or a standby's that hot_standby_feedback holds,
// is not seen, and can leave dead entries VACUUM could not remove.
func (s *Store) CleanMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex, wait time.Duration) (bool, error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	defer conn.Release()
	var locked bool
	var since time.Time
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, $2::oid::int), clock_timestamp()`,
		meaningVectorCleanLock, int64(index.Graph.PartitionOID)).Scan(&locked, &since); err != nil {
		return false, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	if !locked {
		return false, nil
	}
	defer func() {
		// A session lock outlives the call on a pooled connection: one this cannot release closes
		// the connection, which releases it.
		unlockCtx := context.WithoutCancel(ctx)
		if _, err := conn.Exec(unlockCtx, `select pg_advisory_unlock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()
	deadline := time.Now().Add(wait)
	for {
		var clear bool
		if err := conn.QueryRow(ctx, meaningVectorHorizonClearSQL, since).Scan(&clear); err != nil {
			return false, fmt.Errorf("clean meaning vector partition %s: read open transactions: %w", index.Table, err)
		}
		if clear {
			break
		}
		if time.Now().Add(meaningVectorHorizonPoll).After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(meaningVectorHorizonPoll):
		}
	}
	if _, err := conn.Exec(ctx, `vacuum (index_cleanup on) `+pgx.Identifier{"public", index.Table}.Sanitize()); err != nil {
		return false, fmt.Errorf("vacuum meaning vector partition %s: %w", index.Table, err)
	}
	return true, nil
}

// meaningVectorHorizonClearSQL is true where no other backend of this login in this database holds
// a snapshot in a transaction that began before $1, and no prepared transaction is older than $1. A
// VACUUM's snapshot holds back no other VACUUM, so a backend running one is not counted.
const meaningVectorHorizonClearSQL = `select not exists (
	  select from pg_stat_activity a
	   where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	     and a.usesysid = (select oid from pg_roles where rolname = session_user)
	     and a.backend_xmin is not null and coalesce(a.xact_start, a.query_start) < $1
	     and not (a.state = 'active' and a.query ~* '^\s*vacuum\M'))
	  and not exists (select from pg_prepared_xacts x where x.database = current_database() and x.prepared < $1)`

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
	err := s.Pool.QueryRow(ctx, `select coalesce(sum(pg_prewarm(r.oid::regclass, 'buffer')), 0)::bigint
		  from pg_index i
		  join pg_class c on c.oid = i.indrelid
		  cross join lateral (values (1, c.oid), (2, c.reltoastrelid),
		         (3, (select t.indexrelid from pg_index t where t.indrelid = c.reltoastrelid and c.reltoastrelid <> 0 limit 1)),
		         (4, i.indexrelid)) r(step, oid)
		 where i.indexrelid = $1::oid and c.relname = $2 and r.oid is not null and r.oid <> 0
		   and `+searchIndexReadable, int64(index.Graph.OID), index.Table).Scan(&blocks)
	if err != nil {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: %w", index.Table, err)
	}
	if blocks == 0 {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: index %s (OID %d) is no longer its valid graph", index.Table, index.Index, index.Graph.OID)
	}
	return blocks, nil
}
