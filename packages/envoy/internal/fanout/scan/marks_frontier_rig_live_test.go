//go:build natslive

// The helpers the ends frontier's tests share: the committed checkpoint and its ends_frontier_at at
// envoy_fanout's leader, a watch of every checkpoint a partition commits, and a partition whose
// steps the test's goroutine takes.

package scan_test

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// checkpointWatch is every checkpoint of one partition that landed since the watch began, in the
// order they landed, less each write of the value already there: a takeover's acquisition writes
// the checkpoint it found again, which no commit of the new owner made.
type checkpointWatch struct {
	mu     sync.Mutex
	landed []listenerwire.FanoutCheckpoint
}

// watchCheckpoints watches partition's checkpoint key in envoy_fanout as its operator, from its
// value now on, until the test ends; it answers once the watch holds that value.
func (w *world) watchCheckpoints(t *testing.T, partition uint32) *checkpointWatch {
	t.Helper()
	kv, err := w.ops.JetStream("KV_"+topology.FanoutStateBucket).KeyValue(testnats.Context(t), topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	watcher, err := kv.Watch(testnats.Context(t), listenerwire.CheckpointKey(partition), jetstream.IgnoreDeletes())
	if err != nil {
		t.Fatalf("watch partition %d's checkpoint: %v", partition, err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	cw := &checkpointWatch{}
	current := make(chan struct{})
	go func() {
		var once sync.Once
		var last []byte
		for entry := range watcher.Updates() {
			if entry == nil {
				once.Do(func() { close(current) })
				continue
			}
			if bytes.Equal(entry.Value(), last) {
				continue
			}
			last = entry.Value()
			checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](entry.Value())
			if err != nil {
				t.Errorf("decode a checkpoint of partition %d: %v", partition, err)
				continue
			}
			cw.mu.Lock()
			cw.landed = append(cw.landed, checkpoint)
			cw.mu.Unlock()
		}
	}()
	testwait.Receive(t, "the watch of partition's checkpoint to hold its value now", current)
	return cw
}

// all is every checkpoint that landed so far.
func (cw *checkpointWatch) all() []listenerwire.FanoutCheckpoint {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return append([]listenerwire.FanoutCheckpoint(nil), cw.landed...)
}

// firstPast waits for the first checkpoint that landed at or past seq, and answers it.
func (cw *checkpointWatch) firstPast(t *testing.T, seq uint64) listenerwire.FanoutCheckpoint {
	t.Helper()
	return testwait.Until(t, "a checkpoint at or past the source", func() (listenerwire.FanoutCheckpoint, bool) {
		for _, c := range cw.all() {
			if c.SourceSeq >= seq {
				return c, true
			}
		}
		return listenerwire.FanoutCheckpoint{}, false
	})
}

// setFrontier and clearedFrontier are awaitCommittedFrontier's usual conditions.
func setFrontier(at time.Time) bool     { return !at.IsZero() }
func clearedFrontier(at time.Time) bool { return at.IsZero() }

// requireFrontierFor fails the test where partition's committed checkpoint carries any frontier
// but at within d.
func (w *world) requireFrontierFor(t *testing.T, partition uint32, what string, at time.Time, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if got := w.committedFrontier(t, partition); !got.Equal(at) {
			t.Fatalf("%s: the committed checkpoint carries the frontier %s, want %s", what, got, at)
		}
	}
}

// lastSeq is ENVOY_NOTIFICATIONS' last sequence, read at its leader.
func (w *world) lastSeq(t *testing.T) uint64 {
	t.Helper()
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", bus.Stream, err)
	}
	return status.LastSequence
}

// sourceAt is ENVOY_NOTIFICATIONS' message at seq as a routed owner takes it, under identity.
func (w *world) sourceAt(t *testing.T, identity string, seq uint64) protocol.Source {
	t.Helper()
	msg, err := w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, ">", seq)
	if err != nil || msg.Sequence != seq {
		t.Fatalf("read %s's message at %d: %+v, %v", bus.Stream, seq, msg, err)
	}
	return protocol.Source{StreamID: identity, Seq: seq, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}
}

// firstSeq is ENVOY_NOTIFICATIONS' first retained sequence, read at its leader.
func (w *world) firstSeq(t *testing.T) uint64 {
	t.Helper()
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s's first sequence: %v", bus.Stream, err)
	}
	return status.FirstSequence
}

// routeThrough hands p, a routed owner of the world's one partition, every source after its last
// through seq, as the router routes them, and takes turns and commits until it has decided them
// all.
func (w *world) routeThrough(t *testing.T, p *scan.Partition, seq uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	for next := p.Seen() + 1; next <= seq; next++ {
		if err := p.Offer(w.sourceAt(t, p.Identity(), next)); err != nil {
			t.Fatalf("offer source %d: %v", next, err)
		}
	}
	testwait.Until(t, "the routed owner to decide and settle every source it was handed", func() (uint64, bool) {
		if err := p.Turn(ctx); err != nil {
			t.Fatalf("a turn: %v", err)
		}
		if err := p.CommitIfFull(ctx); err != nil {
			t.Fatalf("CommitIfFull: %v", err)
		}
		return p.Settled(), p.Settled() >= seq
	})
}

// checkpointRecord is partition's committed checkpoint at envoy_fanout's leader, false before the
// first.
func (w *world) checkpointRecord(t *testing.T, partition uint32) (listenerwire.FanoutCheckpoint, bool) {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutCheckpoint{}, false
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint, true
}

// committedFrontier is the ends_frontier_at of partition's committed checkpoint, zero for none.
func (w *world) committedFrontier(t *testing.T, partition uint32) time.Time {
	t.Helper()
	checkpoint, _ := w.checkpointRecord(t, partition)
	return checkpoint.EndsFrontierAt
}

// awaitCommittedFrontier waits until partition's committed checkpoint carries ok answering true for
// its ends_frontier_at, and answers that checkpoint.
func (w *world) awaitCommittedFrontier(t *testing.T, partition uint32, what string, ok func(time.Time) bool) listenerwire.FanoutCheckpoint {
	t.Helper()
	return testwait.Until(t, what, func() (listenerwire.FanoutCheckpoint, bool) {
		checkpoint, _ := w.checkpointRecord(t, partition)
		return checkpoint, ok(checkpoint.EndsFrontierAt)
	})
}

// stepped activates partition 0 of cfg on a connection of its own and runs nothing: the test's
// goroutine takes its steps, as the partition's goroutine.
func (w *marksWorld) stepped(t *testing.T, cfg scan.Config) *scan.Partition {
	t.Helper()
	p, _ := w.steppedVia(t, cfg)
	return p
}

// steppedVia is stepped, and answers the proxy the partition's connections go through.
func (w *marksWorld) steppedVia(t *testing.T, cfg scan.Config) (*scan.Partition, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as %s: %v", cfg.Holder, err)
	}
	t.Cleanup(p.Close)
	return p, proxy
}

// stepThrough takes p's copy steps until it has decided and settled every source through seq, then
// commits. A copy step waits for a source, so none is taken once every source is settled.
func stepThrough(t *testing.T, p *scan.Partition, seq uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	done := func() bool { return p.DecidedThrough() >= seq && p.Settled() >= seq }
	testwait.Until(t, "the owner to decide and settle every source through the last one stored", func() (uint64, bool) {
		if !done() {
			if err := p.CopyStep(ctx); err != nil {
				t.Fatalf("a copy step: %v", err)
			}
		}
		return p.Settled(), done()
	})
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step: %v", err)
	}
}

// drainUntil drains p's views hand-off until holding is what holdsEnds answers.
func drainUntil(t *testing.T, p *scan.Partition, what string, holding bool) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, what, func() (bool, bool) {
		p.DrainMarks(ctx)
		got := p.HoldsEnds()
		return got, got == holding
	})
}
