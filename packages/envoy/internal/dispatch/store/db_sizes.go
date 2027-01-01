package store

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// The series of the size read (DBSizes).
const (
	DBTableBytesMetric  = "envoy_dispatch_db_table_bytes"
	DBIndexBytesMetric  = "envoy_dispatch_db_index_bytes"
	DBSizesReadAtMetric = "envoy_dispatch_db_sizes_read_at_seconds"
)

// DBSizeInterval is how often each worker process reads the size of each table and index of the
// schema.
const DBSizeInterval = 24 * time.Hour

const (
	dbSizeLockTimeout      = 5 * time.Second
	dbSizeStatementTimeout = 30 * time.Second
	dbSizeReadTimeout      = 5 * time.Minute
)

const dbSizeRelationsQuery = `
	with locked as (
		select relation from pg_locks
		where locktype = 'relation' and mode = 'AccessExclusiveLock' and granted
			and database = (select oid from pg_database where datname = current_database()))
	select 'table', coalesce(r.relname, c.relname), c.oid::bigint,
		exists (select 1 from locked where relation in (c.oid, c.reltoastrelid)
			or relation in (select indexrelid from pg_index where indrelid in (c.oid, c.reltoastrelid)))
	from pg_class c
	left join pg_class r on c.relispartition and r.oid = pg_partition_root(c.oid)
	where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p')
	union all
	select 'index', case
			when i.relispartition then ri.relname
			when t.relispartition then rt.relname || '_' || am.amname
			else i.relname
		end,
		i.oid::bigint, exists (select 1 from locked where relation = i.oid)
	from pg_index x
	join pg_class i on i.oid = x.indexrelid
	join pg_class t on t.oid = x.indrelid
	join pg_am am on am.oid = i.relam
	left join pg_class rt on t.relispartition and rt.oid = pg_partition_root(t.oid)
	left join pg_class ri on i.relispartition and ri.oid = pg_partition_root(i.oid)
	where t.relnamespace = current_schema()::regnamespace and t.relkind in ('r', 'p')`

var dbSizeStatements = map[string]string{
	"table": `select pg_total_relation_size($1::bigint::oid)`,
	"index": `select pg_relation_size($1::bigint::oid)`,
}

type dbSizes struct {
	tables, indexes []metrics.GaugeSample
	readAt          *time.Time
}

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

// DBSizes reads the size of each table and index of the schema, through runReads, on a
// connection of the shared pool, and serves what the last read found: DBTableBytesMetric by table,
// DBIndexBytesMetric by index, and DBSizesReadAtMetric, when the last complete read began. One
// runs in every process with the worker role, and each serves the same values, so a reader takes
// their max over the processes, never their sum.
//
// A name a read could not size, because a lock held one of its relations, keeps the size its last
// read served. A read is incomplete while a name has never had a size, and runReads reads again
// within a minute until each has one.
type DBSizes struct {
	pool     *Pool
	interval time.Duration
	latest   atomic.Pointer[dbSizes]
}

// NewDBSizes registers the size series on registry and answers the reader, which reads nothing
// until Run.
func NewDBSizes(pool *Pool, registry *metrics.Registry, interval time.Duration) *DBSizes {
	s := &DBSizes{pool: pool, interval: interval}
	registry.NewGaugeSetFunc(DBTableBytesMetric,
		"Bytes of each table of Dispatch's schema at the last size read, its TOAST and its indexes included (pg_total_relation_size), a partitioned table's partitions under its name",
		func() []metrics.GaugeSample {
			if read := s.latest.Load(); read != nil {
				return read.tables
			}
			return nil
		})
	registry.NewGaugeSetFunc(DBIndexBytesMetric,
		"Bytes of each index of Dispatch's schema at the last size read (pg_relation_size), an index of a partition under its parent index or, with none, under <table>_<access method>",
		func() []metrics.GaugeSample {
			if read := s.latest.Load(); read != nil {
				return read.indexes
			}
			return nil
		})
	registry.NewOptionalGaugeFunc(DBSizesReadAtMetric,
		"The Unix time, on the database's clock, at which the last complete size read began: one after which each table and index of the schema has a size, its own or the one kept",
		func() (int64, bool) {
			if read := s.latest.Load(); read != nil && read.readAt != nil {
				return read.readAt.Unix(), true
			}
			return 0, false
		})
	return s
}

// Run reads at once and then every interval until ctx ends, and tries a failed or incomplete read
// again after retry, or after a minute where retry is zero.
func (s *DBSizes) Run(ctx context.Context, retry time.Duration) {
	s.RunOn(ctx, clock.Real(), cmp.Or(retry, readRetry))
}

// RunOn is Run with the supplied clock and retry interval for failed or incomplete reads.
func (s *DBSizes) RunOn(ctx context.Context, c clock.Clock, retry time.Duration) {
	runReads(ctx, c, s.interval, retry, "dispatch: the table and index sizes were not read", s.read)
}

type dbSizeName struct {
	kind, name     string
	bytes          int64
	sized, skipped bool
}

func (s *DBSizes) read(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, dbSizeReadTimeout)
	defer cancel()
	pooled, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("take a connection for the size read: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbSizeLockTimeout)
		defer cancel()
		_ = pooled.Conn().Close(cleanup)
		pooled.Release()
	}()
	conn := pooled.Conn()
	var startedAt time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp(), set_config('lock_timeout', $1, false), set_config('statement_timeout', $2, false)`,
		strconv.FormatInt(dbSizeLockTimeout.Milliseconds(), 10),
		strconv.FormatInt(StatementTimeout(dbSizeStatementTimeout).Milliseconds(), 10)).Scan(&startedAt, new(string), new(string)); err != nil {
		return false, fmt.Errorf("bound the size read: %w", err)
	}
	type relation struct {
		kind, name string
		oid        int64
		held       bool
	}
	rows, err := conn.Query(ctx, dbSizeRelationsQuery)
	if err != nil {
		return false, fmt.Errorf("list the relations to size: %w", err)
	}
	var relations []relation
	for rows.Next() {
		var r relation
		if err := rows.Scan(&r.kind, &r.name, &r.oid, &r.held); err != nil {
			rows.Close()
			return false, fmt.Errorf("list the relations to size: %w", err)
		}
		relations = append(relations, r)
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("list the relations to size: %w", err)
	}
	var names []*dbSizeName
	byName := map[[2]string]*dbSizeName{}
	for _, r := range relations {
		n := byName[[2]string{r.kind, r.name}]
		if n == nil {
			n = &dbSizeName{kind: r.kind, name: r.name}
			byName[[2]string{r.kind, r.name}] = n
			names = append(names, n)
		}
		if r.held {
			n.skipped = true
			continue
		}
		var bytes *int64
		err := conn.QueryRow(ctx, dbSizeStatements[r.kind], r.oid).Scan(&bytes)
		switch {
		case err == nil:
			if bytes != nil {
				n.bytes += *bytes
				n.sized = true
			}
		case ctx.Err() == nil && endedAtATimeout(err):
			n.skipped = true
		default:
			return false, fmt.Errorf("size %s %s: %w", r.kind, r.name, err)
		}
	}
	previous := s.latest.Load()
	read := dbSizes{}
	if previous != nil {
		read.readAt = previous.readAt
	}
	complete := true
	var skipped, unsized []string
	for _, n := range names {
		bytes := n.bytes
		switch {
		case n.skipped:
			skipped = append(skipped, n.kind+" "+n.name)
			last := previous.size(n.kind, n.name)
			if last == nil {
				complete = false
				unsized = append(unsized, n.kind+" "+n.name)
				continue
			}
			bytes = *last
		case !n.sized:
			continue
		}
		sample := metrics.GaugeSample{Labels: [][2]string{{n.kind, n.name}}, Value: bytes}
		if n.kind == "table" {
			read.tables = append(read.tables, sample)
		} else {
			read.indexes = append(read.indexes, sample)
		}
	}
	if complete {
		read.readAt = &startedAt
	}
	s.latest.Store(&read)
	if len(skipped) > 0 {
		slog.Warn("dispatch: the size read skipped what a lock held, and serves the last size read of each",
			"skipped", skipped, "never_sized", unsized)
	}
	return complete, nil
}

func endedAtATimeout(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled)
}
