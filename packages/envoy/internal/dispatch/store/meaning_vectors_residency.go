package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/vacuumreport"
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
// partition may still hold. DirtyThrough is the newest xid of those rows. SnapshotXmax is the xmax
// of the snapshot the read ran in, as a full transaction id: every transaction that committed before
// the read, the ones that deleted a copy those rows cover among them, has an xid below it, whatever
// order the xids were taken in. A VACUUM must be able to see past both
// (CleanMeaningVectorPartition). RepairsPending is whether a repair that
// the transaction of one of those rows queued, or one queued before migration 20261215200438 with
// no queued_xid, has not yet swept the owner's copies (swept_at). DirtySince is when the oldest of
// those rows was written, zero where there is none.
type MeaningVectorIndex struct {
	Project        string
	Table          string
	Index          string
	Graph          MeaningVectorGraph
	Bytes          int64
	Resident       bool
	Dirty          []int64
	DirtyThrough   uint64
	SnapshotXmax   uint64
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
// whose `<partition>_hnsw` index is valid, ready and live, with its files, whether a pass recorded
// it, its project's dirty rows, the newest of their xids, whether a repair that a dirty row's
// transaction queued is still unswept, and when the oldest dirty row was written. A repair queued
// before migration 20261215200438 has no queued_xid, so no transaction names it: every dirty
// partition waits on it until it is swept. $1 null lists every project; a list names the projects
// to read.
const meaningVectorIndexesSQL = `select p.key, c.relname::text, x.relname::text,
       c.oid::bigint, pg_relation_filenode(c.oid)::bigint, x.oid::bigint, pg_relation_filenode(x.oid)::bigint,
       pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid),
       ` + meaningVectorResidentSQL + `,
       coalesce(d.ids, '{}'), coalesce(d.through, '0'), coalesce(d.ids is not null and exists (
         select from public.meaning_vectors_owner_repairs q
          where (q.queued_xid = any(d.xids) or q.queued_xid is null) and q.swept_at is null), false),
       pg_snapshot_xmax(pg_current_snapshot())::text, d.since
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
		var through, xmax string
		var since *time.Time
		err := row.Scan(&index.Project, &index.Table, &index.Index, &partition, &partitionFile, &graph, &graphFile, &index.Bytes,
			&recorded, &index.Dirty, &through, &index.RepairsPending, &xmax, &since)
		if err != nil {
			return index, err
		}
		if since != nil {
			index.DirtySince = *since
		}
		index.Graph = MeaningVectorGraph{PartitionOID: uint32(partition), PartitionFilenode: uint32(partitionFile), OID: uint32(graph), Filenode: uint32(graphFile)}
		index.Resident = recorded && len(index.Dirty) == 0
		if index.DirtyThrough, err = strconv.ParseUint(through, 10, 64); err != nil {
			return index, err
		}
		index.SnapshotXmax, err = strconv.ParseUint(xmax, 10, 64)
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

// MeaningVectorPassApplicationName is the application_name of the prewarm pass's own sessions:
// the clean's precheck connection (CleanMeaningVectorPartition) and the transactions of the
// partition and rows prewarms. None of them writes an embeddings row or a copy, so the owner
// repair's wait for older transactions of the dispatch login leaves them out
// (repairOneMeaningVectorOwner); no other session of Dispatch sets it.
const MeaningVectorPassApplicationName = "dispatch meaning vector pass"

// SetMeaningVectorPassApplicationName names the transaction tx as one of the prewarm pass's own
// (MeaningVectorPassApplicationName), until it ends.
func SetMeaningVectorPassApplicationName(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, MeaningVectorPassApplicationName)
	return err
}

// MeaningVectorCleanWait is the longest a pass lets CleanMeaningVectorPartition wait, before the
// partition's VACUUM, for the transactions in flight when the dirty rows were read to end: the bound
// of a search's statement, the longest snapshot ordinary traffic holds, so a search that began
// before the read has ended by then. The cutoff is one horizon for the whole database, so a pass
// waits this long at most once: after the first partition it finds held, the rest of that pass's
// dirty partitions take no wait. meaningVectorCleanPoll is how often the clean reads the cutoff
// meanwhile.
const (
	MeaningVectorCleanWait = 15 * time.Second
	meaningVectorCleanPoll = 500 * time.Millisecond
)

// meaningVectorCleanSession names the clean's precheck session ($1) and bounds it: its VACUUMs of
// meaning_vectors_dirty, a few pages that skip locked ones, take at most a minute, whatever a role's
// or the database's default says.
const meaningVectorCleanSession = `select set_config('application_name', $1, false),
	set_config('statement_timeout', '60s', false),
	set_config('transaction_timeout', '0', false)`

// MeaningVectorPartitionVacuumOutcome is how the partition VACUUM a clean asked for ended.
type MeaningVectorPartitionVacuumOutcome int

const (
	// MeaningVectorPartitionVacuumRan: the VACUUM ran to its end; Reports and NextXID hold its report.
	MeaningVectorPartitionVacuumRan MeaningVectorPartitionVacuumOutcome = iota
	// MeaningVectorPartitionVacuumBusy: nothing was sent, since another maintenance statement runs or
	// is owed; a later pass asks again.
	MeaningVectorPartitionVacuumBusy
	// MeaningVectorPartitionVacuumRefused: a guard of the maintenance owner refused the start (Guard).
	MeaningVectorPartitionVacuumRefused
	// MeaningVectorPartitionVacuumGaveWay: the VACUUM was cancelled so a release, the freeze or an
	// operator goes first.
	MeaningVectorPartitionVacuumGaveWay
	// MeaningVectorPartitionVacuumFailed: any other end.
	MeaningVectorPartitionVacuumFailed
)

// MeaningVectorPartitionVacuumResult is what a MeaningVectorPartitionVacuum answers: its outcome,
// the guard and its reading where one refused it, every notice message of the VACUUM in order, and
// pg_snapshot_xmax(pg_current_snapshot()) read on its session right after it, by which the 32-bit
// removable cutoff of the report widens to a full transaction id.
type MeaningVectorPartitionVacuumResult struct {
	Outcome MeaningVectorPartitionVacuumOutcome
	Guard   string
	Reports []string
	NextXID uint64
}

// MeaningVectorPartitionVacuum runs one VACUUM (VERBOSE, INDEX_CLEANUP ON) of table, written
// <schema>.<table>, through the server's one owner of maintenance on the meaning vector partitions
// (api.MeaningVectorUpkeepVacuum over indexupkeep's CleanupVacuum), under its key, its guards and
// its bounds, on its own connection.
type MeaningVectorPartitionVacuum func(ctx context.Context, table string) (MeaningVectorPartitionVacuumResult, error)

// MeaningVectorCleanOutcome is what CleanMeaningVectorPartition found.
type MeaningVectorCleanOutcome int

const (
	// MeaningVectorCleaned: VACUUM's removable cutoff was past every dirty row's xid and past the
	// xmax of the snapshot the dirty rows were read in, so it removed every copy deleted by a
	// transaction that committed before that read, and their graph entries.
	MeaningVectorCleaned MeaningVectorCleanOutcome = iota
	// MeaningVectorCleanBusy: the partition's VACUUM was not run, or was cancelled before its end:
	// another maintenance statement held the owner's key or was owed, or a release, the freeze or an
	// operator went first.
	MeaningVectorCleanBusy
	// MeaningVectorCleanHeld: the removable cutoff was not past every dirty row's xid and the
	// reading snapshot's xmax. A transaction that started before the read is still running, or a
	// snapshot that can still see a deleted copy is open, of any login or a standby's, so VACUUM
	// could not remove that copy's row or its graph entry.
	MeaningVectorCleanHeld
	// MeaningVectorCleanUnread: VACUUM's report named no removable cutoff for the partition, or
	// said it left dead rows on pages it could not lock, or that the failsafe skipped its index
	// pass, so it does not show the copies gone.
	MeaningVectorCleanUnread
	// MeaningVectorCleanRefused: a guard of the maintenance owner refused the partition's VACUUM
	// (MeaningVectorClean.Guard names it and its reading).
	MeaningVectorCleanRefused
)

// MeaningVectorClean is CleanMeaningVectorPartition's answer: its outcome, the removable cutoff
// the VACUUM it last ran reported, as a full transaction id (0 where it read none), and, where a
// guard refused the partition's VACUUM, that guard and its reading.
type MeaningVectorClean struct {
	Outcome MeaningVectorCleanOutcome
	Cutoff  uint64
	Guard   string
}

// CleanMeaningVectorPartition VACUUMs index's partition with index cleanup on and answers whether
// that VACUUM removed every copy deleted by a transaction that committed before index was read,
// the copies its dirty rows cover among them, and with it their graph entries: whether the
// removable cutoff its VERBOSE report gives for the partition is past index.DirtyThrough and
// index.SnapshotXmax. Call it once no repair those rows' transactions queued is unswept
// (RepairsPending). VACUUM removes a deleted row only where no snapshot open anywhere may still
// read it, of any login, a standby's under hot_standby_feedback or a replication slot's, and its
// cutoff is that horizon as it computed it, so the answer rests on what VACUUM did, not on a
// reading of who might hold a snapshot.
//
// The xmax matters because xids are not taken in commit order: a newer write can commit a copy's
// delete before an older hide commits and marks the partition dirty under the older xid, and a
// transaction between the two would hold the cutoff past the dirty row but not past the delete.
// Every transaction that committed before the read has an xid below the read's xmax.
//
// Before the partition it VACUUMs meaning_vectors_dirty, a few pages, whose cutoff is the same
// horizon, again every meaningVectorCleanPoll for up to wait while that cutoff is short, so brief
// transactions that were in flight at the read can end; where it stays short it answers
// MeaningVectorCleanHeld without the partition's VACUUM, a pass over its whole graph, which could
// not remove the copies either. A wait of 0 reads the cutoff once. That precheck runs on one
// connection of the shared pool, which it names MeaningVectorPassApplicationName and bounds
// (meaningVectorCleanSession) and whose notices it reads (routeNotices); the name and the bounds
// outlive it in the session, so it closes the connection and the pool drops it (closeAndDrop)
// before the partition's VACUUM, and a clean holds no connection of the pool while that runs.
//
// The partition's VACUUM runs through vacuum, the server's one owner of maintenance on the
// partitions, which answers busy, refused or gave way without the VACUUM's end: the clean answers
// MeaningVectorCleanBusy or MeaningVectorCleanRefused, and a later pass asks again. A nil vacuum
// answers MeaningVectorCleanBusy at once, so a process with no owner leaves every dirty partition
// out of search.
func (s *Store) CleanMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex, wait time.Duration, vacuum MeaningVectorPartitionVacuum) (MeaningVectorClean, error) {
	if vacuum == nil {
		return MeaningVectorClean{Outcome: MeaningVectorCleanBusy}, nil
	}
	// The cutoff must be past every dirty row's xid and at or past the reading snapshot's xmax:
	// a row deleted by transaction X is removable where X is below the cutoff.
	need := max(index.DirtyThrough+1, index.SnapshotXmax)
	cutoff, held, err := s.meaningVectorCleanPrecheck(ctx, need, wait)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	if held {
		return MeaningVectorClean{Outcome: MeaningVectorCleanHeld, Cutoff: cutoff}, nil
	}
	result, err := vacuum(ctx, "public."+index.Table)
	if err != nil {
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: %w", index.Table, err)
	}
	switch result.Outcome {
	case MeaningVectorPartitionVacuumRan:
	case MeaningVectorPartitionVacuumBusy, MeaningVectorPartitionVacuumGaveWay:
		return MeaningVectorClean{Outcome: MeaningVectorCleanBusy}, nil
	case MeaningVectorPartitionVacuumRefused:
		return MeaningVectorClean{Outcome: MeaningVectorCleanRefused, Guard: result.Guard}, nil
	default:
		return MeaningVectorClean{}, fmt.Errorf("clean meaning vector partition %s: its VACUUM failed", index.Table)
	}
	reported, ok := vacuumRemovableCutoff(result.Reports, index.Table)
	if !ok {
		return MeaningVectorClean{Outcome: MeaningVectorCleanUnread}, nil
	}
	if cutoff = vacuumreport.FullXID(reported, result.NextXID); cutoff < need {
		return MeaningVectorClean{Outcome: MeaningVectorCleanHeld, Cutoff: cutoff}, nil
	}
	return MeaningVectorClean{Outcome: MeaningVectorCleaned, Cutoff: cutoff}, nil
}

// meaningVectorCleanPrecheck VACUUMs meaning_vectors_dirty until the removable cutoff it reports
// reaches need or wait passes, on one connection of the shared pool that it then closes, and
// answers the last cutoff, as a full transaction id, and whether it stayed short of need. A report
// it cannot read counts as not short: the partition's own report decides then.
func (s *Store) meaningVectorCleanPrecheck(ctx context.Context, need uint64, wait time.Duration) (uint64, bool, error) {
	var mu sync.Mutex
	var reports []string
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return 0, false, err
	}
	defer s.closeAndDrop(ctx, pooled)
	conn := pooled.Conn()
	defer routeNotices(conn.PgConn(), func(notice *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, notice.Message)
	})()
	if _, err := conn.Exec(ctx, meaningVectorCleanSession, MeaningVectorPassApplicationName); err != nil {
		return 0, false, fmt.Errorf("set up the session: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		mu.Lock()
		reports = nil
		mu.Unlock()
		if _, err := conn.Exec(ctx, `vacuum (verbose, skip_locked) public.meaning_vectors_dirty`); err != nil {
			return 0, false, fmt.Errorf("vacuum meaning_vectors_dirty: %w", err)
		}
		mu.Lock()
		reported, ok := vacuumRemovableCutoff(reports, "meaning_vectors_dirty")
		mu.Unlock()
		if !ok {
			return 0, false, nil
		}
		var next string
		if err := conn.QueryRow(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(&next); err != nil {
			return 0, false, fmt.Errorf("read the next transaction id: %w", err)
		}
		full, err := strconv.ParseUint(next, 10, 64)
		if err != nil {
			return 0, false, fmt.Errorf("read the next transaction id %q: %w", next, err)
		}
		cutoff := vacuumreport.FullXID(reported, full)
		if cutoff >= need {
			return cutoff, false, nil
		}
		if !time.Now().Add(meaningVectorCleanPoll).Before(deadline) {
			return cutoff, true, nil
		}
		select {
		case <-ctx.Done():
			return 0, false, ctx.Err()
		case <-time.After(meaningVectorCleanPoll):
		}
	}
}

var (
	vacuumFinishedPattern  = regexp.MustCompile(`^finished vacuuming "[^"]*\.public\.([^".]+)"`)
	vacuumCutoffPattern    = regexp.MustCompile(`(?m)^removable cutoff: ([0-9]+), which was`)
	vacuumMissedPattern    = regexp.MustCompile(`(?m)^tuples missed: ([0-9]+) dead`)
	vacuumIndexPassPattern = regexp.MustCompile(`(?m)^index scan (not )?needed: `)
)

// vacuumRemovableCutoff is the removable cutoff a VACUUM (VERBOSE) of public.<table> reported in
// its messages, a 32-bit transaction id, and whether it reported one that shows every dead row it
// could remove removed: none where the report names no cutoff for the table, says it left dead rows
// on pages it could not lock ("tuples missed"), or does not say its index pass ran or was not needed
// ("index scan needed:" or "index scan not needed:"), as where the wraparound failsafe bypassed it
// ("index scan bypassed by failsafe:"). Every one of those lines is in the table's own INFO report,
// which reaches the client whatever client_min_messages is. PostgreSQL writes the report's lines in
// the server's lc_messages; one in another language reads as no cutoff.
func vacuumRemovableCutoff(reports []string, table string) (uint32, bool) {
	var cutoff uint32
	found := false
	for _, report := range reports {
		name := vacuumFinishedPattern.FindStringSubmatch(report)
		if name == nil || name[1] != table {
			continue
		}
		if missed := vacuumMissedPattern.FindStringSubmatch(report); missed != nil && missed[1] != "0" {
			return 0, false
		}
		if !vacuumIndexPassPattern.MatchString(report) {
			return 0, false
		}
		match := vacuumCutoffPattern.FindStringSubmatch(report)
		if match == nil {
			return 0, false
		}
		value, err := strconv.ParseUint(match[1], 10, 32)
		if err != nil {
			return 0, false
		}
		cutoff, found = uint32(value), true
	}
	return cutoff, found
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
