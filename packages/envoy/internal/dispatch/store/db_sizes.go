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
	// dbSizeStatementTimeout is the read's statement_timeout. The read takes each relation's
	// ACCESS SHARE lock in turn, so a lock a migration or a VACUUM FULL holds on one table holds the
	// whole read, and Postgres ends it here.
	dbSizeStatementTimeout = 30 * time.Second
	// dbSizeTimeout is the client's bound on one read, its wait for a connection of the shared pool
	// included, past the statement timeout so that Postgres ends a held read first.
	dbSizeTimeout = dbSizeStatementTimeout + 5*time.Second
)

// dbSizeQuery reads in one statement the bytes of each table of the schema, with its TOAST and its
// indexes (pg_total_relation_size), and of each index (pg_relation_size), each row labelled by its
// kind and its name.
//
// A partition's name is not served. Dispatch makes a partition of meaning_vectors for each
// project, so a series for each partition would grow with the projects. So a partition is counted
// under the partitioned table at its root. An index attached to a partitioned index is counted
// under that index. An index of a partition that is attached to none, as each project's _hnsw
// graph is, is counted under the root table's name followed by what follows its partition's name in
// its own (meaning_vectors_hnsw), or under <root>_partitions when its name does not start with its
// partition's. A relation dropped during the read has no size, and a name with no size is left out.
const dbSizeQuery = `
	select kind, name, sum(bytes)::bigint from (
		select 'table' as kind, coalesce(r.relname, c.relname) as name, pg_total_relation_size(c.oid) as bytes
		from pg_class c
		left join pg_class r on c.relispartition and r.oid = pg_partition_root(c.oid)
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p')
		union all
		select 'index', case
				when i.relispartition then ri.relname
				when t.relispartition and starts_with(i.relname, t.relname) then rt.relname || substr(i.relname, length(t.relname) + 1)
				when t.relispartition then rt.relname || '_partitions'
				else i.relname
			end,
			pg_relation_size(i.oid)
		from pg_index x
		join pg_class i on i.oid = x.indexrelid
		join pg_class t on t.oid = x.indrelid
		left join pg_class rt on t.relispartition and rt.oid = pg_partition_root(t.oid)
		left join pg_class ri on i.relispartition and ri.oid = pg_partition_root(i.oid)
		where t.relnamespace = current_schema()::regnamespace and t.relkind in ('r', 'p')
	) sizes
	group by kind, name
	having count(bytes) > 0`

// dbSizes is one read, never changed once it is swapped in.
type dbSizes struct {
	tables, indexes []metrics.GaugeSample
}

// DBSizes reads the size of each table and index of the schema at once and then every interval,
// on the shared pool, and serves what the last read found: DBTableBytesMetric by table and
// DBIndexBytesMetric by index. One runs in every process, and every process serves the same
// values, so a reader takes their max over the processes, never their sum. A read that fails
// leaves the last read's sizes served.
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

// read runs dbSizeQuery once, in a read-only transaction bounded at dbSizeStatementTimeout, and
// swaps the read in.
func (s *DBSizes) read(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dbSizeTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the size read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, StatementTimeoutSetting(dbSizeStatementTimeout)); err != nil {
		return fmt.Errorf("bound the size read: %w", err)
	}
	rows, err := tx.Query(ctx, dbSizeQuery)
	if err != nil {
		return fmt.Errorf("read the sizes: %w", err)
	}
	var read dbSizes
	for rows.Next() {
		var kind, name string
		var bytes int64
		if err := rows.Scan(&kind, &name, &bytes); err != nil {
			rows.Close()
			return fmt.Errorf("read the sizes: %w", err)
		}
		sample := metrics.GaugeSample{Labels: [][2]string{{kind, name}}, Value: bytes}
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
	return nil
}
