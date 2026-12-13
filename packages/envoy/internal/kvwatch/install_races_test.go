package kvwatch_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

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
