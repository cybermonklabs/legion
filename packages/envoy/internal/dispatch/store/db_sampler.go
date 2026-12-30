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
	DBXidNextMetric          = "envoy_dispatch_db_xid_next"
	DBXidAgeMetric           = "envoy_dispatch_db_xid_age"
	DBWALBytesMetric         = "envoy_dispatch_db_wal_bytes"
	DBSampledAtMetric        = "envoy_dispatch_db_sampled_at_seconds"
	CIOldestUnreadHeadMetric = "envoy_dispatch_ci_oldest_unread_head_seconds"
	CIReceiptsSetAsideMetric = "envoy_dispatch_ci_receipts_set_aside"
)

const DBSampleInterval = time.Minute

const (
	dbSampleTimeout   = 5 * time.Second
	dbSampleStale     = 3 * time.Minute
	ciReceiptsTimeout = 30 * time.Second
)

const dbSampleQuery = `
	select pg_current_xact_id()::text::bigint, age(d.datfrozenxid), pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint,
	       clock_timestamp()
	from pg_database d
	where d.datname = current_database()`

type dbSample struct {
	takenAt   time.Time
	xidNext   int64
	xidAge    int64
	walBytes  int64
	sampledAt time.Time
}

// CIReceipts is one read of the receipts of CI messages that the event-fed record does not hold
// yet (cievents.ReadCIReceipts). Serving is whether event-fed CI serves, and the other fields are
// read only where it does: Oldest is when the stream stored the oldest receipt that Dispatch still
// tries to cover, nil where none waits, and SetAside counts the receipts that nothing will cover, up
// to 100,000.
type CIReceipts struct {
	Serving  bool
	ReadAt   time.Time
	Oldest   *time.Time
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
// with another's time. The two CI series are another. While event-fed CI serves,
// CIOldestUnreadHeadMetric is the age of the oldest receipt that Dispatch still awaits, 0 where it
// awaits none, and CIReceiptsSetAsideMetric counts those that nothing will cover, both from the last
// read of the CI receipts. Neither is served where that read finds that event-fed CI does not serve.
// None of the six is served before the first read it comes from, nor once the last is older than
// dbSampleStale.
type DBSampler struct {
	pool     *Pool
	interval time.Duration
	clock    clock.Clock
	latest   atomic.Pointer[dbSample]
	receipts atomic.Pointer[ciReceiptsSample]
	loaded   func()

	ciReceipts func(context.Context, *Pool) (CIReceipts, error)
}

// NewDBSampler registers the sampler's six series on registry and answers the sampler, which
// reads nothing until Run. ciReceipts reads what the two CI series serve; with none, neither is
// served. It has a loop of its own, so a slow or failed read of it holds back no other series.
func NewDBSampler(
	pool *Pool, registry *metrics.Registry, interval time.Duration,
	ciReceipts func(context.Context, *Pool) (CIReceipts, error),
) *DBSampler {
	s := &DBSampler{pool: pool, interval: interval, clock: clock.Real(), ciReceipts: ciReceipts}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: DBXidNextMetric, Help: "The transaction id the sampler's own read was assigned: the cluster's next id when it read"},
		{Name: DBXidAgeMetric, Help: "The age of the database's frozen transaction id (age(datfrozenxid)) at the sampler's read"},
		{Name: DBWALBytesMetric, Help: "The WAL position at the sampler's read, in bytes from the start of the WAL"},
		{Name: DBSampledAtMetric, Help: "The Unix time of the sampler's read on the database's clock, which the other database series were read at"},
	}, s.database)
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: CIOldestUnreadHeadMetric, Help: "While event-fed CI serves, seconds since the stream stored the oldest receipt of a CI message that Dispatch still awaits, 0 where it awaits none"},
		{Name: CIReceiptsSetAsideMetric, Help: "Receipts of CI messages that the event-fed record lacks and that no delivery and no repair will bring, up to 100000, which means that many or more: the oldest unread head leaves them out"},
	}, s.ciSeries)
	return s
}

// Run reads at once and then every interval until ctx ends, through runReads: a read that fails is
// logged at WARN, leaves the last read in place, which the sampler stops serving once it is older
// than dbSampleStale, and is read again after min(readRetry, interval). DBSampledAtMetric is the
// time of its last complete read.
func (s *DBSampler) Run(ctx context.Context) {
	var receipts sync.WaitGroup
	defer receipts.Wait()
	if s.ciReceipts != nil {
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
	if err := tx.QueryRow(ctx, dbSampleQuery).Scan(&read.xidNext, &read.xidAge, &read.walBytes, &read.sampledAt); err != nil {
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
	read, err := s.ciReceipts(ctx, s.pool)
	if err != nil {
		return fmt.Errorf("read the CI receipts: %w", err)
	}
	s.receipts.Store(&ciReceiptsSample{CIReceipts: read, takenAt: s.clock.Now()})
	return nil
}

func (s *DBSampler) database() [][]metrics.GaugeSample {
	read := s.latest.Load()
	if s.loaded != nil {
		s.loaded()
	}
	if read == nil || s.clock.Now().Sub(read.takenAt) > dbSampleStale {
		return nil
	}
	return [][]metrics.GaugeSample{
		{{Value: read.xidNext}}, {{Value: read.xidAge}}, {{Value: read.walBytes}}, {{Value: read.sampledAt.Unix()}},
	}
}

func (s *DBSampler) ciSeries() [][]metrics.GaugeSample {
	receipts := s.receipts.Load()
	if receipts == nil || !receipts.Serving || s.clock.Now().Sub(receipts.takenAt) > dbSampleStale {
		return nil
	}
	return [][]metrics.GaugeSample{ageSample(receipts.ReadAt, receipts.Oldest), {{Value: receipts.SetAside}}}
}

func ageSample(at time.Time, oldest *time.Time) []metrics.GaugeSample {
	if oldest == nil {
		return []metrics.GaugeSample{{Value: 0}}
	}
	return []metrics.GaugeSample{{Value: int64(at.Sub(*oldest) / time.Second)}}
}
