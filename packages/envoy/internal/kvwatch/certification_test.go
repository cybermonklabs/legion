package kvwatch_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func disqualifiedWatch(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	bus.DisqualifySnapshot(ctx)
	return kv.WatchAll(ctx, opts...)
}

// snapshotControl holds the original nil while real consumer deletions force nats.go's ordered
// self-heal. The trace observes those creates; no test supplies placement or certification evidence.
type snapshotControl struct {
	gate      chan struct{}
	once      sync.Once
	drop      func(jetstream.KeyValueEntry) bool
	delivered chan struct{}
}

func newSnapshotControl(t *testing.T) *snapshotControl {
	c := &snapshotControl{gate: make(chan struct{}), delivered: make(chan struct{}, 1)}
	t.Cleanup(c.release)
	return c
}
func (c *snapshotControl) release() { c.once.Do(func() { close(c.gate) }) }
func (c *snapshotControl) step(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.WatchAll(ctx, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		for entry := range watcher.Updates() {
			if entry == nil {
				select {
				case c.delivered <- struct{}{}:
				default:
				}
				<-c.gate
			}
			if entry != nil && c.drop != nil && c.drop(entry) {
				continue
			}
			updates <- entry
		}
	}()
	return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
}
func (c *snapshotControl) reset(t *testing.T, r *resumeRig) {
	t.Helper()
	current := testConsumers(t, testwait.Context(t), r.kv)
	if len(current) != 1 {
		t.Fatalf("before reset consumers %v, want one", current)
	}
	gap := testnats.OrderedConsumerGap(t, r.admin, testStream, current[0])
	if err := jetStream(t, r.admin).DeleteConsumer(testStream, current[0]); err != nil {
		t.Fatal(err)
	}
	gap.Send(t, r.admin)
	eventually(t, "nats.go's replacement consumer after the forced sequence gap", func() bool {
		names := testConsumers(t, testwait.Context(t), r.kv)
		return len(names) == 1 && names[0] != current[0]
	})
}

func TestSnapshotResetAndCompletionClaimOrders(t *testing.T) {
	for _, resetFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("reset_first_%t", resetFirst), func(t *testing.T) {
			control := newSnapshotControl(t)
			if resetFirst {
				control.drop = func(e jetstream.KeyValueEntry) bool { return e.Revision() == 3 }
			}
			r := newResumeRig(t, []string{"a", "b", "c"}, nil)
			shown := kvwatch.ShownAt(r.w)
			baseline := len(r.cache.reads())
			if err := kvwatch.RereadOn(r.w, scripted(r.handle, control.step).handle(), kvwatch.Generation(r.w)); err != nil {
				t.Fatal(err)
			}
			wait(t, control.delivered, "the original nil to be buffered before reset")
			if resetFirst {
				control.reset(t, r)
				control.reset(t, r)
			}
			control.release()
			eventually(t, "the same full invocation to complete", r.w.Following)
			done := r.cache.completions()
			_, valid, anchor, _ := kvwatch.Certification(r.w)
			through, _, resumable := kvwatch.Through(r.w)
			if resetFirst {
				if done[len(done)-1].Certified || valid || anchor != 0 || through != 2 || !resumable || !kvwatch.ShownAt(r.w).Equal(shown) || kvwatch.Candidates(r.w) != 1 {
					t.Fatalf("tainted completion: %+v, through %d, proof %v, lineage %v/%d, shown %v, candidates %d", done, through, resumable, valid, anchor, kvwatch.ShownAt(r.w), kvwatch.Candidates(r.w))
				}
			} else {
				if !done[len(done)-1].Certified || !valid || anchor != 3 {
					t.Fatalf("completion did not commit C0: %+v anchor %v/%d", done, valid, anchor)
				}
				control.reset(t, r)
				_, valid, anchor, _ = kvwatch.Certification(r.w)
				if !valid || anchor != 3 {
					t.Fatalf("following reset discarded completed anchor: %v/%d", valid, anchor)
				}
				r.now.advance(20 * time.Second)
				r.mono.advance(20 * time.Second)
				revision := r.put(t, "after_reset", "live")
				r.holds(t, "after_reset", "live")
				kvwatch.Confirm(r.w)
				_, valid, anchor, _ = kvwatch.Certification(r.w)
				if !valid || anchor != revision || !kvwatch.ShownAt(r.w).After(shown) {
					t.Fatalf("following self-heal could not refresh its anchor inside 30 seconds: %v/%d shown %v", valid, anchor, kvwatch.ShownAt(r.w))
				}
			}
			if len(r.cache.reads()) != baseline+1 {
				t.Fatalf("taint started another full scan: %+v", r.cache.reads())
			}
		})
	}
}

type lineageCheckingCache struct {
	kvwatch.Cache
	w **kvwatch.Watcher
	t *testing.T
}

func (c lineageCheckingCache) check(read kvwatch.Read) {
	if *c.w != nil && !read.Resumed && !(*c.w).Following() {
		if _, valid, anchor, _ := kvwatch.Certification(*c.w); valid || anchor != 0 {
			c.t.Errorf("old lineage survived before cache mutation: %v/%d", valid, anchor)
		}
	}
}
func (c lineageCheckingCache) BeginRead(read kvwatch.Read) { c.check(read); c.Cache.BeginRead(read) }
func (c lineageCheckingCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.check(read)
	c.Cache.Apply(entry, read)
}
func TestCertificateNeverClaimsB1OrHigherDeliveredPrefix(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		if _, err := kv.Put(ctx, "before", []byte("before")); err != nil {
			return nil, err
		}
		watcher, err := kv.WatchAll(ctx, opts...)
		if err == nil {
			_, err = kv.Put(ctx, "after", []byte("after"))
		}
		return watcher, err
	}
	if err := kvwatch.RereadOn(r.w, scripted(r.handle, step).handle(), kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the certified higher-prefix snapshot", r.w.Following)
	read := r.lastRead(t)
	_, valid, anchor, certificate := kvwatch.Certification(r.w)
	through, _, _ := kvwatch.Through(r.w)
	if !valid || read.LastSeq != 2 || certificate.LastSeq != 3 || anchor != 2 || through < 3 || !kvwatch.ShownAt(r.w).Equal(read.Sent) {
		t.Fatalf("read %+v certificate %+v anchor %v/%d through %d shown %v", read, certificate, valid, anchor, through, kvwatch.ShownAt(r.w))
	}
	if last := r.lastSeq(t); last != 4 || certificate.LastSeq >= last {
		t.Fatalf("B1 was claimed: last %d certificate %+v", last, certificate)
	}
}

// A complete anchor at 30 includes the absence of K: put at 10, delete at 20, already purged.
func lineageRig(t *testing.T) (*resumeRig, *lagging) {
	t.Helper()
	var watcher *kvwatch.Watcher
	r := newResumeRig(t, nil, []kvwatch.Option{kvwatch.WithCacheWrapper(func(inner kvwatch.Cache) kvwatch.Cache { return lineageCheckingCache{Cache: inner, w: &watcher, t: t} })})
	watcher = r.w
	var old jetstream.KeyValueEntry
	for rev := 1; rev <= 30; rev++ {
		switch rev {
		case 10:
			r.put(t, "K", "old")
			old = jetStreamEntry(t, r.kv, "K")
		case 20:
			r.del(t, "K")
		default:
			r.put(t, fmt.Sprintf("f%02d", rev), fmt.Sprint(rev))
		}
	}
	r.holds(t, "f30", "30")
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	r.timers.last(t, probeEvery).fire()
	eventually(t, "the anchor at 30", func() bool { _, valid, anchor, _ := kvwatch.Certification(r.w); return valid && anchor == 30 })
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".K"})
	behind := newLagging(t, 15)
	behind.holdsOlder(old)
	return r, behind
}

func TestUncertifiedFullViewCannotBorrowHistoricalLineage(t *testing.T) {
	for _, branch := range []string{"quiet", "resumed", "disconnect_before_nil", "idle_before_nil"} {
		t.Run(branch, func(t *testing.T) {
			r, behind := lineageRig(t)
			lineage, _, _, _ := kvwatch.Certification(r.w)
			shown := kvwatch.ShownAt(r.w)
			oldPoint := r.w.ReadPoint()
			pending := &heldAnswers{JetStream: r.handle.Streams()}
			answered, release := pending.hold(t)
			kvwatch.SetProbeHandle(r.w, pending.handle(r.handle))
			staleDone := make(chan struct{})
			go func() { defer close(staleDone); kvwatch.Confirm(r.w) }()
			wait(t, answered, "the old-lineage probe answer to be held")
			gate := newSnapshotControl(t)
			gate.drop = func(e jetstream.KeyValueEntry) bool { return e.Revision() > 15 }
			// The lagging wrapper injects K's real historical put and certifies nothing. An outer nil
			// gate permits both interruptions after that mutation but before ordinary completion.
			step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
				watcher, err := behind.step()(ctx, kv, opts...)
				if err != nil {
					return nil, err
				}
				updates := make(chan jetstream.KeyValueEntry)
				go func() {
					defer close(updates)
					for e := range watcher.Updates() {
						if e == nil {
							gate.delivered <- struct{}{}
							<-gate.gate
						}
						updates <- e
					}
				}()
				return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
			}
			if err := kvwatch.RereadOn(r.w, scripted(r.handle, step, behind.step()).handle(), kvwatch.Generation(r.w)); err != nil {
				t.Fatal(err)
			}
			wait(t, gate.delivered, "the stale-put snapshot to reach its held nil")
			r.holds(t, "K", "old")
			current, valid, anchor, _ := kvwatch.Certification(r.w)
			if valid || anchor != 0 || current == lineage {
				t.Fatalf("old lineage survived before nil: %d %v/%d", current, valid, anchor)
			}
			switch branch {
			case "disconnect_before_nil":
				r.outage(time.Second)
			case "idle_before_nil":
				r.now.advance(kvwatch.ScanIdleTimeout)
				r.mono.advance(kvwatch.ScanIdleTimeout)
				r.timers.lastIdle(t).fire()
				eventually(t, "the scan-idle repair to be scheduled", func() bool { return len(r.timers.armed(kvwatch.RereadDelay)) > 0 })
				r.timers.last(t, kvwatch.RereadDelay).fire()
				eventually(t, "the scheduled uncertified repair to complete", r.w.Following)
				r.outage(time.Second)
			default:
				gate.release()
				eventually(t, "usable uncertified completion", r.w.Following)
				through, _, proof := kvwatch.Through(r.w)
				if through != 15 || !proof {
					t.Fatalf("ordinary completion through %d proof %v", through, proof)
				}
			}
			if branch == "quiet" {
				for _, d := range []time.Duration{time.Second, 110 * time.Second} {
					r.now.advance(d)
					r.mono.advance(d)
					kvwatch.Confirm(r.w)
					if !kvwatch.ShownAt(r.w).Equal(shown) {
						t.Fatal("a quiet probe renewed invalid lineage")
					}
				}
			} else {
				if branch == "resumed" {
					r.outage(time.Second)
				}
				r.move(t)
				eventually(t, "the resumed read to complete", r.w.Following)
				if !r.lastRead(t).Resumed {
					t.Fatalf("historical continuity did not resume: %+v", r.lastRead(t))
				}
				_, valid, anchor, _ = kvwatch.Certification(r.w)
				if valid || anchor != 0 || !kvwatch.ShownAt(r.w).Equal(shown) {
					t.Fatalf("resumed certificate promoted history: %v/%d shown %v", valid, anchor, kvwatch.ShownAt(r.w))
				}
				r.holds(t, "K", "old")
			}
			gate.release()
			// Delivery satisfying an old candidate cannot recover authority either.
			behind.catchUp()
			if r.w.PublishWhileCurrent(oldPoint, func() { t.Error("old comparison published") }) {
				t.Fatal("stale point remained current")
			}
			r.now.advance(time.Second)
			r.mono.advance(time.Second)
			if err := kvwatch.RereadOn(r.w, r.handle, kvwatch.Generation(r.w)); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the certified full recovery", r.w.Following)
			r.holds(t, "K", "")
			recovered, valid, anchor, _ := kvwatch.Certification(r.w)
			if !valid || anchor != 30 || recovered == current || !kvwatch.ShownAt(r.w).After(shown) {
				t.Fatalf("recovery %d %v/%d shown %v", recovered, valid, anchor, kvwatch.ShownAt(r.w))
			}
			fresh := kvwatch.ShownAt(r.w)
			release()
			wait(t, staleDone, "the old-lineage probe to return after recovery")
			after, valid, anchor, _ := kvwatch.Certification(r.w)
			if after != recovered || !valid || anchor != 30 || !kvwatch.ShownAt(r.w).Equal(fresh) {
				t.Fatal("a stale answer modified the new lineage")
			}
			if r.w.PublishWhileCurrent(oldPoint, func() { t.Error("old answer modified recovery") }) {
				t.Fatal("old lineage regained authority")
			}
		})
	}
}

func TestCertifiedPurgedTailIgnoresFollowingReplay(t *testing.T) {
	var injected chan jetstream.KeyValueEntry
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		injected = make(chan jetstream.KeyValueEntry)
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for {
				select {
				case e, ok := <-watcher.Updates():
					if !ok {
						return
					}
					updates <- e
				case e := <-injected:
					updates <- e
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
	r := newResumeRig(t, nil, nil)
	r.put(t, "a", "a")
	r.put(t, "b", "b")
	r.put(t, "K", "old")
	old := jetStreamEntry(t, r.kv, "K")
	r.del(t, "K")
	r.holds(t, "K", "")
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".K"})
	if err := kvwatch.RereadOn(r.w, scripted(r.handle, step).handle(), kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the certified snapshot with a purged tail", r.w.Following)
	_, valid, anchor, _ := kvwatch.Certification(r.w)
	if !valid || anchor != 4 {
		t.Fatalf("anchor %v/%d", valid, anchor)
	}
	stored := r.cache.storedCount("K")
	injected <- old
	// Ordered barrier on the same forwarded channel.
	end := r.put(t, "end", "end")
	r.holds(t, "end", "end")
	r.holds(t, "K", "")
	if r.cache.storedCount("K") != stored {
		t.Fatal("represented stale put fired the stored hook")
	}
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	r.timers.last(t, probeEvery).fire()
	_, valid, anchor, _ = kvwatch.Certification(r.w)
	if !valid || anchor != end || len(r.cache.reads()) != 2 {
		t.Fatalf("following progress: %v/%d reads %+v", valid, anchor, r.cache.reads())
	}
}

func TestFilteredNoMarkerPurgeProvesUnmatchedRange(t *testing.T) {
	r := newResumeRig(t, []string{"match.a"}, []kvwatch.Option{kvwatch.WithResumeAge(kvwatch.NoMarkerPurge), kvwatch.WithKeys("match.*")})
	r.put(t, "other.a", "unmatched")
	r.now.advance(24 * time.Hour)
	r.mono.advance(24 * time.Hour)
	r.timers.last(t, probeEvery).fire()
	eventually(t, "a leader range read to settle unmatched progress", func() bool { _, valid, anchor, _ := kvwatch.Certification(r.w); return valid && anchor == 2 })
	through, _, _ := kvwatch.Through(r.w)
	if through != 1 {
		t.Fatalf("range lookup invented delivery at %d", through)
	}
	r.outage(time.Second)
	r.rewatch(t)
	if !r.lastRead(t).Resumed || len(r.cache.reads()) != 2 {
		t.Fatalf("NoMarkerPurge did not retain ordered resume: %+v", r.cache.reads())
	}
}

func TestB0RollbackCannotHideBehindLaterWrites(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}})
	eventually(t, "initial certified snapshot", r.w.Following)
	answers := &heldAnswers{JetStream: r.kv.Streams()}
	answered, let := answers.hold(t)
	var writes atomic.Bool
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		for n := restoredRevision + 1; n <= cachedRevision+5; n++ {
			if _, err := r.kv.Put(fmt.Sprintf("overtake%d", n), []byte("new")); err != nil {
				return watcher, err
			}
		}
		writes.Store(true)
		return watcher, nil
	}
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, answers.handle(scripted(r.kv, step).handle())) }()
	wait(t, answered, "the high S response to be held")
	r.rollBack(t)
	r.observing()
	let()
	if err := testwait.Receive(t, "the rollback setup to finish", moved); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the B0 rollback repair to complete", r.w.Following)
	if !writes.Load() {
		t.Fatal("writes did not overtake S")
	}
	reads := r.cache.reads()
	last := reads[len(reads)-1]
	if len(reads) != r.reads+1 || !last.Recreated || last.Resumed || last.Epoch != r.epoch+1 || last.LastSeq != cachedRevision+5 {
		t.Fatalf("B0 lost its rollback: %+v", reads)
	}
	if value, _ := r.cache.value(rollbackKey); value != revisionValue(restoredRevision) {
		t.Fatalf("restored K = %q", value)
	}
	if _, err := r.kv.Put(rollbackKey, []byte("later")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a later restored-space write", func() bool { value, _ := r.cache.value(rollbackKey); return value == "later" })
	put, apply, evict := r.cache.preRollbackResults(r.w, r.epoch)
	if put != kvwatch.Dropped || apply != kvwatch.Dropped || evict != kvwatch.Dropped {
		t.Fatalf("old handles: %v %v %v", put, apply, evict)
	}
}

func rollbackSeenByBracket(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read", r.w.Following)
	r.rollBack(t)
	r.observing()
	if _, err := kvwatch.BracketRead(r.w, testwait.Context(t), r.kv); err == nil {
		t.Fatal("B1 accepted rollback")
	}
	if r.w.Following() {
		t.Fatal("B1 did not stop following")
	}
	if err := kvwatch.RereadOn(r.w, r.kv, kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the bracket owner's full repair", r.w.Following)
	r.requireRolledBack(t)
}

// This control belongs in builds/CI, never in the issue pod. Each delete forces nats.go's ordered
// recovery; only one kvwatch BeginRead and its original marks may survive all four resets.
func TestTwentyThousandKeySnapshotFinishesAcrossFourOrderedResets(t *testing.T) {
	requireFiniteOrderedScan(t, 20_000, []int{4000, 8000, 12000, 16000})
}

func TestOrderedResetWireGateHonorsAcceptedPrefixes(t *testing.T) {
	requireFiniteOrderedScan(t, 40, []int{8, 16, 24, 32})
}

func requireFiniteOrderedScan(t *testing.T, count int, resets []int) {
	t.Helper()
	_, uri := testnats.Start(t)
	conn, kv := bucket(t, uri)
	for n := 1; n <= count; n++ {
		if _, err := kv.Put(fmt.Sprintf("k%05d", n), []byte(fmt.Sprint(n))); err != nil {
			t.Fatal(err)
		}
	}
	limits := make([]uint64, len(resets))
	for index, prefix := range resets {
		limits[index] = uint64(prefix)
	}
	gate := &orderedPrefixGate{limits: limits}
	watched, err := natsgo.Connect(uri, natsgo.Name(t.Name()+" watcher"), natsgo.SetCustomDialer(prefixDialer{gate: gate}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watched.Close)
	handle, err := bus.OpenKeyValue(testwait.Context(t), watched, jetStream(t, watched), testBucketName)
	if err != nil {
		t.Fatal(err)
	}
	creates := testnats.FollowConsumerCreates(t, conn, testStream)
	var resetCount atomic.Int32
	step := func(ctx context.Context, handle jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := handle.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			delivered := 0
			for e := range watcher.Updates() {
				updates <- e
				if e == nil {
					continue
				}
				delivered++
				if slices.Contains(resets, delivered) {
					if err := gate.loseConsumer(t, conn, kv); err != nil {
						t.Error(err)
						return
					}
					resetCount.Add(1)
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
	cache := newValuesCache()
	w := kvwatch.New("finite snapshot", scripted(handle, step).handle(), cache, kvwatch.WithResumeAge(kvwatch.NoMarkerPurge), kvwatch.WithScanIdleTimeout(30*time.Second), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, fmt.Sprintf("the finite %d-key snapshot to complete", count), w.Following)
	if resetCount.Load() != 4 || len(cache.reads()) != 1 || len(cache.completions()) != 1 {
		t.Fatalf("resets %d reads %+v completions %+v", resetCount.Load(), cache.reads(), cache.completions())
	}
	cache.mu.Lock()
	size := cache.values.Len()
	cache.mu.Unlock()
	if size != count {
		t.Fatalf("snapshot holds %d keys, want exactly %d", size, count)
	}
	for n := 1; n <= count; n++ {
		if value, _ := cache.value(fmt.Sprintf("k%05d", n)); value != fmt.Sprint(n) {
			t.Fatalf("key %d = %q", n, value)
		}
	}
	_, valid, anchor, _ := kvwatch.Certification(w)
	_, _, proof := kvwatch.Through(w)
	if valid || anchor != 0 || proof || !kvwatch.ShownAt(w).IsZero() {
		t.Fatalf("reset snapshot certified: %v/%d proof %v", valid, anchor, proof)
	}
	seen := creates.Take(t)
	if len(seen) != 5 {
		t.Fatalf("creates %+v", seen)
	}
	for index, create := range seen[1:] {
		if create.DeliverPolicy != "by_start_sequence" || create.OptStartSeq != uint64(resets[index]+1) {
			t.Fatalf("reset restarted from first: %+v", create)
		}
	}
	w.Stop()
	w.End(testwait.Context(t))
}

func TestOldProbeCandidateCannotPublishAcrossFullLineageReplacement(t *testing.T) {
	r, behind := lineageRig(t)
	replay := newPaced(nil)
	r.move(t, replay.step())
	replay.let(1)
	eventually(t, "the resumed anchor before the missing record", r.w.Following)
	shown := kvwatch.ShownAt(r.w)
	r.put(t, "late", "late")
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	kvwatch.Confirm(r.w)
	if kvwatch.Candidates(r.w) == 0 {
		t.Fatal("no old-lineage publication candidate was retained")
	}
	if err := kvwatch.RereadOn(r.w, scripted(r.handle, behind.step()).handle(), kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the uncertified replacement", r.w.Following)
	r.holds(t, "K", "old")
	replay.let(1)
	behind.catchUp()
	r.holds(t, "late", "late")
	_, valid, anchor, _ := kvwatch.Certification(r.w)
	if valid || anchor != 0 || !kvwatch.ShownAt(r.w).Equal(shown) {
		t.Fatalf("delivery restored old candidate authority: %v/%d shown %v", valid, anchor, kvwatch.ShownAt(r.w))
	}
}

func TestZeroDeliveryNeedsExplicitSnapshotCertificate(t *testing.T) {
	r := newResumeRig(t, nil, nil, disqualifiedWatch)
	_, valid, anchor, _ := kvwatch.Certification(r.w)
	_, _, proof := kvwatch.Through(r.w)
	if valid || anchor != 0 || proof || !kvwatch.ShownAt(r.w).IsZero() || r.w.Servable() != nil {
		t.Fatalf("uncertified empty view: valid %v anchor %d proof %v", valid, anchor, proof)
	}
	if err := kvwatch.RereadOn(r.w, r.handle, kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a certified empty full completion", r.w.Following)
	_, valid, anchor, _ = kvwatch.Certification(r.w)
	_, _, proof = kvwatch.Through(r.w)
	if !valid || anchor != 0 || !proof || kvwatch.ShownAt(r.w).IsZero() {
		t.Fatalf("valid empty anchor confused with invalid lineage: valid %v anchor %d proof %v", valid, anchor, proof)
	}
}

func TestResetSnapshotCannotBorrowLaterLeaderProof(t *testing.T) {
	r, behind := lineageRig(t)
	behind.mu.Lock()
	old := behind.older[0]
	behind.mu.Unlock()
	shown := kvwatch.ShownAt(r.w)
	base := len(r.cache.reads())
	gate := &orderedPrefixGate{limits: []uint64{9, 15}}
	conn, err := natsgo.Connect(r.watched.ConnectedUrl(), natsgo.Name(t.Name()+" reset watcher"), natsgo.SetCustomDialer(prefixDialer{gate: gate}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	handle, err := bus.OpenKeyValue(testwait.Context(t), conn, jetStream(t, conn), testBucketName)
	if err != nil {
		t.Fatal(err)
	}
	var resets atomic.Int32
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for entry := range watcher.Updates() {
				// A lagging C1 can still hold K's real put at 10 after the leader purged its
				// marker at 20. Inject it only after the actual reset tainted this invocation,
				// before C1's first retained delivery. No trusted placement evidence is altered.
				if entry != nil && entry.Revision() == 11 {
					updates <- old
				}
				updates <- entry
				if entry != nil && (entry.Revision() == 9 || entry.Revision() == 15) {
					if err := gate.loseConsumer(t, r.admin, r.kv); err != nil {
						t.Error(err)
						return
					}
					resets.Add(1)
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
	r.now.advance(time.Second)
	r.mono.advance(time.Second)
	if err := kvwatch.RereadOn(r.w, scripted(handle, step).handle(), kvwatch.Generation(r.w)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the same C0/C1/C2 invocation to complete", r.w.Following)
	r.holds(t, "K", "old")
	done := r.cache.completions()
	_, valid, anchor, _ := kvwatch.Certification(r.w)
	through, _, proof := kvwatch.Through(r.w)
	if resets.Load() != 2 || len(r.cache.reads()) != base+1 || done[len(done)-1].Certified || valid || anchor != 0 || through != 30 || !proof || !kvwatch.ShownAt(r.w).Equal(shown) {
		t.Fatalf("later create certified a stale snapshot: resets %d reads %+v complete %+v anchor %v/%d through %d proof %v shown %v", resets.Load(), r.cache.reads(), done, valid, anchor, through, proof, kvwatch.ShownAt(r.w))
	}
}
