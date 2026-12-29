package store

import (
	"context"
	"fmt"
	"sync"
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
	CIReceiptsSetAsideMetric   = "envoy_dispatch_ci_receipts_set_aside"
)

const DBSampleInterval = time.Minute

const (
	dbSampleTimeout   = 5 * time.Second
	dbSampleStale     = 3 * time.Minute
	ciReceiptsTimeout = 30 * time.Second
	ciOwedFresh       = 15 * time.Minute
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

// CIReceipts is one read of the receipts of CI messages that the event-fed record does not hold
// yet (cievents.ReadCIReceipts).
type CIReceipts struct {
	// Serving is whether event-fed CI serves. The other fields are read only where it does.
	Serving bool
	ReadAt  time.Time
	// Oldest is when the oldest receipt that Dispatch still tries to cover was stored, nil where none waits.
	Oldest *time.Time
	// SetAside counts the receipts that nothing will cover.
	SetAside int64
}

type ciReceiptsSample struct {
	CIReceipts
	takenAt time.Time
}

// DBSampler reads the database every interval, on the shared pool, and serves what the last read
// found. One runs in every process, and every process serves the same cluster-wide values, so a
// reader takes each boundary's max over the processes, never their sum.
//
// DBXidNextMetric, DBXidAgeMetric, DBWALBytesMetric and DBSampledAtMetric are one group, written
// from one read (metrics.Registry.NewGaugeGroupFunc), so a scrape never pairs one read's id
// with another's time. While event-fed CI serves, CIOldestUnreadHeadMetric is the age of the oldest
// receipt that Dispatch still awaits, 0 where it awaits none, and CIReceiptsSetAsideMetric counts
// those that nothing will cover, both from the last read of CIReceipts. Otherwise
// CIReceiptsSetAsideMetric is not served, and CIOldestUnreadHeadMetric comes from the newest CI
// reconcile pass that read its heads in the ciOwedFresh before the read: the read's time less the
// oldest dated head it owed, 0 where it owed none, and nothing where it owed only undated heads,
// whose age is not known. CIUnreadUndatedHeadsMetric counts that pass's undated heads. None of the
// seven is served before the first read it comes from, nor once the last is older than
// dbSampleStale.
type DBSampler struct {
	pool     *Pool
	interval time.Duration
	clock    clock.Clock
	latest   atomic.Pointer[dbSample]
	receipts atomic.Pointer[ciReceiptsSample]
	loaded   func()

	// CIReceipts reads what CIOldestUnreadHeadMetric serves while event-fed CI does, when no CI
	// reconcile pass runs. Set it before Run. It has a loop of its own, so a slow or failed read
	// of it holds back no other series.
	CIReceipts func(context.Context, *Pool) (CIReceipts, error)
}

// NewDBSampler registers the sampler's seven series on registry and answers the sampler, which
// reads nothing until Run.
func NewDBSampler(pool *Pool, registry *metrics.Registry, interval time.Duration) *DBSampler {
	s := &DBSampler{pool: pool, interval: interval, clock: clock.Real()}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: DBXidNextMetric, Help: "The transaction id the sampler's own read was assigned: the cluster's next id when it read"},
		{Name: DBXidAgeMetric, Help: "The age of the database's frozen transaction id (age(datfrozenxid)) at the sampler's read"},
		{Name: DBWALBytesMetric, Help: "The WAL position at the sampler's read, in bytes from the start of the WAL"},
		{Name: DBSampledAtMetric, Help: "The Unix time of the sampler's read on the database's clock, which the other database series were read at"},
	}, s.database)
	registry.NewOptionalGaugeFunc(CIOldestUnreadHeadMetric,
		"While event-fed CI serves, seconds since Dispatch stored the oldest receipt of a CI message that it still awaits, 0 where it awaits none; otherwise, seconds since the event of the oldest pull request head the last CI reconcile pass that read its heads owed a CI read, 0 where it owed none",
		s.oldestUnreadHead)
	registry.NewOptionalGaugeFunc(CIUnreadUndatedHeadsMetric,
		"Pull request heads with no event time the last CI reconcile pass that read its heads owed a CI read; no sample once that pass is more than 15 minutes old, as while event-fed CI serves, when no pass runs",
		s.unreadUndatedHeads)
	registry.NewOptionalGaugeFunc(CIReceiptsSetAsideMetric,
		"Receipts of CI messages that the event-fed record lacks and that no delivery and no repair will bring: the oldest unread head leaves them out",
		s.receiptsSetAside)
	return s
}

// Run reads at once and then every interval until ctx ends, through runReads: a read that fails is
// logged at WARN, leaves the last read in place, which the sampler stops serving once it is older
// than dbSampleStale, and is read again after min(readRetry, interval). DBSampledAtMetric is the
// time of its last complete read.
func (s *DBSampler) Run(ctx context.Context) {
	var receipts sync.WaitGroup
	defer receipts.Wait()
	if s.CIReceipts != nil {
		receipts.Go(func() {
			runReads(ctx, s.clock, s.interval, readRetry, "dispatch: the database sampler read no CI receipts", func(ctx context.Context) (bool, error) {
				err := s.sampleCIReceipts(ctx)
				return err == nil, err
			})
		})
	}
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

func (s *DBSampler) sampleCIReceipts(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ciReceiptsTimeout)
	defer cancel()
	read, err := s.CIReceipts(ctx, s.pool)
	if err != nil {
		return fmt.Errorf("read the CI receipts: %w", err)
	}
	s.receipts.Store(&ciReceiptsSample{CIReceipts: read, takenAt: s.clock.Now()})
	return nil
}

// eventCI answers the last read of the CI receipts, and whether event-fed CI served at it. The read
// is nil once it is older than dbSampleStale.
func (s *DBSampler) eventCI() (read *ciReceiptsSample, serving bool) {
	read = s.receipts.Load()
	if read == nil || !read.Serving {
		return nil, false
	}
	if s.clock.Now().Sub(read.takenAt) > dbSampleStale {
		return nil, true
	}
	return read, true
}

func (s *DBSampler) receiptsSetAside() (int64, bool) {
	read, _ := s.eventCI()
	if read == nil {
		return 0, false
	}
	return read.SetAside, true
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

func (s *DBSampler) database() [][]metrics.GaugeSample {
	read := s.current()
	if read == nil {
		return nil
	}
	return [][]metrics.GaugeSample{
		{{Value: read.xidNext}}, {{Value: read.xidAge}}, {{Value: read.walBytes}}, {{Value: read.sampledAt.Unix()}},
	}
}

func (s *DBSampler) owed() *dbSample {
	read := s.current()
	if read == nil || read.owedReadAt == nil || read.owedUndated == nil || read.sampledAt.Sub(*read.owedReadAt) > ciOwedFresh {
		return nil
	}
	return read
}

func (s *DBSampler) oldestUnreadHead() (int64, bool) {
	if receipts, serving := s.eventCI(); serving {
		switch {
		case receipts == nil:
			return 0, false
		case receipts.Oldest == nil:
			return 0, true
		default:
			return int64(receipts.ReadAt.Sub(*receipts.Oldest) / time.Second), true
		}
	}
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
