package store

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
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
	dbSampleTimeout = 5 * time.Second
	dbSampleStale   = 3 * time.Minute
	ciOwedFresh     = 15 * time.Minute
)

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

type dbSample struct {
	takenAt     time.Time
	xidNext     int64
	xidAge      int64
	walBytes    int64
	sampledAt   time.Time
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
	loaded   func()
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
	runReads(ctx, s.clock, s.interval, readRetry, "dispatch: the database sampler read nothing", func(ctx context.Context) (bool, error) {
		err := s.sample(ctx)
		return err == nil, err
	})
}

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

func (s *DBSampler) database() ([]int64, bool) {
	read := s.current()
	if read == nil {
		return nil, false
	}
	return []int64{read.xidNext, read.xidAge, read.walBytes, read.sampledAt.Unix()}, true
}

func (s *DBSampler) owed() *dbSample {
	read := s.current()
	if read == nil || read.owedReadAt == nil || read.owedUndated == nil || read.sampledAt.Sub(*read.owedReadAt) > ciOwedFresh {
		return nil
	}
	return read
}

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

func (s *DBSampler) unreadUndatedHeads() (int64, bool) {
	read := s.owed()
	if read == nil {
		return 0, false
	}
	return *read.owedUndated, true
}
