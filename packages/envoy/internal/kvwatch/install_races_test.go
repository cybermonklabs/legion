package kvwatch_test

import (
	"context"
	"fmt"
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

type installCandidate struct {
	jetstream.KeyWatcher
	ctx     context.Context
	stops   atomic.Int32
	stopped chan struct{}
	once    sync.Once
}

func newInstallCandidate() *installCandidate {
	return &installCandidate{stopped: make(chan struct{})}
}

func (c *installCandidate) step(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.WatchAll(ctx, opts...)
	if err != nil {
		return nil, err
	}
	c.KeyWatcher, c.ctx = watcher, ctx
	return c, nil
}

func (c *installCandidate) Stop() error {
	c.stops.Add(1)
	err := c.KeyWatcher.Stop()
	c.once.Do(func() { close(c.stopped) })
	return err
}

func (c *installCandidate) requireRetired(t *testing.T) {
	t.Helper()
	wait(t, c.stopped, "the discarded candidate's Stop to return")
	eventually(t, "the discarded candidate's subscription context to end", func() bool { return c.ctx.Err() != nil })
	if got := c.stops.Load(); got != 1 {
		t.Fatalf("discarded candidate stopped %d times, want exactly once", got)
	}
}

func heldInstallMetadata(t *testing.T, kv bus.KeyValue) (*heldSecondMetadata, func()) {
	t.Helper()
	streams := &heldSecondMetadata{JetStream: kv.Streams(), entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(streams.release) }) }
	t.Cleanup(release)
	return streams, release
}

func TestAPreDisconnectRereadCannotSupersedeTheReconnect(t *testing.T) {
	for _, resumed := range []bool{true, false} {
		name := "full"
		if resumed {
			name = "resumed"
		}
		t.Run(name, func(t *testing.T) {
			r := newResumeRig(t, []string{"a"}, nil)
			if !resumed {
				r.now.advance(resumeAge)
				r.mono.advance(resumeAge)
			}
			baseReads, baseCompleted := len(r.cache.reads()), len(r.cache.completions())
			generation, epoch := kvwatch.Generation(r.w), r.w.Epoch()
			creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
			candidate := newInstallCandidate()
			reread := scripted(r.handle, candidate.step)
			streams, releaseReread := heldInstallMetadata(t, r.handle)
			rereadHandle := bus.NewKeyValue(r.handle.Legacy(), reread.handle().WatchHandle(), streams)
			rereadDone := make(chan error, 1)
			go func() { rereadDone <- kvwatch.RereadOn(r.w, rereadHandle, generation) }()
			wait(t, streams.entered, "the pre-disconnect reread's post-create metadata answer to be held")
			if streams.calls.Load() != 2 || reread.watches() != 1 {
				t.Fatalf("reread gate did not follow its create: metadata %d, watches %d", streams.calls.Load(), reread.watches())
			}

			r.w.Disconnected()
			reconnectMetadata := &heldAnswers{JetStream: r.handle.Streams()}
			setupTaken, releaseReconnect := reconnectMetadata.hold(t)
			reconnectDone := make(chan error, 1)
			go func() { reconnectDone <- kvwatch.WatchOn(r.w, reconnectMetadata.handle(r.handle)) }()
			wait(t, setupTaken, "the reconnect setup to take its old-generation point")
			reconnectRead := r.w.StreamReads()
			if got := kvwatch.Generation(r.w); got != generation {
				t.Fatalf("reconnect setup took generation %d, want still-current generation %d", got, generation)
			}
			t.Cleanup(func() {
				releaseReread()
				releaseReconnect()
				r.w.Stop()
				r.w.End(testwait.Context(t))
			})

			releaseReread()
			if err := testwait.Receive(t, "the pre-disconnect reread to retire", rereadDone); err != nil {
				t.Fatal(err)
			}
			if reads := r.cache.reads(); len(reads) != baseReads || kvwatch.Generation(r.w) != generation || candidate.stops.Load() != 1 {
				t.Fatalf("pre-disconnect reread called BeginRead or escaped retirement: reads %+v, generation %d, stops %d; want no install and one stop before reconnect release", reads, kvwatch.Generation(r.w), candidate.stops.Load())
			}
			candidate.requireRetired(t)
			releaseReconnect()
			if err := testwait.Receive(t, "the reconnect setup to install without self-health", reconnectDone); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the reconnect read to complete without another Rewatch", r.w.Following)
			reads, completed := r.cache.reads(), r.cache.completions()
			last := reads[len(reads)-1]
			if len(reads) != baseReads+1 || len(completed) != baseCompleted+1 || last.StreamRead != reconnectRead || last.Resumed != resumed || last.Epoch != epoch {
				t.Fatalf("reconnect did not own the replacement: reads %+v, completions %+v, want stream read %d, resumed %v, unchanged epoch %d", reads, completed, reconnectRead, resumed, epoch)
			}
			got := creates.Take(t)
			if len(got) != 2 || got[0].DeliverPolicy != "last_per_subject" {
				t.Fatalf("creates %+v, want one discarded full candidate and one reconnect candidate", got)
			}
			if resumed && (got[1].DeliverPolicy != "by_start_sequence" || got[1].OptStartSeq != 2) {
				t.Fatalf("reconnect did not resume after the certified revision: %+v", got[1])
			}
			if !resumed && got[1].DeliverPolicy != "last_per_subject" {
				t.Fatalf("expired reconnect did not read in full: %+v", got[1])
			}
			eventually(t, "only the reconnect consumer to remain", func() bool { return len(testConsumers(t, testwait.Context(t), r.handle)) == 1 })
			r.put(t, "later", "live")
			r.holds(t, "later", "live")
		})
	}
}

func TestAFullSetupPredatingRollbackRetriesBeforeBeginRead(t *testing.T) {
	logger, logs := jsonLogger(t)
	r := newRollbackRigWith(t, certifyingRollback(rollbackSetup{options: []kvwatch.Option{kvwatch.WithLogger(logger)}}))
	eventually(t, "the initial certified whole read", r.w.Following)
	candidate := newInstallCandidate()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	step := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return candidate.step(ctx, kv, opts...)
	}
	setup := scripted(r.kv, step)
	metadata := &heldAnswers{JetStream: r.kv.Streams()}
	answered, releaseMetadata := metadata.hold(t)
	generation := kvwatch.Generation(r.w)
	finished := make(chan error, 1)
	go func() { finished <- kvwatch.RereadOn(r.w, metadata.handle(setup.handle()), generation) }()
	wait(t, answered, "the full setup's high stream answer before its certification budget is armed")
	if setup.watches() != 0 || len(r.cache.reads()) != 1 {
		t.Fatalf("setup metadata gate did not precede the create: watches %d, reads %+v", setup.watches(), r.cache.reads())
	}
	t.Cleanup(func() {
		releaseMetadata()
		let()
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	r.rollBack(t)
	r.observing()
	state, err := r.kv.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	releaseMetadata()
	wait(t, entered, "the full setup to decide on its stale high stream answer before the certification bracket")
	if setup.watches() != 1 || len(r.cache.reads()) != r.reads {
		t.Fatalf("create gate did not precede BeginRead: watches %d, reads %+v", setup.watches(), r.cache.reads())
	}
	point := r.w.ReadPoint()
	if !r.w.ObserveRollback(point, state) {
		t.Fatal("the same-identity rollback did not invalidate the held full setup")
	}
	r.requireRepairDue(t, "ObserveRollback")
	retained := r.timers.since(0)
	proofGeneration := r.w.ReadPoint().ProofGeneration
	let()
	if err := testwait.Receive(t, "the stale full candidate to retire and fresh setup to install", finished); err != nil {
		t.Fatal(err)
	}
	r.requireReplacement(t, "the fresh setup")
	candidate.requireRetired(t)
	if setup.watches() != 2 {
		t.Fatalf("full setup made %d watches, want the discarded candidate and its fresh replacement", setup.watches())
	}
	eventually(t, "the fresh lower-sequence full read to complete", r.w.Following)
	if completed := r.cache.completions(); len(completed) != r.completed+1 || completed[len(completed)-1].LastSeq != restoredRevision {
		t.Fatalf("stale full setup completed: %+v", completed)
	}
	value, _ := r.cache.value(rollbackKey)
	_, removed := r.cache.value(removedKey)
	_, kept := r.cache.value(keptKey)
	if value != revisionValue(restoredRevision) || removed || !kept {
		t.Fatalf("restored copy: K %q, removed key held %v, kept key held %v", value, removed, kept)
	}
	if r.w.ObserveRollback(r.w.ReadPoint(), state) {
		t.Fatal("the fresh setup retained the stale higher LastSeq as its rollback reference")
	}
	written, err := r.kv.Put(rollbackKey, []byte("later"))
	if err != nil || written != restoredRevision+1 {
		t.Fatalf("later write revision %d, error %v", written, err)
	}
	eventually(t, "the later restored-space write to replace K", func() bool { value, _ := r.cache.value(rollbackKey); return value == "later" })
	put, apply, evict := r.cache.preRollbackResults(r.w, r.epoch)
	if put != kvwatch.Dropped || apply != kvwatch.Dropped || evict != kvwatch.Dropped {
		t.Fatalf("old-epoch results: Put %v, Apply %v, Evict %v; want each Dropped", put, apply, evict)
	}
	kvwatch.Confirm(r.w)
	for _, callback := range retained {
		callback.fire()
	}
	kvwatch.Confirm(r.w)
	if r.w.ObserveRollback(point, state) || r.w.Epoch() != r.epoch+1 || r.w.ReadPoint().ProofGeneration != proofGeneration || !r.w.Following() || r.w.NeedsRead() {
		t.Fatalf("retained observations caused another rollback: point %+v, following %v, needs read %v", r.w.ReadPoint(), r.w.Following(), r.w.NeedsRead())
	}
	if reads := r.cache.reads(); len(reads) != r.reads+1 {
		t.Fatalf("retained callbacks began a second repair: %+v", reads)
	}
	for _, timer := range r.timers.armed(rereadNow) {
		if !timer.stopped.Load() {
			t.Fatal("another rollback repair remains armed")
		}
	}
	rollbacks := 0
	for _, line := range logs() {
		if _, observed := line["reference"]; observed && line["cause"] == kvwatch.WentBackCause {
			rollbacks++
		}
	}
	if rollbacks != 1 {
		t.Fatalf("logged %d rollback transitions, want one", rollbacks)
	}
	if got := r.creates.Take(t); len(got) != 2 || got[0].DeliverPolicy != "last_per_subject" || got[1].DeliverPolicy != "last_per_subject" {
		t.Fatalf("creates %+v, want only the discarded full candidate and one fresh full replacement", got)
	}
	eventually(t, "only the fresh rollback consumer to remain", func() bool { return len(testConsumers(t, testwait.Context(t), r.kv)) == 1 })
}

// A re-read whose setup predates a rollback sets up again with a fresh read of the stream, and that
// retry still reads for the generation the re-read was armed for: once a Rewatch has installed the
// rollback's new revision space and a second rollback has made the retry read the stream again at
// that newer generation, the retry installs nothing, and the second rollback's own re-read is the
// one read that follows.
func TestARereadsRetryInstallsOnlyForItsOwnGeneration(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	epoch, base, mark := r.w.Epoch(), len(r.cache.reads()), r.timers.count()
	observe := func(what string) {
		t.Helper()
		state, err := r.handle.ReadStreamState(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		state.LastSeq--
		if !r.w.ObserveRollback(r.w.ReadPoint(), state) {
			t.Fatalf("%s took no rollback", what)
		}
	}
	a := newFamilyHandle(r.handle)
	created, retried := newFamilyHold(t), newFamilyHold(t)
	// Its reads of the stream are its setup's, its bracket's after the create, and its retry's.
	a.createHold, a.holdAnswer = created, map[int]*familyHold{3: retried}
	generation := kvwatch.Generation(r.w)
	done := make(chan error, 1)
	go func() { done <- kvwatch.RereadOn(r.w, a.handle(), generation) }()
	wait(t, created.entered, "the re-read to be held at its create")
	observe("the first rollback")
	created.free()
	wait(t, retried.entered, "the re-read's retried setup read to be held")
	if err := kvwatch.WatchOn(r.w, r.handle); err != nil {
		t.Fatalf("the Rewatch: %v", err)
	}
	eventually(t, "the Rewatch's read of the new revision space to complete", r.w.Following)
	observe("the second rollback")
	retried.free()
	if err := testwait.Receive(t, "the re-read to return", done); err != nil {
		t.Fatal(err)
	}
	last := r.w.StreamReads()
	fired := map[*pendingWait]bool{}
	testwait.Until(t, "the second rollback's re-read to repair the copy", func() (string, bool) {
		if r.w.Following() {
			return "following", true
		}
		for _, armed := range r.timers.since(mark) {
			if !fired[armed] && !armed.stopped.Load() && armed.delay == rereadNow {
				fired[armed] = true
				armed.fire()
			}
		}
		return fmt.Sprintf("reads %+v", r.cache.reads()[base:]), false
	})
	reads := r.cache.reads()[base:]
	if len(reads) != 2 || reads[1].StreamRead <= last || r.w.Epoch() != epoch+2 {
		t.Fatalf("reads %+v with epoch %d: want the Rewatch's and then the second rollback's re-read, at epoch %d, and none of the retry's (stream reads through %d)",
			reads, r.w.Epoch(), epoch+2, last)
	}
}

// A whole read whose setup predates an anchor expiry, which invalidates the resume proof and takes
// no rollback, still installs with its one create: only a pending rollback makes a stale stream read
// the reference of a new revision space, so the read is not set up again. Its read began in the
// proof generation the expiry ended and cannot complete, so an armed re-read repairs the copy.
func TestAWholeReadOverAnExpiredProofInstallsWithoutASecondSetup(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	if _, _, resumable := kvwatch.Through(r.w); !resumable {
		t.Fatal("the first read left no resume proof")
	}
	r.put(t, "b", "b")
	r.holds(t, "b", "b")
	epoch := r.w.Epoch()
	a := newFamilyHandle(r.handle)
	created := newFamilyHold(t)
	a.createHold = created
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	done := make(chan error, 1)
	go func() { done <- kvwatch.RereadOn(r.w, a.handle(), kvwatch.Generation(r.w)) }()
	wait(t, created.entered, "the whole read to be held at its create")
	proof, mark := r.w.ReadPoint().ProofGeneration, r.timers.count()
	r.now.advance(101 * time.Second)
	r.mono.advance(101 * time.Second)
	kvwatch.Confirm(r.w)
	if point := r.w.ReadPoint(); point.ProofGeneration == proof || r.w.Epoch() != epoch {
		t.Fatalf("the anchor expiry left the point %+v at epoch %d: want the proof invalidated and no rollback (epoch %d)", point, r.w.Epoch(), epoch)
	}
	created.free()
	if err := testwait.Receive(t, "the whole read to return", done); err != nil {
		t.Fatal(err)
	}
	r.requireWholeRead(t, "the whole read over the expired proof", creates, "")
	if armed, _ := kvwatch.RereadTimer(r.w).(*pendingWait); r.w.Following() || armed == nil {
		t.Fatalf("following %v, re-read armed %v: want an armed re-read to own the repair of a read that cannot complete", r.w.Following(), armed != nil)
	}
	for _, wait := range r.timers.since(mark) {
		if !wait.stopped.Load() && wait.delay == rereadNow {
			wait.fire()
		}
	}
	eventually(t, "the re-read to repair the copy", r.w.Following)
	if r.w.Epoch() != epoch {
		t.Fatalf("epoch %d, want %d: no rollback was taken", r.w.Epoch(), epoch)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// A timer's re-read that takes a rollback on a newer generation's point and then fails hands the
// repair off: reread arms nothing again for a generation that moved, so the last setup to leave
// arms the one re-read that repairs the copy.
func TestAFailedRereadHandsOffTheRollbackItTookOnANewerGeneration(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	a := newFamilyHandle(r.handle)
	created := newFamilyHold(t)
	// Its reads of the stream are its setup's, its bracket's after the create, which is answered
	// lower, and the setup read of the whole read it goes on to, which fails.
	a.createHold, a.lowerAfter, a.failReads = created, true, map[int]bool{3: true}
	kvwatch.SetProbeHandle(r.w, a.handle())
	mark := r.timers.count()
	if !r.w.ReadAgain(r.w.ReadPoint(), "the test's re-read") {
		t.Fatal("ReadAgain armed no re-read")
	}
	armed := r.timers.since(mark)
	reread := armed[len(armed)-1]
	done := make(chan struct{})
	go func() {
		defer close(done)
		reread.fire()
	}()
	wait(t, created.entered, "the re-read to be held at its create")
	if err := kvwatch.WatchOn(r.w, r.handle); err != nil {
		t.Fatalf("the Rewatch: %v", err)
	}
	eventually(t, "the Rewatch's read to complete", r.w.Following)
	epoch, handOff := r.w.Epoch(), r.timers.count()
	created.free()
	wait(t, done, "the re-read to return")
	if lowered, failed := a.firedFaults(); lowered != 1 || failed != 1 {
		t.Fatalf("the re-read's bracket was answered lower %d times and its later read failed %d times, want once each", lowered, failed)
	}
	var due []*pendingWait
	for _, wait := range r.timers.since(handOff) {
		if !wait.stopped.Load() && wait.delay == rereadNow {
			due = append(due, wait)
		}
	}
	if r.w.Following() || r.w.NeedsRead() || len(due) != 1 {
		t.Fatalf("following %v, needs read %v, %d re-reads armed: want the rollback's repair handed to one armed re-read", r.w.Following(), r.w.NeedsRead(), len(due))
	}
	due[0].fire()
	eventually(t, "the handed-off re-read to repair the copy", r.w.Following)
	if r.w.Epoch() != epoch+1 {
		t.Fatalf("epoch %d, want %d: one revision space for the rollback", r.w.Epoch(), epoch+1)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// A Rewatch after a reported disconnect that leaves nothing installed hands its repair to a re-read
// through the handle it began on, never through the handle of the connection the disconnect ended,
// which here is closed for good.
func TestAHandOffAfterARewatchReadsThroughTheRewatchsConnection(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	old := newFamilyHandle(r.handle)
	old.closed = true
	kvwatch.SetProbeHandle(r.w, old.handle())
	r.w.Disconnected()
	b := newFamilyHandle(r.handle)
	held := newFamilyHold(t)
	b.bracket, b.lowerAfter = held, true
	mark := r.timers.count()
	done := make(chan error, 1)
	go func() { done <- kvwatch.WatchOn(r.w, b.handle()) }()
	wait(t, held.entered, "the Rewatch to be held at its post-create bracket read")
	// The resumed setup's deadline passes while it certifies, after its own bracket took the
	// rollback, so it installs nothing and returns nil.
	r.now.advance(resumeAge + time.Second)
	r.mono.advance(resumeAge + time.Second)
	held.free()
	if err := testwait.Receive(t, "the Rewatch to return", done); err != nil {
		t.Fatal(err)
	}
	if lowered, _ := b.firedFaults(); lowered != 1 {
		t.Fatalf("the Rewatch's bracket was answered lower %d times, want once", lowered)
	}
	if r.w.Following() || kvwatch.RereadTimer(r.w) == nil {
		t.Fatalf("following %v, re-read armed %v: want the repair handed to an armed re-read", r.w.Following(), kvwatch.RereadTimer(r.w) != nil)
	}
	epoch := r.w.Epoch()
	for _, wait := range r.timers.since(mark) {
		if !wait.stopped.Load() && wait.delay == rereadNow {
			wait.fire()
		}
	}
	eventually(t, "the handed-off re-read to repair the copy", r.w.Following)
	if err := r.w.Err(); err != nil {
		t.Fatalf("the hand-off recorded %v", err)
	}
	old.mu.Lock()
	reads := old.reads
	old.mu.Unlock()
	if reads != 0 || r.w.Epoch() != epoch+1 {
		t.Fatalf("%d stream reads through the closed handle and epoch %d: want none, and epoch %d", reads, r.w.Epoch(), epoch+1)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// A read that finds a reconnect itself (lifeEnded) after the reconnect hook's Rewatch began counts
// one more disconnect than the bus reported, and that count refuses the hook's Rewatch. The hook's
// Rewatch has begun, so the reconnect owes no other read: as the last setup to leave it hands the
// repair to an armed re-read. The re-read here is sent its stream read only once the connection is
// back, while the connection life it read is the one the reconnect ended, so its scan ends at the
// reconnect.
func TestAHandOffFollowsADisconnectAReadFoundAfterTheHooksRewatchBegan(t *testing.T) {
	server, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	r := startResumeRigOn(t, server, uri, proxy.URL(), []string{"a"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)})
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	eventually(t, "the first read's completion", r.w.Following)
	before := r.watched.Stats().Reconnects
	proxy.Cut()
	// The bus's report of the cut, which the listener's disconnect hook makes.
	r.w.Disconnected()
	reread := newFamilyHandle(r.handle)
	sent := newFamilyHold(t)
	reread.holdSend = map[int]*familyHold{1: sent}
	rereadDone := make(chan error, 1)
	go func() { rereadDone <- kvwatch.RereadOn(r.w, reread.handle(), kvwatch.Generation(r.w)) }()
	wait(t, sent.entered, "the re-read to read its connection's life and be held before its setup read")
	proxy.Restore()
	awaitReconnected(t, []*natsgo.Conn{r.watched}, []uint64{before})
	hook := newFamilyHandle(r.handle)
	answered := newFamilyHold(t)
	hook.holdAnswer = map[int]*familyHold{1: answered}
	hookDone := make(chan error, 1)
	go func() { hookDone <- kvwatch.WatchOn(r.w, hook.handle()) }()
	wait(t, answered.entered, "the hook's Rewatch to be held at its setup read's answer")
	sent.free()
	if err := testwait.Receive(t, "the re-read to return", rereadDone); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the re-read's scan to end at the reconnect it found", func() bool { return !kvwatch.Reading(r.w) })
	if r.w.Following() {
		t.Fatal("the re-read whose connection life the reconnect ended completed its read")
	}
	mark := r.timers.count()
	answered.free()
	if err := testwait.Receive(t, "the hook's Rewatch to return", hookDone); err != nil {
		t.Fatal(err)
	}
	var due []*pendingWait
	for _, wait := range r.timers.since(mark) {
		if !wait.stopped.Load() && wait.delay == rereadNow {
			due = append(due, wait)
		}
	}
	if r.w.Following() || r.w.NeedsRead() || len(due) != 1 {
		t.Fatalf("following %v, needs read %v, %d re-reads armed: want the hook's refused Rewatch to hand the repair to one armed re-read", r.w.Following(), r.w.NeedsRead(), len(due))
	}
	due[0].fire()
	eventually(t, "the handed-off re-read to repair the copy", r.w.Following)
	if err := r.w.Err(); err != nil {
		t.Fatalf("the hand-off recorded %v", err)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// A watcher whose re-read found its connection closed records a terminal error, which a Rewatch
// repairs (Err). A stale re-read that leaves afterwards hands nothing off: the copy needs a
// Rewatch, not a re-read through the closed handle.
func TestAWatcherWithATerminalErrorHandsNoRepairToAReread(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	stale := kvwatch.Generation(r.w)
	if err := kvwatch.WatchOn(r.w, r.handle); err != nil {
		t.Fatalf("the Rewatch: %v", err)
	}
	eventually(t, "the Rewatch's read to complete", r.w.Following)
	closed := newFamilyHandle(r.handle)
	closed.closed = true
	kvwatch.SetProbeHandle(r.w, closed.handle())
	mark := r.timers.count()
	if !r.w.ReadAgain(r.w.ReadPoint(), "the test's re-read") {
		t.Fatal("ReadAgain armed no re-read")
	}
	armed := r.timers.since(mark)
	armed[len(armed)-1].fire()
	if r.w.Err() == nil || r.w.Following() {
		t.Fatalf("Err %v, following %v: want the re-read through the closed handle to record a terminal error", r.w.Err(), r.w.Following())
	}
	mark = r.timers.count()
	if err := kvwatch.RereadOn(r.w, r.handle, stale); err != nil {
		t.Fatalf("the stale re-read: %v", err)
	}
	for _, wait := range r.timers.since(mark) {
		if wait.delay == rereadNow || wait.delay == kvwatch.RereadDelay {
			t.Fatalf("the stale re-read armed a re-read of %v; want the terminal error left to a Rewatch", wait.delay)
		}
	}
	if kvwatch.RereadTimer(r.w) != nil || r.w.Err() == nil {
		t.Fatalf("re-read armed %v, Err %v: want no re-read and the terminal error kept", kvwatch.RereadTimer(r.w) != nil, r.w.Err())
	}
	if err := kvwatch.WatchOn(r.w, r.handle); err != nil {
		t.Fatalf("the repairing Rewatch: %v", err)
	}
	eventually(t, "the Rewatch to repair the copy", r.w.Following)
}

// A re-read of the current generation that fails arms itself again after RereadDelay, and that
// re-arm is its repair's owner: the re-read hands no second re-read off as it leaves.
func TestAFailedRereadOfTheCurrentGenerationOwnsItsOwnRetry(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	failing := newFamilyHandle(r.handle)
	failing.failReads = map[int]bool{1: true}
	kvwatch.SetProbeHandle(r.w, failing.handle())
	state, err := r.handle.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	state.LastSeq--
	mark := r.timers.count()
	if !r.w.ObserveRollback(r.w.ReadPoint(), state) {
		t.Fatal("ObserveRollback took no rollback")
	}
	armed := r.timers.since(mark)
	if len(armed) != 1 || armed[0].delay != rereadNow {
		t.Fatalf("the rollback armed %d waits, want its one re-read", len(armed))
	}
	retry := r.timers.count()
	armed[0].fire()
	if _, failed := failing.firedFaults(); failed != 1 {
		t.Fatalf("the re-read's planted failure fired %d times, want once", failed)
	}
	var delays []time.Duration
	for _, wait := range r.timers.since(retry) {
		if wait.delay == rereadNow || wait.delay == kvwatch.RereadDelay {
			delays = append(delays, wait.delay)
		}
	}
	if len(delays) != 1 || delays[0] != kvwatch.RereadDelay {
		t.Fatalf("the failed re-read armed re-reads after %v, want its one retry after %v", delays, kvwatch.RereadDelay)
	}
}
