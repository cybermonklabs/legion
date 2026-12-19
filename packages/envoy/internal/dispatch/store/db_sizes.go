package store

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series of the size read (DBSizes).
const (
	DBTableBytesMetric = "envoy_dispatch_db_table_bytes"
	DBIndexBytesMetric = "envoy_dispatch_db_index_bytes"
)

// DBSizeInterval is how often each process reads the size of each table and index of the schema.
const DBSizeInterval = 24 * time.Hour

const (
	// dbSizeLockTimeout is the read's lock_timeout. The read skips each relation an ACCESS
	// EXCLUSIVE lock is granted on when it starts (dbSizeQuery), so it waits on a lock only where
	// one is granted after that, or where its ACCESS SHARE queues behind an exclusive lock still
	// asked for; while it waits it holds ACCESS SHARE on each relation it sized before, which
	// holds a migration of those, so Postgres ends that wait here.
	dbSizeLockTimeout = 5 * time.Second
	// dbSizeStatementTimeout is the read's statement_timeout.
	dbSizeStatementTimeout = 30 * time.Second
	// dbSizeTimeout is the client's bound on one read, its wait for a connection of the shared pool
	// included, past the statement timeout so that Postgres ends a held read first.
	dbSizeTimeout = dbSizeStatementTimeout + 5*time.Second
)

// dbSizeQuery reads in one statement the bytes of each table of the schema, with its TOAST and its
// indexes (pg_total_relation_size), and of each index (pg_relation_size), each row labelled by its
// kind and its name, with whether a relation under that name was skipped.
//
// A relation is skipped, and not sized, where an ACCESS EXCLUSIVE lock is granted on it, as a
// migration's, a VACUUM FULL's or a REINDEX's is, or for a table on its TOAST or one of its
// indexes: each size opens those under ACCESS SHARE, which would wait for that lock.
//
// A partition's name is not served. Dispatch makes a partition of meaning_vectors for each
// project, so a series for each partition would grow with the projects. So a partition is counted
// under the partitioned table at its root. An index attached to a partitioned index is counted
// under that index. An index of a partition that is attached to none, as each project's _hnsw
// graph is, is counted under the root table's name followed by what follows its partition's name in
// its own (meaning_vectors_hnsw), or under <root>_partitions when its name does not start with its
// partition's. A relation dropped during the read has no size.
const dbSizeQuery = `
	with locked as (
		select relation from pg_locks
		where locktype = 'relation' and mode = 'AccessExclusiveLock' and granted
			and database = (select oid from pg_database where datname = current_database())),
	tables as (
		select c.oid, coalesce(r.relname, c.relname) as name,
			exists (select 1 from locked where relation in (c.oid, c.reltoastrelid)
				or relation in (select indexrelid from pg_index where indrelid in (c.oid, c.reltoastrelid))) as skipped
		from pg_class c
		left join pg_class r on c.relispartition and r.oid = pg_partition_root(c.oid)
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p')),
	indexes as (
		select i.oid, case
				when i.relispartition then ri.relname
				when t.relispartition and starts_with(i.relname, t.relname) then rt.relname || substr(i.relname, length(t.relname) + 1)
				when t.relispartition then rt.relname || '_partitions'
				else i.relname
			end as name,
			exists (select 1 from locked where relation = i.oid) as skipped
		from pg_index x
		join pg_class i on i.oid = x.indexrelid
		join pg_class t on t.oid = x.indrelid
		left join pg_class rt on t.relispartition and rt.oid = pg_partition_root(t.oid)
		left join pg_class ri on i.relispartition and ri.oid = pg_partition_root(i.oid)
		where t.relnamespace = current_schema()::regnamespace and t.relkind in ('r', 'p'))
	select 'table', name, sum(case when skipped then null else pg_total_relation_size(oid) end)::bigint, bool_or(skipped)
	from tables group by name
	union all
	select 'index', name, sum(case when skipped then null else pg_relation_size(oid) end)::bigint, bool_or(skipped)
	from indexes group by name`

// dbSizes is one read, never changed once it is swapped in.
type dbSizes struct {
	tables, indexes []metrics.GaugeSample
}

// size is the bytes d serves for kind's name, nil where it serves none.
func (d *dbSizes) size(kind, name string) *int64 {
	if d == nil {
		return nil
	}
	samples := d.indexes
	if kind == "table" {
		samples = d.tables
	}
	for _, sample := range samples {
		if sample.Labels[0][1] == name {
			return &sample.Value
		}
	}
	return nil
}

// DBSizes reads the size of each table and index of the schema at once and then every interval,
// on the shared pool, and serves what the last read found: DBTableBytesMetric by table and
// DBIndexBytesMetric by index. One runs in every process, and every process serves the same
// values, so a reader takes their max over the processes, never their sum. A read that fails
// leaves the last read's sizes served, and a name the read skipped keeps the size its last read
// served.
type DBSizes struct {
	pool     *Pool
	interval time.Duration
	clock    clock.Clock
	latest   atomic.Pointer[dbSizes]
}

// NewDBSizes registers the two size series on registry and answers the reader, which reads nothing
// until Run.
func NewDBSizes(pool *Pool, registry *metrics.Registry, interval time.Duration) *DBSizes {
	s := &DBSizes{pool: pool, interval: interval, clock: clock.Real()}
	registry.NewGaugeSetFunc(DBTableBytesMetric,
		"Bytes of each table of Dispatch's schema at the last size read, its TOAST and its indexes included (pg_total_relation_size), a partitioned table's partitions under its name",
		func() []metrics.GaugeSample {
			if read := s.latest.Load(); read != nil {
				return read.tables
			}
			return nil
		})
	registry.NewGaugeSetFunc(DBIndexBytesMetric,
		"Bytes of each index of Dispatch's schema at the last size read (pg_relation_size), a partitioned index's partitions under its name",
		func() []metrics.GaugeSample {
			if read := s.latest.Load(); read != nil {
				return read.indexes
			}
			return nil
		})
	return s
}

// Run reads at once and then every interval until ctx ends. A read that fails is logged at WARN.
func (s *DBSizes) Run(ctx context.Context) {
	for {
		if err := s.read(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("dispatch: the table and index sizes were not read", "error", err)
		}
		if s.clock.Sleep(ctx, s.interval) != nil {
			return
		}
	}
}

// read runs dbSizeQuery once, in a read-only transaction bounded at dbSizeLockTimeout and
// dbSizeStatementTimeout, and swaps the read in.
func (s *DBSizes) read(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dbSizeTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the size read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	bounds := fmt.Sprintf("%s; set local lock_timeout = %d", StatementTimeoutSetting(dbSizeStatementTimeout), dbSizeLockTimeout.Milliseconds())
	if _, err := tx.Exec(ctx, bounds); err != nil {
		return fmt.Errorf("bound the size read: %w", err)
	}
	rows, err := tx.Query(ctx, dbSizeQuery)
	if err != nil {
		return fmt.Errorf("read the sizes: %w", err)
	}
	previous := s.latest.Load()
	var read dbSizes
	var skipped []string
	for rows.Next() {
		var kind, name string
		var bytes *int64
		var held bool
		if err := rows.Scan(&kind, &name, &bytes, &held); err != nil {
			rows.Close()
			return fmt.Errorf("read the sizes: %w", err)
		}
		if held {
			skipped = append(skipped, kind+" "+name)
			bytes = previous.size(kind, name)
		}
		if bytes == nil {
			continue
		}
		sample := metrics.GaugeSample{Labels: [][2]string{{kind, name}}, Value: *bytes}
		if kind == "table" {
			read.tables = append(read.tables, sample)
		} else {
			read.indexes = append(read.indexes, sample)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the sizes: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the size read: %w", err)
	}
	s.latest.Store(&read)
	if len(skipped) > 0 {
		slog.Warn("dispatch: the size read skipped what an ACCESS EXCLUSIVE lock held, and serves its last read's size", "skipped", skipped)
	}
	return nil
}
