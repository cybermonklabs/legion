package envoyload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// settleSource is a fake of the settle's reads: the run's own settle answers its fence, the work it
// left and its consumer read's error, and counts its reads; each other read answers the next of its
// scripted values, the last repeating, on the test's clock, and it counts the scrapes.
type settleSource struct {
	clock        *eventTestClock
	fence        SettleFence
	fenceErr     error
	work         SettleWork
	consumersErr error
	snapshots    []TapSnapshot
	scrapes      []SettleScrape
	scraped      int
	stopped      int
}

func nextScripted[T any](values *[]T) T {
	v := (*values)[0]
	if len(*values) > 1 {
		*values = (*values)[1:]
	}
	return v
}

func (s *settleSource) Workload(context.Context) (SettleWorkload, error) {
	s.stopped++
	return SettleWorkload{Fence: s.fence, Work: s.work, Consumers: s.consumersErr}, s.fenceErr
}

func (s *settleSource) TapSnapshot(context.Context) (TapSnapshot, error) {
	snapshot := nextScripted(&s.snapshots)
	snapshot.At = s.clock.Now()
	return snapshot, nil
}

func (s *settleSource) Scrape(context.Context) (SettleScrape, error) {
	s.scraped++
	scrape := nextScripted(&s.scrapes)
	scrape.StartedAt = s.clock.Now()
	_ = s.clock.Sleep(context.Background(), 100*time.Millisecond)
	scrape.CompletedAt = s.clock.Now()
	for i := range scrape.Census {
		scrape.Census[i].ScrapeStartedAt, scrape.Census[i].ScrapeCompletedAt = scrape.StartedAt, new(scrape.CompletedAt)
	}
	return scrape, nil
}

// settleCommitted is the committed census record the harness reads in these rows: U = 3 at the
// baseline of sequence 1 written at a moment of its own, frontier 40, nothing awaited.
func settleCommitted(at time.Time) CensusCommitted {
	return CensusCommitted{
		ReadAt: at, StreamIdentity: "stream-a", BucketIncarnation: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
		BaselineSequence: 1, BaselineWrittenAt: time.Date(2026, 12, 11, 9, 0, 1, 123456789, time.UTC),
		Frontier: 40, Awaited: []uint64{}, CommittedUncounted: 3, CommitRevision: 17, Nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
	}
}

// normalObservation is a normal build's scrape of instance serving U and the baseline of committed.
func normalObservation(instance string, committed CensusCommitted) CensusObservation {
	return CensusObservation{
		InstanceID: instance, Kind: CensusNormal,
		Uncounted:         presentSample(float64(committed.CommittedUncounted)),
		BaselineSequence:  presentSample(float64(committed.BaselineSequence)),
		BaselineTimestamp: presentSample(committed.BaselineTimestampSeconds()),
	}
}

// TestTheComparisonWaitsForTheRunToSettle holds the state table "Settle" (rows S1 to S5) on a
// fake clock, the S3 row of a listener whose uncounted total is behind the committed census
// record's, and the normal and tagged census rows: a normal build is judged by its scrape's U and
// baseline against the harness's own read of the committed record, with no control route, and a
// tagged build also by its control's incarnation, revision and nonce; the independent coverage of
// every stored sequence through the fence is required in both.
func TestTheComparisonWaitsForTheRunToSettle(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	flushed := TapSnapshot{Flushed: true, Relevant: 4}

	type fixture struct {
		clock  *eventTestClock
		source *settleSource
		settle *Settle
	}
	newFixture := func(census *SettleCensus) fixture {
		clock := &eventTestClock{at: t0}
		source := &settleSource{clock: clock, fence: SettleFence{At: t0, StreamSeq: 40},
			snapshots: []TapSnapshot{flushed}, scrapes: []SettleScrape{{}}}
		return fixture{clock, source, &Settle{Bound: 10 * time.Second, Retry: time.Second, Now: clock.Now, Sleep: clock.Sleep, Source: source, Census: census}}
	}
	normalCensus := func(f *fixture, observations ...[]CensusObservation) *SettleCensus {
		f.source.scrapes = nil
		for _, o := range observations {
			f.source.scrapes = append(f.source.scrapes, SettleScrape{Census: o})
		}
		return &SettleCensus{Build: CensusNormal,
			ReadCommitted: func(context.Context) (CensusCommitted, error) { return settleCommitted(f.clock.Now()), nil },
			Identities:    func(context.Context, SettleFence) ([]uint64, error) { return []uint64{38, 39, 40}, nil },
			Control: func(context.Context, string) (CensusControlRead, error) {
				t.Error("a normal build's settle asked the control route")
				return CensusControlRead{}, errors.New("no control route on a normal build")
			},
		}
	}
	committed := settleCommitted(t0)

	t.Run("the harness's read of census/frontier is the record the census store commits for the stream's identity, and none before its first", func(t *testing.T) {
		t.Parallel()
		_, uri := testnats.Start(t)
		conn, err := nats.Connect(uri, nats.Name("census store"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		store, err := censusstate.New(conn, censusstate.WithReplicas(1))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.StopWatch)
		ctx := testwait.Context(t)
		store.Open(ctx)
		testwait.Until(t, "the census store to open its bucket", func() (bool, bool) { return store.Opened(), store.Opened() })
		harness, err := nats.Connect(uri, nats.Name("harness"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(harness.Close)
		js, err := harness.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		read := NATSCensusCommitted(js, func() time.Time { return t0 })
		if _, err := read(ctx); err == nil || !strings.Contains(err.Error(), bus.Stream) {
			t.Fatalf("a read with no notification stream answered %v, want an error naming %s", err, bus.Stream)
		}
		notifications := &nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "stream-a"}}
		if _, err := js.AddStream(notifications); err != nil {
			t.Fatal(err)
		}
		if _, err := read(ctx); !errors.Is(err, ErrNoCensusRecord) {
			t.Fatalf("a read of a bucket with no record answered %v, want ErrNoCensusRecord", err)
		}
		at, err := store.ReadFrontier(ctx)
		if err != nil {
			t.Fatal(err)
		}
		commit, err := store.StartBaseline(ctx, at, censusstate.Baseline{Stream: "stream-a", Sequence: 1})
		if err != nil || !commit.Committed {
			t.Fatalf("the census store's baseline answered %+v, %v", commit, err)
		}
		got, err := read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		info, err := js.StreamInfo("KV_" + bus.CensusBucket)
		if err != nil {
			t.Fatal(err)
		}
		want := commit.Record
		if got.StreamIdentity != want.Stream || got.BaselineSequence != want.BaselineSequence || !got.BaselineWrittenAt.Equal(want.BaselineWrittenAt) ||
			got.Frontier != want.Frontier || len(got.Awaited) != 0 || got.CommittedUncounted != want.Uncounted || got.Nonce != want.Nonce ||
			got.CommitRevision != commit.Revision || !got.BucketIncarnation.Equal(info.Created) || !got.ReadAt.Equal(t0) || len(got.Raw) == 0 {
			t.Fatalf("the harness read %+v, want the committed record %+v at revision %d of the bucket created at %s", got, want, commit.Revision, info.Created)
		}
		notifications.Metadata = map[string]string{bus.StreamIDMetadataKey: "stream-b"}
		if _, err := js.UpdateStream(notifications); err != nil {
			t.Fatal(err)
		}
		if _, err := read(ctx); !errors.Is(err, ErrCensusRecordOfAnotherStream) {
			t.Fatalf("a read of a record of stream-a beside a stream whose identity is stream-b answered %v, want ErrCensusRecordOfAnotherStream", err)
		}
	})

	t.Run("a normal observation is one real scrape's census samples, and a build that serves none is absent, never 0", func(t *testing.T) {
		t.Parallel()
		read := func(name string) CensusScrape {
			body, err := os.ReadFile(filepath.Join("testdata", "captured", name))
			if err != nil {
				t.Fatal(err)
			}
			scrape, err := ObserveCensusScrape("l0", body, t0, t0.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			return scrape
		}
		head := read("evaluator-head.metrics")
		o := head.Observation
		if o.Kind != CensusNormal || o.Control != nil || !o.ScrapeStartedAt.Equal(t0) || o.ScrapeCompletedAt == nil ||
			!o.Uncounted.equals(0) || !o.BaselineSequence.equals(1) || !o.BaselineTimestamp.equals(1.7968938618925166e+09) || !head.Resets.equals(0) {
			t.Fatalf("the head's scrape reads %+v with resets %s, want U 0, baseline 1 at 1.7968938618925166e+09 and no reset", o, head.Resets)
		}
		baseline := read("evaluator-baseline-9c715778.metrics")
		for _, s := range []MetricSample{baseline.Observation.Uncounted, baseline.Observation.BaselineSequence, baseline.Observation.BaselineTimestamp, baseline.Resets} {
			if s.Present || s.Value != nil {
				t.Fatalf("the baseline build's scrape reads %+v, want every census sample absent", baseline)
			}
		}
		if matches, why := baseline.Observation.Judge(settleCommitted(t0.Add(-time.Second))); matches || !strings.Contains(why, "no sample") {
			t.Fatalf("an observation with no sample judged %t (%s), want no match for its absent sample", matches, why)
		}
	})

	t.Run("S1 and S3: the run's own settle records the fence as it stops the generators, and the settle compares at the first quiet cut", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared || result.Cut == nil || f.source.stopped != 1 || result.Fence != f.source.fence {
			t.Fatalf("result %+v after %d reads of the run's settle, want a cut compared at its fence after one read", result, f.source.stopped)
		}
		if !result.Cut.Before.Flushed || !result.Cut.After.Flushed || result.Cut.Before.Relevant != result.Cut.After.Relevant || f.source.scraped != 1 {
			t.Fatalf("cut %+v from %d scrapes, want flushed paired snapshots around one scrape", result.Cut, f.source.scraped)
		}
	})

	t.Run("S2: the run's own settle drained the live work before the fence, and intentionally absent work does not hold the settle", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.source.work = SettleWork{Live: 0, Absent: 5}
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared || len(result.Attempts) != 1 || f.source.scraped != 1 || f.source.stopped != 1 {
			t.Fatalf("result %+v with %d scrapes, want a cut at the first attempt", result, f.source.scraped)
		}
	})

	t.Run("S4: the run's own settle ended its bound with live work left, and the settle fails at once with no numerical pass", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.source.work = SettleWork{Live: 1, Absent: 5}
		result := f.settle.Run(context.Background())
		if result.State != SettleFailed || result.Cut != nil || len(result.Attempts) != 0 || !strings.Contains(result.Reason, "1 live work") || f.source.scraped != 0 {
			t.Fatalf("result %+v, want failed naming the live work, with no attempt and no cut", result)
		}
		if !result.EndedAt.Equal(t0) || result.Fence != f.source.fence {
			t.Fatalf("the settle ended at %s with the fence %+v, want at once, with the run's settle's fence", result.EndedAt, result.Fence)
		}
	})

	t.Run("S4: the run's settle with no consumer-list read, or one that does not answer, fails the settle with its reason", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.source.consumersErr = errors.New("CONSUMER.LIST page 2 timed out")
		result := f.settle.Run(context.Background())
		if result.State != SettleFailed || result.Cut != nil || !strings.Contains(result.Reason, "CONSUMER.LIST page 2 timed out") {
			t.Fatalf("result %+v, want failed naming the consumer-list read", result)
		}
		g := newFixture(nil)
		g.source.fenceErr = errors.New("driver: the run's workload ended before its last phase's producers stopped and it settled")
		if result := g.settle.Run(context.Background()); result.State != SettleFailed || !strings.Contains(result.Reason, "ended before its last phase") {
			t.Fatalf("result %+v, want failed naming the run's settle's error", result)
		}
	})

	t.Run("S4: a census settle with no read of the committed record fails at once", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.settle.Census = &SettleCensus{Build: CensusNormal, Identities: func(context.Context, SettleFence) ([]uint64, error) { return nil, nil }}
		result := f.settle.Run(context.Background())
		if result.State != SettleFailed || result.Cut != nil || len(result.Attempts) != 0 || !strings.Contains(result.Reason, "census/frontier") {
			t.Fatalf("result %+v, want failed before any attempt naming the missing read of census/frontier", result)
		}
	})

	t.Run("S5: a relevant event between the tap snapshots discards the cut and another is taken within the bound", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.source.snapshots = []TapSnapshot{{Flushed: true, Relevant: 4}, {Flushed: true, Relevant: 5}, {Flushed: true, Relevant: 5}}
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared || f.source.scraped != 2 || len(result.Attempts) != 2 || !result.Attempts[0].Discarded {
			t.Fatalf("result %+v with %d scrapes, want the first cut discarded and the second compared", result, f.source.scraped)
		}
		if result.Cut.Before.Relevant != 5 || result.Cut.After.Relevant != 5 {
			t.Fatalf("cut %+v, want the second pair of snapshots", result.Cut)
		}
	})

	t.Run("S3: a listener whose uncounted total is behind the committed record holds the settle", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		behind := normalObservation("l1", committed)
		behind.Uncounted = presentSample(2)
		f.settle.Census = normalCensus(&f,
			[]CensusObservation{normalObservation("l0", committed), behind},
			[]CensusObservation{normalObservation("l0", committed), normalObservation("l1", committed)})
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared || len(result.Attempts) != 2 || f.source.scraped != 2 {
			t.Fatalf("result %+v, want one attempt held by l1 and a cut at the next", result)
		}
		if !slices.ContainsFunc(result.Attempts[0].Holds, func(h string) bool { return strings.Contains(h, "l1") && strings.Contains(h, "uncounted") }) {
			t.Fatalf("the first attempt holds %v, want l1's uncounted total", result.Attempts[0].Holds)
		}
		for _, o := range result.Cut.Scrape.Census {
			if o.MatchesSnapshot == nil || !*o.MatchesSnapshot || o.Control != nil {
				t.Fatalf("observation %+v in the cut, want it matched with no control read", o)
			}
		}
		if result.Cut.Committed == nil || result.Cut.Committed.CommittedUncounted != 3 {
			t.Fatalf("the cut holds the committed record %+v, want the harness's own read", result.Cut.Committed)
		}
	})

	for _, row := range []struct {
		name   string
		change func(*CensusObservation)
		reason string
	}{
		{"a stale baseline sequence", func(o *CensusObservation) { o.BaselineSequence = presentSample(0) }, "baseline sequence"},
		{"a lower uncounted total", func(o *CensusObservation) { o.Uncounted = presentSample(1) }, "uncounted"},
		{"a different baseline time", func(o *CensusObservation) {
			o.BaselineTimestamp = presentSample(committed.BaselineTimestampSeconds() + 1)
		}, "baseline time"},
		{"a scrape with no census sample", func(o *CensusObservation) { o.Uncounted = absentSample() }, "uncounted"},
	} {
		t.Run("normal: "+row.name+" keeps S3 pending until the bound fails it", func(t *testing.T) {
			t.Parallel()
			f := newFixture(nil)
			stale := normalObservation("l1", committed)
			row.change(&stale)
			f.settle.Census = normalCensus(&f, []CensusObservation{normalObservation("l0", committed), stale})
			result := f.settle.Run(context.Background())
			if result.State != SettleFailed || result.Cut != nil || !strings.Contains(result.Reason, "l1") || !strings.Contains(result.Reason, row.reason) {
				t.Fatalf("result %+v, want failed at the bound naming l1's %s", result, row.reason)
			}
		})
	}

	t.Run("normal and tagged: a stored sequence through the fence the committed record has not covered holds the settle", func(t *testing.T) {
		t.Parallel()
		for _, identities := range [][]uint64{{38, 41}, {12}} {
			f := newFixture(nil)
			census := normalCensus(&f, []CensusObservation{normalObservation("l0", committed)})
			census.Identities = func(context.Context, SettleFence) ([]uint64, error) { return identities, nil }
			if identities[0] == 12 {
				census.ReadCommitted = func(context.Context) (CensusCommitted, error) {
					c := settleCommitted(f.clock.Now())
					c.Awaited = []uint64{12}
					return c, nil
				}
			}
			f.settle.Census = census
			result := f.settle.Run(context.Background())
			if result.State != SettleFailed || !strings.Contains(result.Reason, "not covered") {
				t.Fatalf("identities %v: result %+v, want failed for a sequence the commit has not covered", identities, result)
			}
		}
	})

	tagged := func(f *fixture, controls ...func(string) CensusControlRead) *SettleCensus {
		census := normalCensus(f, []CensusObservation{normalObservation("l0", committed), normalObservation("l1", committed)})
		census.Build = CensusTagged
		calls := 0
		census.Control = func(_ context.Context, instance string) (CensusControlRead, error) {
			read := controls[min(calls/2, len(controls)-1)](instance)
			calls++
			read.ReadAt = f.clock.Now()
			return read, nil
		}
		return census
	}
	current := func(string) CensusControlRead {
		return CensusControlRead{Served: true, Epoch: new(uint64(2)), Bucket: new(committed.BucketIncarnation), Revision: new(committed.CommitRevision), Nonce: new(committed.Nonce)}
	}

	t.Run("tagged: a control naming the current incarnation, revision and nonce passes", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.settle.Census = tagged(&f, current)
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared {
			t.Fatalf("result %+v, want compared", result)
		}
		for _, o := range result.Cut.Scrape.Census {
			if o.Kind != CensusTagged || o.Control == nil || o.MatchesSnapshot == nil || !*o.MatchesSnapshot {
				t.Fatalf("observation %+v, want a tagged observation with its control read, matched", o)
			}
		}
	})

	for _, row := range []struct {
		name    string
		control func(string) CensusControlRead
		reason  string
	}{
		{"a stale nonce", func(i string) CensusControlRead {
			read := current(i)
			read.Nonce = new("ZYXWVUTSRQPONMLKJIHGFEDCBA")
			return read
		}, "nonce"},
		{"an older revision", func(i string) CensusControlRead {
			read := current(i)
			read.Revision = new(uint64(16))
			return read
		}, "revision"},
		{"another bucket incarnation", func(i string) CensusControlRead {
			read := current(i)
			read.Bucket = new(committed.BucketIncarnation.Add(time.Minute))
			return read
		}, "incarnation"},
		{"a control that serves no record", func(string) CensusControlRead { return CensusControlRead{Served: false} }, "serves no"},
	} {
		t.Run("tagged: "+row.name+" holds the case until the bound fails it", func(t *testing.T) {
			t.Parallel()
			f := newFixture(nil)
			f.settle.Census = tagged(&f, row.control)
			result := f.settle.Run(context.Background())
			if result.State != SettleFailed || result.Cut != nil || !strings.Contains(result.Reason, row.reason) {
				t.Fatalf("result %+v, want failed naming the control's %s", result, row.reason)
			}
		})
	}

	t.Run("tagged: a stale control read that turns current within the bound passes at that cut", func(t *testing.T) {
		t.Parallel()
		f := newFixture(nil)
		f.settle.Census = tagged(&f, func(string) CensusControlRead { return CensusControlRead{Served: false} }, current)
		result := f.settle.Run(context.Background())
		if result.State != SettleCompared || len(result.Attempts) != 2 {
			t.Fatalf("result %+v, want one held attempt and a cut at the second", result)
		}
	})
}
