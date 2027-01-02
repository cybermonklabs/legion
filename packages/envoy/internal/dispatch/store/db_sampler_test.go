package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	databaseSeries = []string{DBXidNextMetric, DBXidAgeMetric, DBWALBytesMetric, DBSampledAtMetric}
	samplerSeries  = append(slices.Clone(databaseSeries), CIOldestUnreadHeadMetric)
)

func sampledSeries(t *testing.T, registry *metrics.Registry, names ...string) map[string]int64 {
	t.Helper()
	if len(names) == 0 {
		names = samplerSeries
	}
	values := map[string]int64{}
	for line := range strings.Lines(string(registry.Text(names...))) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			t.Fatalf("the scrape holds the line %q, which is no sample", line)
		}
		number, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the sample %q holds no whole number: %v", line, err)
		}
		values[name] = number
	}
	return values
}

// The oldest unread head comes from the read of the CI receipts, and is not served while event-fed CI
// does not serve. While that read fails, the database series go on, and the oldest unread head keeps
// its last value until it is older than three minutes and is then served no more, never as 0.
func TestTheOldestUnreadHeadComesFromTheCIReceiptsOnceTheyServe(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	registry := metrics.New()
	var answer CIReceipts
	var failure error
	sampler := NewDBSampler(db.Pool, registry, DBSampleInterval,
		func(context.Context, *Pool) (CIReceipts, error) { return answer, failure })
	samplerClock := clocktest.New(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC))
	sampler.clock = samplerClock
	readAt := samplerClock.Now()
	receivedAgo := func(ago time.Duration) *time.Time { at := readAt.Add(-ago); return &at }
	serves := func(when string, want int64, served bool) {
		t.Helper()
		if err := sampler.sample(t.Context()); err != nil {
			t.Fatalf("%s: sample: %v", when, err)
		}
		got := sampledSeries(t, registry)
		if age, ok := got[CIOldestUnreadHeadMetric]; ok != served || age/60 != want/60 {
			t.Errorf("%s: %s is %d (served %t), want %d (served %t)", when, CIOldestUnreadHeadMetric, age, ok, want, served)
		}
		if _, ok := got[DBXidNextMetric]; !ok {
			t.Errorf("%s: %s is not served", when, DBXidNextMetric)
		}
	}
	read := func(receipts CIReceipts) {
		t.Helper()
		answer, failure = receipts, nil
		if err := sampler.sampleCIReceipts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	readFails := func() {
		t.Helper()
		failure = errors.New("the read failed")
		if err := sampler.sampleCIReceipts(t.Context()); err == nil {
			t.Fatal("the sampler took a failed read of the receipts")
		}
	}

	serves("before the first read of the receipts", 0, false)
	readFails()
	serves("while no read of the receipts was good", 0, false)
	read(CIReceipts{})
	serves("while event-fed CI does not serve", 0, false)
	read(CIReceipts{Serving: true, ReadAt: readAt, Oldest: receivedAgo(time.Hour), SetAside: 5})
	serves("once event-fed CI serves", 3600, true)
	if aside := sampledSeries(t, registry, CIReceiptsSetAsideMetric)[CIReceiptsSetAsideMetric]; aside != 5 {
		t.Errorf("%s is %d, want 5", CIReceiptsSetAsideMetric, aside)
	}
	read(CIReceipts{Serving: true, ReadAt: readAt})
	serves("with no receipt awaited", 0, true)

	read(CIReceipts{Serving: true, ReadAt: readAt, Oldest: receivedAgo(2 * time.Hour)})
	readFails()
	serves("after a failed read", 7200, true)
	samplerClock.Advance(dbSampleStale)
	serves("three minutes after the last good read", 7200, true)
	samplerClock.Advance(time.Second)
	serves("past three minutes after the last good read", 0, false)
	if _, ok := sampledSeries(t, registry, CIReceiptsSetAsideMetric)[CIReceiptsSetAsideMetric]; ok {
		t.Errorf("%s is served past three minutes after the last good read", CIReceiptsSetAsideMetric)
	}
}

func TestAHungReadOfTheCIReceiptsHoldsBackNoDatabaseSeries(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	registry := metrics.New()
	hung := make(chan struct{})
	var once sync.Once
	sampler := NewDBSampler(db.Pool, registry, 10*time.Millisecond, func(ctx context.Context, _ *Pool) (CIReceipts, error) {
		once.Do(func() { close(hung) })
		<-ctx.Done()
		return CIReceipts{}, ctx.Err()
	})
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); sampler.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	<-hung
	next := func() int64 { return sampledSeries(t, registry, DBXidNextMetric)[DBXidNextMetric] }
	testwait.Until(t, "a first read of the transaction id", func() (int64, bool) { return next(), next() > 0 })
	first := next()
	testwait.Until(t, "a later read of the transaction id", func() (int64, bool) { return next(), next() > first })
}
