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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var (
	databaseSeries = []string{DBXidNextMetric, DBXidAgeMetric, DBWALBytesMetric, DBSampledAtMetric}
	samplerSeries  = append(slices.Clone(databaseSeries), CIOldestUnreadHeadMetric, CIUnreadUndatedHeadsMetric)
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

// The sampler's one read assigns it the cluster's next transaction id, and its scrape serves that
// read: between two reads 50 committed writes and the second read's own id raise the id by 51 at
// least, and by no more than two reads of pg_current_xact_id() of the test's own around the pair,
// since other test binaries share the server's ids; the WAL moves; the frozen id's age lies between
// the database's own just before and just after the read; the read's time is the database's clock
// between the test's reads of it just before and just after. A writer assigned its id before a read
// and still open counts at that read, below its id, so the next read's rise does not count it
// again. A scrape during which a new read is swapped in serves every database series from the read
// it loaded. None of the four is served before the first read nor once the last is older than three
// minutes on the sampler's clock.
func TestDatabaseSamplerReadsXidsWalAndAge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	registry := metrics.New()
	sampler := NewDBSampler(db.Pool, registry, DBSampleInterval, nil)
	samplerClock := clocktest.New(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC))
	sampler.clock = samplerClock
	if got := sampledSeries(t, registry); len(got) != 0 {
		t.Fatalf("before its first read the sampler serves %v, want nothing", got)
	}

	currentXid := func() int64 {
		t.Helper()
		var id int64
		if err := db.Pool.QueryRow(ctx, `select pg_current_xact_id()::text::bigint`).Scan(&id); err != nil {
			t.Fatalf("read pg_current_xact_id(): %v", err)
		}
		return id
	}
	databaseClock := func() time.Time {
		t.Helper()
		var at time.Time
		if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return at
	}
	databaseAge := func() int64 {
		t.Helper()
		var age int64
		if err := db.Pool.QueryRow(ctx, `select age(datfrozenxid) from pg_database where datname = current_database()`).Scan(&age); err != nil {
			t.Fatalf("read the database's frozen id age: %v", err)
		}
		return age
	}
	sample := func() *dbSample {
		t.Helper()
		if err := sampler.sample(ctx); err != nil {
			t.Fatalf("sample: %v", err)
		}
		return sampler.latest.Load()
	}

	floor := currentXid()
	first := sample()
	if _, err := db.Pool.Exec(ctx, `create table sampler_writes (n integer)`); err != nil {
		t.Fatalf("make a table to write: %v", err)
	}
	for n := range 50 {
		if _, err := db.Pool.Exec(ctx, `insert into sampler_writes values ($1)`, n); err != nil {
			t.Fatalf("write %d: %v", n, err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `set synchronous_commit = on; insert into sampler_writes values (-1)`); err != nil {
		t.Fatalf("write out the writes' WAL: %v", err)
	}
	youngest, before := databaseAge(), databaseClock()
	second := sample()
	after, oldest := databaseClock(), databaseAge()
	ceiling := currentXid()
	if rise := second.xidNext - first.xidNext; rise < 51 || rise > ceiling-floor {
		t.Errorf("xid_next rose by %d over 50 committed writes, want at least 51 and at most %d, the rise of the test's own reads around the two", rise, ceiling-floor)
	}
	if second.walBytes <= first.walBytes {
		t.Errorf("wal_bytes went from %d to %d over 50 committed writes, want a rise", first.walBytes, second.walBytes)
	}
	if second.xidAge < youngest || second.xidAge > oldest {
		t.Errorf("xid_age is %d, want between %d and %d, the database's own age just before and just after the read", second.xidAge, youngest, oldest)
	}
	if second.sampledAt.Before(before) || second.sampledAt.After(after) {
		t.Errorf("the read's time is %s, want the database's clock between %s and %s", second.sampledAt, before, after)
	}
	served := sampledSeries(t, registry)
	for name, want := range map[string]int64{DBXidNextMetric: second.xidNext, DBXidAgeMetric: second.xidAge,
		DBWALBytesMetric: second.walBytes, DBSampledAtMetric: second.sampledAt.Unix()} {
		if got, ok := served[name]; !ok || got != want {
			t.Errorf("the scrape after the second read serves %s %d (%v), want %d", name, got, ok, want)
		}
	}
	if at := served[DBSampledAtMetric]; at < before.Unix() || at > after.Unix() {
		t.Errorf("the scrape serves %s %d, want a Unix time between %d and %d", DBSampledAtMetric, at, before.Unix(), after.Unix())
	}

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	var writerID int64
	if err := writer.QueryRow(ctx, `insert into sampler_writes values (50) returning pg_current_xact_id()::text::bigint`).Scan(&writerID); err != nil {
		t.Fatalf("the writer's write: %v", err)
	}
	held := sample()
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	next := sample()
	if held.xidNext <= writerID {
		t.Errorf("the read while a writer of id %d was open serves xid_next %d, want above the writer's id: an id assigned before a read counts at that read", writerID, held.xidNext)
	}
	if next.xidNext <= held.xidNext {
		t.Errorf("the read after the writer committed serves xid_next %d, want above the read before it, %d", next.xidNext, held.xidNext)
	}

	loaded := sample()
	var swapped dbSample
	var once sync.Once
	sampler.loaded = func() {
		once.Do(func() {
			swapped = *loaded
			swapped.xidNext += 1000
			swapped.sampledAt = loaded.sampledAt.Add(time.Hour)
			swapped.takenAt = samplerClock.Now()
			sampler.latest.Store(&swapped)
		})
	}
	during := sampledSeries(t, registry, databaseSeries...)
	sampler.loaded = nil
	if sampler.latest.Load() != &swapped {
		t.Fatal("no read was swapped in during the scrape")
	}
	if during[DBXidNextMetric] != loaded.xidNext || during[DBSampledAtMetric] != loaded.sampledAt.Unix() {
		t.Errorf("the scrape a new read was swapped in during serves xid_next %d with sampled_at %d, want both of the read it loaded, %d and %d",
			during[DBXidNextMetric], during[DBSampledAtMetric], loaded.xidNext, loaded.sampledAt.Unix())
	}

	sample()
	samplerClock.Advance(dbSampleStale)
	if got := sampledSeries(t, registry); len(got) < 4 {
		t.Errorf("three minutes after the last read the sampler serves %v, want the four database series still", got)
	}
	samplerClock.Advance(time.Second)
	if got := sampledSeries(t, registry); len(got) != 0 {
		t.Errorf("past three minutes after the last read the sampler serves %v, want nothing", got)
	}
}

// The two CI series serve the newest ci_reconcile_passes row whose pass read its heads, read in the
// 15 minutes before the sampler's read: the read's time less the oldest dated head owed, 0 where
// none was owed, and no age where only undated heads were owed, beside the count of those undated
// heads; a newer pass that ended before it read is passed over, and where the newest that read is
// older than 15 minutes, or none read, neither series is served.
func TestTheCIReconcileSeriesFollowTheNewestPassThatReadItsHeads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	registry := metrics.New()
	sampler := NewDBSampler(db.Pool, registry, DBSampleInterval, nil)
	const instance = "00000000-0000-4000-8000-000000000001"
	type served struct {
		ageFrom, ageTo int64
		aged, counted  bool
		undated        int64
	}
	for _, row := range []struct {
		name   string
		passes string
		want   served
	}{
		{"no pass read its heads", `(null, null, null)`, served{}},
		{"an owed head 40 minutes old", `(1, 40, 0)`, served{ageFrom: 2400, ageTo: 2460, aged: true, counted: true}},
		{"none owed", `(1, null, 0)`, served{aged: true, counted: true}},
		{"only undated heads owed", `(1, null, 2)`, served{counted: true, undated: 2}},
		{"an undated head owed beside a dated one", `(1, 40, 1)`, served{ageFrom: 2400, ageTo: 2460, aged: true, counted: true, undated: 1}},
		{"the newest pass ended before it read", `(2, 30, 0), (null, null, null)`, served{ageFrom: 1800, ageTo: 1860, aged: true, counted: true}},
		{"the newest pass that read did so 14 minutes before", `(14, 30, 0)`, served{ageFrom: 1800, ageTo: 1860, aged: true, counted: true}},
		{"the newest pass that read did so 16 minutes before", `(16, 30, 0), (null, null, null)`, served{}},
	} {
		if _, err := db.Pool.Exec(ctx, `delete from ci_reconcile_passes`); err != nil {
			t.Fatalf("%s: empty the pass rows: %v", row.name, err)
		}
		if _, err := db.Pool.Exec(ctx, `
			insert into ci_reconcile_passes (instance, started_at, ended_at, outcome, owed_read_at, oldest_owed_event_at, owed_undated)
			select $1, now() - make_interval(mins => coalesce(read_ago::int, 0)), now() - make_interval(mins => coalesce(read_ago::int, 0)), 'complete',
			       now() - make_interval(mins => read_ago::int), now() - make_interval(mins => event_ago::int), undated::int
			from (values `+row.passes+`) as p(read_ago, event_ago, undated)`, instance); err != nil {
			t.Fatalf("%s: store the pass rows: %v", row.name, err)
		}
		if err := sampler.sample(ctx); err != nil {
			t.Fatalf("%s: sample: %v", row.name, err)
		}
		got := sampledSeries(t, registry)
		age, aged := got[CIOldestUnreadHeadMetric]
		undated, counted := got[CIUnreadUndatedHeadsMetric]
		if aged != row.want.aged || (aged && (age < row.want.ageFrom || age > row.want.ageTo)) {
			t.Errorf("%s: %s is %d (served %v), want served %v within [%d, %d]", row.name, CIOldestUnreadHeadMetric, age, aged, row.want.aged, row.want.ageFrom, row.want.ageTo)
		}
		if counted != row.want.counted || undated != row.want.undated {
			t.Errorf("%s: %s is %d (served %v), want %d served %v", row.name, CIUnreadUndatedHeadsMetric, undated, counted, row.want.undated, row.want.counted)
		}
	}
}

// Once event-fed CI serves, the oldest unread head comes from the read of the CI receipts, and the
// passes' own reading, which the same series served before, no longer counts. While that read fails,
// the database series go on, and the oldest unread head keeps its last value until it is older than
// three minutes and is then served no more, never as 0 and never from the passes, also where the last
// good read, or none, says that event-fed CI does not serve: it can serve since.
func TestTheOldestUnreadHeadComesFromTheCIReceiptsOnceTheyServe(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	if _, err := db.Pool.Exec(t.Context(), `
		insert into ci_reconcile_passes (instance, started_at, ended_at, outcome, owed_read_at, oldest_owed_event_at, owed_undated)
		values (gen_random_uuid(), now(), now(), 'complete', now(), now() - interval '40 minutes', 0)`); err != nil {
		t.Fatal(err)
	}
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
	serves("while the reconcile passes serve", 2400, true)
	samplerClock.Advance(dbSampleStale)
	readFails()
	serves("three minutes after the last good read found that the passes serve", 2400, true)
	samplerClock.Advance(time.Second)
	serves("past three minutes after the last good read found that the passes serve", 0, false)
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
