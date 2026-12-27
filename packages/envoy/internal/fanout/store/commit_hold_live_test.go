//go:build natslive

package store_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A writer hold that ends the owner's connection while a due checkpoint's state batch waits for its
// commit's answer decides nothing by itself: the batch had no answer, so the owner reads the owner
// key through the guard before it acts. Owner A, on a storage connection that reconnects and a fake
// clock, commits the checkpoint at s1 at its first tick and holds s1's delivery and then s2's; at
// its second tick the proxy holds back the commit of the batch that carries s2's checkpoint and a
// context's state key, and the hold ends every connection of every declared account but the
// operators' (fanouttest.Rig.HoldWriters).
//
// Where the hold outlasts the commit's wait, the proxy keeping A's connection cut, the owner key's
// read fails too, and the commit answers store.ErrWriteUnavailable: A keeps its term and its owner
// key's revision, stores nothing of the batch, keeps its checkpoint at s1 and acknowledges nothing
// past it. Once the hold is released, its next tick commits s2's checkpoint and acknowledges s2,
// and a copy of s3 under its mailbox fence lands.
//
// Where contender B takes the owner key while the commit is held back, the read after the
// commit's failure finds B's revision and A stops (store.ErrStateWriteRefused, naming
// store.ErrSuperseded), with nothing of the batch stored and nothing past s1 acknowledged.
func TestAWriterHoldDuringADueCommitStopsTheOwnerOnlyWhereItsKeyMoved(t *testing.T) {
	w := startWorld(t)
	for _, row := range []struct {
		name  string
		moved bool
	}{
		{"the hold cuts the commit", false},
		{"a contender moves the owner key while the commit fails", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := uint32(1)
			if row.moved {
				p = 0
			}
			start := time.Date(2026, 12, 21, 23, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			logs := &logtest.Recorder{}
			cfg := config(p, holderA)
			cfg.Clock, cfg.Logger = fake, slog.New(logs)
			a, conn, proxy := w.acquireReconnecting(t, 0, cfg)
			js := jetStream(t, conn)
			_, revision, _ := w.stateAt(t, store.OwnerKey(p))
			var acked atomic.Int32
			hold := func(seq uint64) {
				t.Helper()
				if err := a.Hold(seq, store.Delivery{Ack: func() error { acked.Add(1); return nil }}); err != nil {
					t.Fatalf("hold %d: %v", seq, err)
				}
			}
			// Run's context, as a replica's, names no deadline, so each request bounds itself.
			ctx, cancel := context.WithCancel(context.Background())
			ran, ended := make(chan error, 1), make(chan struct{})
			go func() {
				ran <- a.Run(ctx)
				close(ended)
			}()
			t.Cleanup(func() {
				cancel()
				<-ended
			})

			s1, s2, s3 := w.operatorSource(t, p), w.operatorSource(t, p), w.operatorSource(t, p)
			if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1), nil); err != nil {
				t.Fatalf("A's progress through %d: %v", s1, err)
			}
			hold(s1)
			fake.AwaitArmedAt(t, "the first checkpoint tick", start.Add(time.Second))
			fake.Set(start.Add(time.Second))
			w.awaitCheckpoint(t, p, s1)
			testwait.Until(t, "A's acknowledgement of s1", func() (int32, bool) { return acked.Load(), acked.Load() == 1 })

			key := contextKey(t, p)
			if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s2), map[string][]byte{key: stateValue(t, s2)}); err != nil {
				t.Fatalf("A's progress through %d: %v", s2, err)
			}
			if _, err := w.copyUnder(t, js, p, s2, a.MailboxFence().Seq); err != nil {
				t.Fatalf("A's copy of %d: %v", s2, err)
			}
			hold(s2)
			held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(p)), "Nats-Batch-Commit")
			fake.AwaitArmedAt(t, "the second checkpoint tick", start.Add(2*time.Second))
			fake.Set(start.Add(2 * time.Second))
			testwait.Receive(t, "the commit of the batch through s2, held back", held.Held())

			if row.moved {
				b, _, _ := w.contender(t, 1, config(p, holderB))
				defer b.Close()
				takeKey(t, b)
				w.rig.HoldWriters(t)
				held.Release()
				stop := requireStop(t, "A once B took the owner key under the commit the hold cut", testwait.Receive(t, "A's Run to return its stop", ran), store.ErrStateWriteRefused)
				if !errors.Is(stop, store.ErrSuperseded) {
					t.Fatalf("A's stop %v names no higher term: the read of the owner key did not decide it", stop)
				}
				w.requireNothingPast(t, p, key, s1, &acked)
				return
			}

			reconnects := conn.Stats().Reconnects
			proxy.Cut()
			held.Release()
			w.rig.HoldWriters(t)
			testwait.Until(t, "the commit the hold cut to answer", func() (string, bool) {
				if stop := a.Err(); stop != nil {
					return stop.Error(), true
				}
				return "no answer reported", reportedUnavailable(logs)
			})
			if stop := a.Err(); stop != nil {
				t.Fatalf("the commit the hold cut stopped A: %v; want store.ErrWriteUnavailable with A at its term", stop)
			}
			w.requireNothingPast(t, p, key, s1, &acked)
			if _, now, _ := w.stateAt(t, store.OwnerKey(p)); now != revision || a.Term() != 1 {
				t.Fatalf("the owner key is at revision %d with A at term %d after the hold, want A's revision %d at term 1", now, a.Term(), revision)
			}

			proxy.Restore()
			testwait.Until(t, "A's connection to reconnect after the hold's release", func() (uint64, bool) {
				return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
			})
			fake.AwaitArmedAt(t, "the third checkpoint tick", start.Add(3*time.Second))
			fake.Set(start.Add(3 * time.Second))
			w.awaitCheckpoint(t, p, s2)
			testwait.Until(t, "A's acknowledgement of s2", func() (int32, bool) { return acked.Load(), acked.Load() == 2 })
			if _, _, ok := w.stateAt(t, key); !ok {
				t.Fatalf("the commit after the release stored no %s", key)
			}
			if _, err := w.copyUnder(t, js, p, s3, a.MailboxFence().Seq); err != nil {
				t.Fatalf("A's copy of %d after the release: %v", s3, err)
			}
			if err := a.Err(); err != nil {
				t.Fatalf("A stopped: %v", err)
			}
		})
	}
}

// operatorSource stores a source on partition's subject as ENVOY_NOTIFICATIONS' operator, whose
// connection a writer hold leaves open (fanouttest.Rig.HoldWriters), and returns its sequence.
func (w *world) operatorSource(t *testing.T, partition uint32) uint64 {
	t.Helper()
	ack, err := w.ops.JetStream(bus.Stream).Publish(testnats.Context(t), sourceSubjectOf(partition), []byte(`{"test":"source"}`))
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a source on %s as the operator: %+v, %v", sourceSubjectOf(partition), ack, err)
	}
	return ack.Sequence
}

// requireNothingPast fails the test unless partition's checkpoint is still at committed, key holds
// no value and acked counted the one acknowledgement of committed's source: the batch the hold cut
// stored nothing, and nothing past the last committed checkpoint is acknowledged.
func (w *world) requireNothingPast(t *testing.T, partition uint32, key string, committed uint64, acked *atomic.Int32) {
	t.Helper()
	if checkpoint, ok := w.checkpoint(t, partition); !ok || checkpoint.SourceSeq != committed {
		t.Fatalf("partition %d's checkpoint is %+v after the hold, want the one at %d", partition, checkpoint, committed)
	}
	if value, seq, ok := w.stateAt(t, key); ok {
		t.Fatalf("the batch the hold cut stored %s = %q at %d", key, value, seq)
	}
	if n := acked.Load(); n != 1 {
		t.Fatalf("the owner acknowledged %d sources, want only the one at its checkpoint %d", n, committed)
	}
}

// reportedUnavailable reports whether logs hold a warning whose error is store.ErrWriteUnavailable.
func reportedUnavailable(logs *logtest.Recorder) bool {
	return slices.ContainsFunc(logs.Records(), func(r slog.Record) bool {
		unavailable := false
		r.Attrs(func(attr slog.Attr) bool {
			err, ok := attr.Value.Any().(error)
			unavailable = unavailable || ok && errors.Is(err, store.ErrWriteUnavailable)
			return true
		})
		return r.Level == slog.LevelWarn && unavailable
	})
}
