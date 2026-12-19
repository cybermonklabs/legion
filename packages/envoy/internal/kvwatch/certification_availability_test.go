package kvwatch_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Removing leader evidence cannot manufacture a certificate. B0 and C0 remain the real R3
// server's observations, while B1 is deliberately ineligible on every placement attempt.
type leaderlessMetadata struct{ jetstream.JetStream }
type leaderlessStream struct {
	jetstream.Stream
	info *jetstream.StreamInfo
}

func (s leaderlessStream) CachedInfo() *jetstream.StreamInfo { return s.info }
func (s leaderlessMetadata) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	info := *stream.CachedInfo()
	if info.Cluster != nil {
		cluster := *info.Cluster
		cluster.Leader = ""
		cluster.LeaderSince = nil
		info.Cluster = &cluster
	}
	return leaderlessStream{Stream: stream, info: &info}, nil
}

func TestCertificationCapKeepsUsableSnapshotAndJoinsRetirements(t *testing.T) {
	_, conn, kv := clusterBucket(t, "a", "b")
	creates := testnats.FollowConsumerCreates(t, conn, testStream)
	cache := newValuesCache()
	stripped := bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), leaderlessMetadata{JetStream: kv.Streams()})
	w := kvwatch.New("placement cap", stripped, cache, kvwatch.WithResumeAge(resumeAge), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "usable uncertified view after twelve placements", w.Following)
	if got := creates.Take(t); len(got) != 12 {
		t.Fatalf("creates %d, want cap 12: %+v", len(got), got)
	}
	if len(cache.reads()) != 1 || len(cache.completions()) != 1 || cache.completions()[0].Certified {
		t.Fatalf("candidate data escaped before selection: reads %+v completions %+v", cache.reads(), cache.completions())
	}
	if value, _ := cache.value("a"); value != "a" {
		t.Fatalf("selected fallback lost buffered value: %q", value)
	}
	_, valid, anchor, _ := kvwatch.Certification(w)
	_, _, proof := kvwatch.Through(w)
	if valid || anchor != 0 || proof || !kvwatch.ShownAt(w).IsZero() {
		t.Fatal("exhaustion created proof")
	}
	eventually(t, "only the selected subscription to remain", func() bool { return len(testConsumers(t, testwait.Context(t), kv)) == 1 })
	w.Stop()
	w.End(testwait.Context(t))
	eventually(t, "all discarded and selected subscriptions to retire", func() bool { return len(testConsumers(t, testwait.Context(t), kv)) == 0 })
}

func TestInitialCreateFailureAddsNoRetryOwner(t *testing.T) {
	refused := errors.New("create refused by fixture")
	var creates atomic.Int32
	step := func(context.Context, jetstream.KeyValue, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		creates.Add(1)
		return nil, refused
	}
	r := startResumeRig(t, nil, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, step)
	if err := r.w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(r.w.Err(), refused) || creates.Load() != 1 || len(r.cache.reads()) != 0 {
		t.Fatalf("Start error %v creates %d reads %+v", r.w.Err(), creates.Load(), r.cache.reads())
	}
	if len(r.timers.armed(kvwatch.RereadDelay)) != 0 {
		t.Fatal("initial failure acquired installed-reread retry owner")
	}
	r.move(t)
	eventually(t, "external Rewatch recovery", r.w.Following)
}

func TestProbeExpiryRequiresCertifiedNotMerelyDeliveredRange(t *testing.T) {
	for _, branch := range []string{"unchanged", "delivered_only", "purged", "leaderless", "delayed_delivery"} {
		t.Run(branch, func(t *testing.T) {
			var replay *paced
			r := newResumeRig(t, []string{"a"}, nil)
			shown := kvwatch.ShownAt(r.w)
			if branch == "leaderless" {
				// A real R3 answer with its leader evidence removed cannot renew even an unchanged range.
				_, conn, kv := clusterBucket(t, "a")
				cache := newValuesCache()
				w := kvwatch.New("leaderless", kv, cache, kvwatch.WithResumeAge(resumeAge), kvwatch.WithNow(r.now.Now), kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithStreamProbeInterval(0))
				t.Cleanup(w.Stop)
				w.Start()
				warmCertifiedAnchor(t, w, kv)
				if _, valid, _, _ := kvwatch.Certification(w); !valid {
					t.Fatal("R3 warm-up did not certify")
				}
				old := kvwatch.ShownAt(w)
				pending := &heldAnswers{JetStream: leaderlessMetadata{JetStream: kv.Streams()}}
				answered, release := pending.hold(t)
				kvwatch.SetProbeHandle(w, pending.handle(kv))
				finished := make(chan struct{})
				go func() { defer close(finished); kvwatch.Confirm(w) }()
				wait(t, answered, "the leaderless anchor-matching answer to be held")
				r.now.advance(101 * time.Second)
				release()
				wait(t, finished, "the stale leaderless answer to return after expiry")
				if !kvwatch.ShownAt(w).Equal(old) {
					t.Fatal("leaderless expiry answer refreshed proof")
				}
				kvwatch.Confirm(w)
				if len(r.timers.armed(rereadNow)) != 1 {
					t.Fatal("leaderless observations did not join one repair")
				}
				_ = conn
				return
			}
			switch branch {
			case "delivered_only":
				r.put(t, "b", "b")
				r.holds(t, "b", "b")
			case "purged":
				r.purge(t, &natsgo.StreamPurgeRequest{})
			case "delayed_delivery":
				// A completed anchor survives an ordinary ordered following replay; delivery of the probe's
				// missing record after the marker window must not publish its earlier send time.
				replay = newPaced(nil)
				r.move(t, replay.step())
				replay.let(1)
				eventually(t, "the resumed anchor", r.w.Following)
				r.put(t, "b", "b")
				r.now.advance(time.Second)
				r.mono.advance(time.Second)
				kvwatch.Confirm(r.w)
				if kvwatch.Candidates(r.w) == 0 {
					t.Fatal("probe did not keep the missing range")
				}
				// Confirm metadata at 99 seconds without satisfying the missing range. This keeps
				// the ordinary delivery gate current but cannot refresh the certified anchor.
				r.now.advance(98 * time.Second)
				r.mono.advance(98 * time.Second)
				kvwatch.Confirm(r.w)
				r.now.advance(2 * time.Second)
				r.mono.advance(2 * time.Second)
			}
			if branch == "delayed_delivery" {
				replay.let(1)
				r.holds(t, "b", "b")
				eventually(t, "late application to schedule the one full repair", func() bool { return len(r.timers.armed(rereadNow)) == 1 })
			} else {
				r.now.advance(101 * time.Second)
				r.mono.advance(101 * time.Second)
				kvwatch.Confirm(r.w)
			}
			if branch == "unchanged" {
				_, valid, anchor, _ := kvwatch.Certification(r.w)
				if !valid || anchor != 1 || !kvwatch.ShownAt(r.w).After(shown) {
					t.Fatalf("unchanged authoritative range did not renew: %v/%d shown %v", valid, anchor, kvwatch.ShownAt(r.w))
				}
			} else {
				if !kvwatch.ShownAt(r.w).Equal(shown) {
					t.Fatalf("uncovered/removed range refreshed proof: %v", kvwatch.ShownAt(r.w))
				}
				armed := len(r.timers.armed(rereadNow))
				kvwatch.Confirm(r.w)
				kvwatch.Confirm(r.w)
				if armed != 1 || len(r.timers.armed(rereadNow)) != armed {
					t.Fatalf("expiry did not join one repair: %d -> %d", armed, len(r.timers.armed(rereadNow)))
				}
			}
		})
	}
}

func TestClosedFirstCandidateYieldsToLaterUsableWatch(t *testing.T) {
	var first jetstream.KeyWatcher
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		first = watcher
		if err := first.Stop(); err != nil {
			return nil, err
		}
		return watcher, nil
	}
	r := newResumeRig(t, []string{"a"}, nil, step)
	if first == nil || len(r.cache.reads()) != 1 || !r.cache.completions()[0].Certified {
		t.Fatalf("closed candidate selected: reads %+v completed %+v", r.cache.reads(), r.cache.completions())
	}
	r.put(t, "live", "live")
	r.holds(t, "live", "live")
}

type heldPostCreate struct {
	jetstream.JetStream
	calls   atomic.Int32
	entered chan struct{}
}

func (s *heldPostCreate) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if s.calls.Add(1) == 2 {
		close(s.entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.JetStream.Stream(ctx, name)
}

func TestResumedCertificationCannotExtendHistoricalDeadline(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	base := len(r.cache.reads())
	r.outage(time.Second)
	streams := &heldPostCreate{JetStream: r.handle.Streams(), entered: make(chan struct{})}
	handle := bus.NewKeyValue(r.handle.Legacy(), r.handle.WatchHandle(), streams)
	finished := make(chan error, 1)
	go func() { finished <- kvwatch.WatchOn(r.w, handle) }()
	wait(t, streams.entered, "B1 held after the resumed create ACK")
	r.now.advance(resumeAge)
	r.mono.advance(resumeAge)
	for _, timer := range r.timers.armed(resumeAge - time.Second) {
		if !timer.stopped.Load() {
			timer.fire()
		}
	}
	if err := testwait.Receive(t, "the expired resumed setup and its full fallback", finished); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the single full fallback", r.w.Following)
	reads := r.cache.reads()
	if len(reads) != base+1 || reads[len(reads)-1].Resumed {
		t.Fatalf("late resumed candidate installed: %+v", reads)
	}
	r.put(t, "after", "live")
	r.holds(t, "after", "live")
}

// A watcher with no resume age keeps its ordinary watch: one create even where leader evidence is
// missing, no certification, no resume proof, no expiry-driven read, and no resume after an outage.
func TestZeroResumeAgeNeverAcquiresCertification(t *testing.T) {
	_, conn, kv := clusterBucket(t, "a")
	creates := testnats.FollowConsumerCreates(t, conn, testStream)
	stripped := bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), leaderlessMetadata{JetStream: kv.Streams()})
	now := newClock()
	timers := &pending{}
	cache := newValuesCache()
	w := kvwatch.New("zero age", stripped, cache, kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the zero-age read to complete", w.Following)
	if got := creates.Take(t); len(got) != 1 {
		t.Fatalf("a zero-age read without leader evidence made %d creates %+v, want one attempt and no placement retry", len(got), got)
	}
	_, valid, anchor, _ := kvwatch.Certification(w)
	if _, _, proof := kvwatch.Through(w); valid || anchor != 0 || proof || !kvwatch.ShownAt(w).IsZero() || cache.completions()[0].Certified {
		t.Fatalf("an uncertified zero-age read gained proof %v, lineage %v/%d or shown at %v", proof, valid, anchor, kvwatch.ShownAt(w))
	}
	now.advance(24 * time.Hour)
	kvwatch.Confirm(w)
	if len(timers.armed(rereadNow)) != 0 {
		t.Fatal("the zero-age watcher gained an expiry-driven read")
	}
	for outage := range 2 {
		w.Disconnected()
		if err := kvwatch.WatchOn(w, kv); err != nil {
			t.Fatalf("rewatch %d: %v", outage+1, err)
		}
		eventually(t, "the zero-age rewatch to complete", w.Following)
		reads := cache.reads()
		if got := creates.Take(t); reads[len(reads)-1].Resumed || len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
			t.Fatalf("zero-age rewatch %d began %+v with creates %+v, want one full read and no resume", outage+1, reads[len(reads)-1], got)
		}
	}
}

func TestCertificationBudgetExpiresDuringB1ButKeepsWatch(t *testing.T) {
	_, uri := testnats.Start(t)
	admin, kv := bucket(t, uri)
	if _, err := kv.Put("a", []byte("a")); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()+" watcher"), bus.WithClock(fake))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the owning client to close", client.Close) })
	conn := client.Connection()
	watched, err := bus.OpenKeyValue(testwait.Context(t), conn, jetStream(t, conn), testBucketName)
	if err != nil {
		t.Fatal(err)
	}
	streams := &heldPostCreate{JetStream: watched.Streams(), entered: make(chan struct{})}
	handle := bus.NewKeyValue(watched.Legacy(), watched.WatchHandle(), streams)
	creates := testnats.FollowConsumerCreates(t, admin, testStream)
	cache := newValuesCache()
	w := kvwatch.New("budget fallback", handle, cache, kvwatch.WithResumeAge(resumeAge), kvwatch.WithNow(fake.Now), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	wait(t, streams.entered, "B1 to start after the real C0 acknowledgement")
	fake.AwaitArmedAt(t, "the one owning-clock certification deadline", fake.Now().Add(bus.RequestTimeout))
	fake.Advance(bus.RequestTimeout)
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the usable fallback to complete after B1 expired", w.Following)
	if w.Err() != nil || len(cache.reads()) != 1 || cache.completions()[0].Certified {
		t.Fatalf("proof timeout became a watch failure: %v reads %+v complete %+v", w.Err(), cache.reads(), cache.completions())
	}
	if got := creates.Take(t); len(got) != 1 {
		t.Fatalf("budget exhaustion created %d consumers, want the retained one", len(got))
	}
	_, valid, anchor, _ := kvwatch.Certification(w)
	_, _, proof := kvwatch.Through(w)
	if valid || anchor != 0 || proof || !kvwatch.ShownAt(w).IsZero() {
		t.Fatal("expired B1 certified the fallback")
	}
	if _, err := kv.Put("later", []byte("still_live")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the selected watch to deliver after proof-budget expiry", func() bool { value, _ := cache.value("later"); return value == "still_live" })
	w.Stop()
	w.End(testwait.Context(t))
}

type heldSecondMetadata struct {
	jetstream.JetStream
	calls            atomic.Int32
	entered, release chan struct{}
}

func (s *heldSecondMetadata) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if s.calls.Add(1) == 2 {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return stream, err
}

func TestSupersededFullCandidateCannotMutateNewerView(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	r.outage(resumeAge)
	base := len(r.cache.reads())
	streams := &heldSecondMetadata{JetStream: r.handle.Streams(), entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(streams.release) }) }
	t.Cleanup(release)
	handle := bus.NewKeyValue(r.handle.Legacy(), r.handle.WatchHandle(), streams)
	finished := make(chan error, 1)
	go func() { finished <- kvwatch.WatchOn(r.w, handle) }()
	wait(t, streams.entered, "the old full candidate's B1 to be held")
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	r.put(t, "newer", "newer")
	r.move(t)
	eventually(t, "the newer certified full read", r.w.Following)
	r.holds(t, "newer", "newer")
	point := r.w.ReadPoint()
	shown := kvwatch.ShownAt(r.w)
	release()
	if err := testwait.Receive(t, "the superseded candidate to retire", finished); err != nil {
		t.Fatal(err)
	}
	if len(r.cache.reads()) != base+1 || r.w.ReadPoint().Generation != point.Generation || !kvwatch.ShownAt(r.w).Equal(shown) {
		t.Fatalf("superseded candidate installed: %+v", r.cache.reads())
	}
	r.holds(t, "newer", "newer")
	r.w.Stop()
	r.w.End(testwait.Context(t))
}

type lateProofMetadata struct {
	jetstream.JetStream
	calls     atomic.Int32
	failLater bool
}

func (s *lateProofMetadata) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	call := s.calls.Add(1)
	if call == 3 && s.failLater {
		return nil, errors.New("later candidate metadata failed")
	}
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil || call != 2 {
		return stream, err
	}
	info := *stream.CachedInfo()
	cluster := *info.Cluster
	cluster.Leader = ""
	cluster.LeaderSince = nil
	info.Cluster = &cluster
	return leaderlessStream{Stream: stream, info: &info}, nil
}

type countedCandidate struct {
	jetstream.KeyWatcher
	stops *atomic.Int32
}

func (w countedCandidate) Stop() error { w.stops.Add(1); return w.KeyWatcher.Stop() }

func TestLaterCandidateFailureRetainsEarlierUsableSnapshot(t *testing.T) {
	for _, failure := range []string{"create", "metadata"} {
		t.Run(failure, func(t *testing.T) {
			_, conn, kv := clusterBucket(t, "a")
			var firstStops, laterStops atomic.Int32
			record := func(stops *atomic.Int32) watchStep {
				return func(ctx context.Context, handle jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
					watcher, err := handle.WatchAll(ctx, opts...)
					if err != nil {
						return nil, err
					}
					return countedCandidate{KeyWatcher: watcher, stops: stops}, nil
				}
			}
			steps := []watchStep{record(&firstStops), record(&laterStops)}
			if failure == "create" {
				steps = make([]watchStep, 12)
				steps[0] = record(&firstStops)
				for index := 1; index < len(steps); index++ {
					steps[index] = func(context.Context, jetstream.KeyValue, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
						return nil, errors.New("later create failed")
					}
				}
			}
			streams := &lateProofMetadata{JetStream: kv.Streams(), failLater: failure == "metadata"}
			script := scripted(kv, steps...)
			handle := bus.NewKeyValue(kv.Legacy(), script.handle().WatchHandle(), streams)
			cache := newValuesCache()
			w := kvwatch.New("retained fallback", handle, cache, kvwatch.WithResumeAge(resumeAge), kvwatch.WithStreamProbeInterval(0))
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the earlier usable snapshot to complete", w.Following)
			if firstStops.Load() != 0 || w.Err() != nil || len(cache.reads()) != 1 || cache.completions()[0].Certified {
				t.Fatalf("earlier candidate discarded: stops %d error %v reads %+v completed %+v", firstStops.Load(), w.Err(), cache.reads(), cache.completions())
			}
			if value, _ := cache.value("a"); value != "a" {
				t.Fatal("retained candidate lost its buffered value")
			}
			switch failure {
			case "metadata":
				eventually(t, "the rejected later candidate to stop", func() bool { return laterStops.Load() == 1 })
			case "create":
				if got := script.watches(); got != 12 {
					t.Fatalf("certification made %d watch calls, want the kept candidate and all 11 failing later creates", got)
				}
			}
			w.Stop()
			w.End(testwait.Context(t))
			if firstStops.Load() != 1 {
				t.Fatalf("selected candidate stopped %d times", firstStops.Load())
			}
			_ = conn
		})
	}
}
