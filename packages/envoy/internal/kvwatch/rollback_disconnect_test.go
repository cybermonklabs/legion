package kvwatch_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// loweringBracket answers the second stream read made through it (a re-read's bracket read after
// its create) with the stream one sequence lower under the same identity: what that read sees when
// the bucket's stream was restored behind the copy.
type loweringBracket struct {
	jetstream.JetStream
	calls   atomic.Int32
	lowered atomic.Bool
}

type loweredStream struct{ jetstream.Stream }

func (s loweredStream) CachedInfo() *jetstream.StreamInfo {
	info := *s.Stream.CachedInfo()
	if info.State.LastSeq > 0 {
		info.State.LastSeq--
	}
	return &info
}

func (s *loweringBracket) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if s.calls.Add(1) == 2 && err == nil {
		s.lowered.Store(true)
		return loweredStream{stream}, nil
	}
	return stream, err
}

// A re-read that began before a disconnect is held in its create until the reconnect's setup has
// read the stream; its post-create bracket read, made after the disconnect, then finds the stream
// back at a lower sequence and takes the rollback, which arms no read since its own watch is meant
// to read again. The re-read is refused for the disconnect; the reconnect, set up before the
// rollback, is released last. Want: the copy follows again with no self-health Rewatch.
func testRolledBackPreDisconnectReread(t *testing.T, resumed bool) {
	r := newResumeRig(t, []string{"a"}, nil)
	if !resumed {
		r.now.advance(resumeAge)
		r.mono.advance(resumeAge)
	}
	baseReads := len(r.cache.reads())
	generation, epoch := kvwatch.Generation(r.w), r.w.Epoch()
	candidate := newInstallCandidate()
	created, releaseCreate := make(chan struct{}), make(chan struct{})
	reread := scripted(r.handle, func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := candidate.step(ctx, kv, opts...)
		close(created)
		<-releaseCreate
		return watcher, err
	})
	streams := &loweringBracket{JetStream: r.handle.Streams()}
	rereadHandle := bus.NewKeyValue(r.handle.Legacy(), reread.handle().WatchHandle(), streams)
	rereadDone := make(chan error, 1)
	go func() { rereadDone <- kvwatch.RereadOn(r.w, rereadHandle, generation) }()
	wait(t, created, "the pre-disconnect reread's create to be held")

	r.w.Disconnected()
	reconnectMetadata := &heldAnswers{JetStream: r.handle.Streams()}
	setupTaken, releaseReconnect := reconnectMetadata.hold(t)
	reconnectDone := make(chan error, 1)
	go func() { reconnectDone <- kvwatch.WatchOn(r.w, reconnectMetadata.handle(r.handle)) }()
	wait(t, setupTaken, "the reconnect setup to read the stream")
	createReleased := false
	t.Cleanup(func() {
		if !createReleased {
			close(releaseCreate)
		}
		releaseReconnect()
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	before := r.w.ReadPoint()
	createReleased = true
	close(releaseCreate)
	if err := testwait.Receive(t, "the pre-disconnect reread to return", rereadDone); err != nil {
		t.Fatal(err)
	}
	after := r.w.ReadPoint()
	if !streams.lowered.Load() || after.ProofGeneration == before.ProofGeneration {
		t.Fatalf("the reread's bracket read did not take the rollback: lowered %v, proof generation %d -> %d", streams.lowered.Load(), before.ProofGeneration, after.ProofGeneration)
	}
	if reads := r.cache.reads(); len(reads) != baseReads {
		t.Fatalf("the refused reread began a read: %+v", reads)
	}
	releaseReconnect()
	if err := testwait.Receive(t, "the reconnect setup to return", reconnectDone); err != nil {
		t.Fatal(err)
	}
	t.Logf("after both returned: following %v, needs read %v, epoch %d (was %d), reads %d (was %d), point %+v", r.w.Following(), r.w.NeedsRead(), r.w.Epoch(), epoch, len(r.cache.reads()), baseReads, r.w.ReadPoint())
	advanced := 0
	testwait.Until(t, "the copy to follow again after the rollback with no self-health Rewatch", func() (bool, bool) {
		if r.w.Following() {
			return true, true
		}
		if advanced < 120 {
			advanced++
			r.now.advance(time.Second)
			r.mono.advance(time.Second)
		}
		return false, false
	})
	if r.w.Epoch() != epoch+1 {
		t.Fatalf("epoch %d after the rollback's repair, want %d", r.w.Epoch(), epoch+1)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// The same order, with the reconnect held past its setup and create, at its post-create bracket
// read, while the re-read takes the rollback: the reconnect's setup cannot see the rollback.
func testRolledBackPreDisconnectRereadLateReconnect(t *testing.T, resumed bool) {
	r := newResumeRig(t, []string{"a"}, nil)
	if !resumed {
		r.now.advance(resumeAge)
		r.mono.advance(resumeAge)
	}
	baseReads := len(r.cache.reads())
	generation, epoch := kvwatch.Generation(r.w), r.w.Epoch()
	candidate := newInstallCandidate()
	created, releaseCreate := make(chan struct{}), make(chan struct{})
	reread := scripted(r.handle, func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := candidate.step(ctx, kv, opts...)
		close(created)
		<-releaseCreate
		return watcher, err
	})
	streams := &loweringBracket{JetStream: r.handle.Streams()}
	rereadHandle := bus.NewKeyValue(r.handle.Legacy(), reread.handle().WatchHandle(), streams)
	rereadDone := make(chan error, 1)
	go func() { rereadDone <- kvwatch.RereadOn(r.w, rereadHandle, generation) }()
	wait(t, created, "the pre-disconnect reread's create to be held")

	r.w.Disconnected()
	reconnectStreams := &heldSecondMetadata{JetStream: r.handle.Streams(), entered: make(chan struct{}), release: make(chan struct{})}
	reconnectReleased := false
	reconnectDone := make(chan error, 1)
	go func() {
		reconnectDone <- kvwatch.WatchOn(r.w, bus.NewKeyValue(r.handle.Legacy(), r.handle.WatchHandle(), reconnectStreams))
	}()
	wait(t, reconnectStreams.entered, "the reconnect's post-create bracket read to be held")
	createReleased := false
	t.Cleanup(func() {
		if !createReleased {
			close(releaseCreate)
		}
		if !reconnectReleased {
			close(reconnectStreams.release)
		}
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	before := r.w.ReadPoint()
	createReleased = true
	close(releaseCreate)
	if err := testwait.Receive(t, "the pre-disconnect reread to return", rereadDone); err != nil {
		t.Fatal(err)
	}
	after := r.w.ReadPoint()
	if !streams.lowered.Load() || after.ProofGeneration == before.ProofGeneration {
		t.Fatalf("the reread's bracket read did not take the rollback: lowered %v, proof generation %d -> %d", streams.lowered.Load(), before.ProofGeneration, after.ProofGeneration)
	}
	if reads := r.cache.reads(); len(reads) != baseReads {
		t.Fatalf("the refused reread began a read: %+v", reads)
	}
	reconnectReleased = true
	close(reconnectStreams.release)
	if err := testwait.Receive(t, "the reconnect setup to return", reconnectDone); err != nil {
		t.Fatal(err)
	}
	t.Logf("after both returned: following %v, needs read %v, epoch %d (was %d), reads %d (was %d), point %+v", r.w.Following(), r.w.NeedsRead(), r.w.Epoch(), epoch, len(r.cache.reads()), baseReads, r.w.ReadPoint())
	advanced := 0
	testwait.Until(t, "the copy to follow again after the rollback with no self-health Rewatch", func() (bool, bool) {
		if r.w.Following() {
			return true, true
		}
		if advanced < 120 {
			advanced++
			r.now.advance(time.Second)
			r.mono.advance(time.Second)
		}
		return false, false
	})
	if r.w.Epoch() != epoch+1 {
		t.Fatalf("epoch %d after the rollback's repair, want %d", r.w.Epoch(), epoch+1)
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

func TestTesterLateReconnectAfterRolledBackRereadResumed(t *testing.T) {
	testRolledBackPreDisconnectRereadLateReconnect(t, true)
}

func TestTesterLateReconnectAfterRolledBackRereadFull(t *testing.T) {
	testRolledBackPreDisconnectRereadLateReconnect(t, false)
}

func TestTesterARolledBackPreDisconnectRereadLeavesARepairResumed(t *testing.T) {
	testRolledBackPreDisconnectReread(t, true)
}

func TestTesterARolledBackPreDisconnectRereadLeavesARepairFull(t *testing.T) {
	testRolledBackPreDisconnectReread(t, false)
}
