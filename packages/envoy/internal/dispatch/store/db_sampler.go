package store

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series of the database sampler (DBSampler).
const (
	DBXidNextMetric            = "envoy_dispatch_db_xid_next"
	DBXidAgeMetric             = "envoy_dispatch_db_xid_age"
	DBWALBytesMetric           = "envoy_dispatch_db_wal_bytes"
	DBSampledAtMetric          = "envoy_dispatch_db_sampled_at_seconds"
	CIOldestUnreadHeadMetric   = "envoy_dispatch_ci_oldest_unread_head_seconds"
	CIUnreadUndatedHeadsMetric = "envoy_dispatch_ci_unread_undated_heads"
)

// DBSampleInterval is how often each process's database sampler reads. Each read is assigned a
// transaction id of the cluster's own, so every process adds 60 ids an hour to the hourly count of
// DBXidNextMetric.
const DBSampleInterval = time.Minute

const (
	// dbSampleTimeout bounds one read, its wait for a connection of the shared pool included.
	dbSampleTimeout = 5 * time.Second
	// dbSampleStale is how old the last read may be, on the process's clock, before the sampler
	// serves nothing: past it the interval is not measured, which reads as absent, not as the value
	// of a read long gone.
	dbSampleStale = 3 * time.Minute
	// ciOwedFresh is how long before a read the newest CI reconcile pass that read its heads may
	// have read them for the two CI series to serve it: three of the pass's five-minute intervals.
	ciOwedFresh = 15 * time.Minute
)

// dbSampleQuery is the sampler's one statement, which assigns its transaction one id
// (pg_current_xact_id): the next id of the whole cluster at that moment, which counts an id in the
// hour it was assigned whether or not its transaction has completed, where
// pg_snapshot_xmax(pg_current_snapshot()) stays below an id still open and would count it in a
// later hour. Beside it: the age of the database's frozen id, the WAL position as bytes from the
// start, the database's clock as it reads, and the three columns of the newest ci_reconcile_passes
// row whose pass read its heads (cireconcile's updatePass), none where no row has.
const dbSampleQuery = `
	select pg_current_xact_id()::text::bigint, age(d.datfrozenxid), pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint,
	       clock_timestamp(), p.owed_read_at, p.oldest_owed_event_at, p.owed_undated
	from pg_database d
	left join lateral (
		select owed_read_at, oldest_owed_event_at, owed_undated from ci_reconcile_passes
		where owed_read_at is not null
		order by owed_read_at desc
		limit 1) p on true
	where d.datname = current_database()`

// dbSample is one read of the sampler, never changed once it is swapped in, so a scrape that loads
// it once serves every value from the same read.
type dbSample struct {
	// takenAt is when the read was swapped in, on the sampler's clock: how old it is.
	takenAt  time.Time
	xidNext  int64
	xidAge   int64
	walBytes int64
	// sampledAt is the database's clock in the read's statement.
	sampledAt time.Time
	// owedReadAt, oldestOwed and owedUndated are the newest pass row's that read its heads, all nil
	// where no row has.
	owedReadAt  *time.Time
	oldestOwed  *time.Time
	owedUndated *int64
}

// DBSampler reads the database every interval, on the shared pool, and serves what the last read
// found. One runs in every process, and every process serves the same cluster-wide values, so a
// reader takes each boundary's max over the processes, never their sum.
//
// DBXidNextMetric, DBXidAgeMetric, DBWALBytesMetric and DBSampledAtMetric are one group, written
// from one read (metrics.Registry.NewOptionalGaugeGroupFunc), so a scrape never pairs one read's id
// with another's time. CIOldestUnreadHeadMetric and CIUnreadUndatedHeadsMetric serve the newest CI
// reconcile pass that read its heads in the ciOwedFresh before the read: the read's time less the
// oldest dated head it owed, 0 where it owed none, and nothing where it owed only undated heads,
// whose age is not known, beside the count of those undated heads. None of the six is served
// before the first read, nor once the last is older than dbSampleStale.
type DBSampler struct {
	pool     *Pool
	interval time.Duration
	clock    clock.Clock
	latest   atomic.Pointer[dbSample]
	// loaded runs after each load of latest where a test sets it, so the test can swap a new read in
	// while a scrape writes the values of the one it loaded.
	loaded func()
}

// NewDBSampler registers the sampler's six series on registry and answers the sampler, which
// reads nothing until Run.
func NewDBSampler(pool *Pool, registry *metrics.Registry, interval time.Duration) *DBSampler {
	s := &DBSampler{pool: pool, interval: interval, clock: clock.Real()}
	registry.NewOptionalGaugeGroupFunc(
		[]string{DBXidNextMetric, DBXidAgeMetric, DBWALBytesMetric, DBSampledAtMetric},
		[]string{
			"The transaction id the sampler's own read was assigned: the cluster's next id when it read",
			"The age of the database's frozen transaction id (age(datfrozenxid)) at the sampler's read",
			"The WAL position at the sampler's read, in bytes from the start of the WAL",
			"The Unix time of the sampler's read on the database's clock, which the other database series were read at",
		},
		s.database)
	registry.NewOptionalGaugeFunc(CIOldestUnreadHeadMetric,
		"Seconds since the event of the oldest pull request head the last CI reconcile pass that read its heads owed a CI read, 0 where it owed none",
		s.oldestUnreadHead)
	registry.NewOptionalGaugeFunc(CIUnreadUndatedHeadsMetric,
		"Pull request heads with no event time the last CI reconcile pass that read its heads owed a CI read",
		s.unreadUndatedHeads)
	return s
}

// Run reads at once and then every interval until ctx ends, through runReads: a read that fails is
// logged at WARN, leaves the last read in place, which the sampler stops serving once it is older
// than dbSampleStale, and is read again after min(readRetry, interval). DBSampledAtMetric is the
// time of its last complete read.
func (s *DBSampler) Run(ctx context.Context) {
	runReads(ctx, s.clock, s.interval, "dispatch: the database sampler read nothing", func(ctx context.Context) (bool, error) {
		err := s.sample(ctx)
		return err == nil, err
	})
}

// sample reads the database once, in a read-only transaction of the one statement dbSampleQuery
// bounded at dbSampleTimeout, and swaps the read in.
func (s *DBSampler) sample(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dbSampleTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the database sample: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var read dbSample
	if err := tx.QueryRow(ctx, dbSampleQuery).Scan(&read.xidNext, &read.xidAge, &read.walBytes, &read.sampledAt,
		&read.owedReadAt, &read.oldestOwed, &read.owedUndated); err != nil {
		return fmt.Errorf("read the database sample: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the database sample: %w", err)
	}
	read.takenAt = s.clock.Now()
	s.latest.Store(&read)
	return nil
}

// current is the read the series serve: the last one, nil before the first and once it is older
// than dbSampleStale.
func (s *DBSampler) current() *dbSample {
	read := s.latest.Load()
	if s.loaded != nil {
		s.loaded()
	}
	if read == nil || s.clock.Now().Sub(read.takenAt) > dbSampleStale {
		return nil
	}
	return read
}

// database is the group of the four database series, from one read.
func (s *DBSampler) database() ([]int64, bool) {
	read := s.current()
	if read == nil {
		return nil, false
	}
	return []int64{read.xidNext, read.xidAge, read.walBytes, read.sampledAt.Unix()}, true
}

// owed is the current read where it holds a CI reconcile pass that read its heads in the
// ciOwedFresh before it, and nil otherwise: a pass that ended before it read is not measured, and
// the newest that did read stands until it is older than that.
func (s *DBSampler) owed() *dbSample {
	read := s.current()
	if read == nil || read.owedReadAt == nil || read.owedUndated == nil || read.sampledAt.Sub(*read.owedReadAt) > ciOwedFresh {
		return nil
	}
	return read
}

// oldestUnreadHead is CIOldestUnreadHeadMetric: the read's time less the oldest dated head owed, in
// whole seconds; 0 where no head was owed; and nothing where only undated heads were.
func (s *DBSampler) oldestUnreadHead() (int64, bool) {
	read := s.owed()
	switch {
	case read == nil:
		return 0, false
	case read.oldestOwed != nil:
		return int64(read.sampledAt.Sub(*read.oldestOwed) / time.Second), true
	case *read.owedUndated == 0:
		return 0, true
	default:
		return 0, false
	}
}

// unreadUndatedHeads is CIUnreadUndatedHeadsMetric: how many undated heads were owed.
func (s *DBSampler) unreadUndatedHeads() (int64, bool) {
	read := s.owed()
	if read == nil {
		return 0, false
	}
	return *read.owedUndated, true
}
