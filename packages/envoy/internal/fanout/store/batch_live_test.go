//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// An active owner commits its pending progress, the changed state keys and the checkpoint, in one
// state batch at each tick of its checkpoint interval, one second, on the fake clock its Run takes:
// the first tick is armed one second after Run starts, nothing is stored before it, and the batch
// at it stores the state key, the minute's recovery point and the checkpoint, in that order at
// consecutive sequences, together without writing the owner key. Each later tick is armed only
// once the work of the one before is done, and commits the progress made since; no later tick
// stores that minute's point again, and a tick with no progress, in a minute that already holds a
// recovery point, writes nothing.
func TestTheOwnerCheckpointsAtLeastOnceASecond(t *testing.T) {
	w := startWorld(t)
	const p = 0
	start := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	cfg := config(p, holderA)
	cfg.Clock = fake
	a, _, _ := w.acquire(t, 0, cfg)
	_, ownerRevision, _ := w.stateAt(t, store.OwnerKey(p))
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	go func() { _ = a.Run(ctx) }()

	s1 := w.source(t, p)
	key, value := contextKey(t, p), stateValue(t, s1)
	advanced := w.checkpointAt(t, a, nil, s1)
	if err := a.Advance(testnats.Context(t), advanced, map[string][]byte{key: value}); err != nil {
		t.Fatalf("progress through %d: %v", s1, err)
	}
	fake.AwaitArmedAt(t, "the first checkpoint tick", start.Add(time.Second))
	if checkpoint, ok := w.checkpoint(t, p); !ok || checkpoint.SourceSeq >= s1 {
		t.Fatalf("the checkpoint %+v is stored before its tick, want the one the owner key's creation stored, below %d", checkpoint, s1)
	}
	fake.Set(start.Add(time.Second))
	w.awaitCheckpoint(t, p, s1)
	stored, stateSeq, ok := w.stateAt(t, key)
	_, checkpointSeq, _ := w.stateAt(t, listenerwire.CheckpointKey(p))
	var covered uint64
	if advanced.CoveredCopySeq != nil {
		covered = *advanced.CoveredCopySeq
	}
	pointKey := pointKeyOf(p, advanced.MailboxStreamID, advanced.SourceStreamID, covered, start.Add(time.Second))
	_, pointSeq, pointed := w.stateAt(t, pointKey)
	if !ok || !bytes.Equal(stored, value) || !pointed || pointSeq != stateSeq+1 || checkpointSeq != pointSeq+1 {
		t.Fatalf("the batch stored %s = %q at %d, the recovery point %s at %d (present %t) and the checkpoint at %d; want %q, then the point, then the checkpoint, at consecutive sequences", key, stored, stateSeq, pointKey, pointSeq, pointed, checkpointSeq, value)
	}
	if _, revision, _ := w.stateAt(t, store.OwnerKey(p)); revision != ownerRevision {
		t.Fatalf("the state batch wrote the owner key: revision %d, want %d", revision, ownerRevision)
	}

	s2 := w.source(t, p)
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s2), nil); err != nil {
		t.Fatalf("progress through %d: %v", s2, err)
	}
	fake.AwaitArmedAt(t, "the second checkpoint tick", start.Add(2*time.Second))
	fake.Set(start.Add(2 * time.Second))
	w.awaitCheckpoint(t, p, s2)
	_, written, _ := w.stateAt(t, listenerwire.CheckpointKey(p))

	fake.AwaitArmedAt(t, "the third checkpoint tick", start.Add(3*time.Second))
	fake.Set(start.Add(3 * time.Second))
	fake.AwaitArmedAt(t, "the fourth checkpoint tick, armed once the third's work is done", start.Add(4*time.Second))
	if _, again, _ := w.stateAt(t, listenerwire.CheckpointKey(p)); again != written {
		t.Fatalf("a tick with no progress wrote the checkpoint again: revision %d, want %d", again, written)
	}
	if _, again, _ := w.stateAt(t, pointKey); again != pointSeq {
		t.Fatalf("a later tick stored the minute's recovery point %s again: at %d, want %d", pointKey, again, pointSeq)
	}
}

// awaitCheckpoint waits until partition's checkpoint holds seq.
func (w *world) awaitCheckpoint(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, "the checkpoint's state batch", func() (listenerwire.FanoutCheckpoint, bool) {
		checkpoint, ok := w.checkpoint(t, partition)
		return checkpoint, ok && checkpoint.SourceSeq == seq
	})
}

// A fault that ends fan-out's connection in the middle of a checkpoint batch, sent across its
// account's import of envoy_fanout's keys, stores none of the batch. Owner A's batch is a context's
// state key and the checkpoint; the proxy holds its commit once the state key's message has
// reached the stream, and the connection then ends. Neither the state key nor the checkpoint is
// stored then, nor once owner B has taken the partition over and committed its own batch.
func TestAFaultInTheMiddleOfACheckpointBatchStoresNoneOfIt(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, aJS, proxy := w.acquire(t, 0, config(p, holderA))
	s1 := w.source(t, p)
	key := contextKey(t, p)
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1), map[string][]byte{key: stateValue(t, s1)}); err != nil {
		t.Fatalf("progress through %d: %v", s1, err)
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(p)), "Nats-Batch-Commit")
	done := make(chan error, 1)
	go func() { done <- a.Checkpoint(testnats.Context(t)) }()
	select {
	case <-held.Held():
	case err := <-done:
		w.requireNoneOfTheBatch(t, p, key, s1)
		t.Fatalf("A's checkpoint batch ended before its commit was sent: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("A's checkpoint batch sent no commit")
	}
	aJS.Conn().Close()
	proxy.Cut()
	if err := testwait.Receive(t, "A's checkpoint batch to end with its connection", done); err == nil {
		t.Fatal("A's checkpoint batch reported a commit its connection never sent")
	}
	w.requireNoneOfTheBatch(t, p, key, s1)

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	s2 := w.source(t, p)
	if err := b.Advance(testnats.Context(t), w.checkpointAt(t, b, nil, s2), nil); err != nil {
		t.Fatalf("B's progress through %d: %v", s2, err)
	}
	if err := b.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("B's checkpoint batch: %v", err)
	}
	if checkpoint, ok := w.checkpoint(t, p); !ok || checkpoint.SourceSeq != s2 {
		t.Fatalf("partition %d's checkpoint after B's batch is %+v, want %d", p, checkpoint, s2)
	}
	if value, seq, ok := w.stateAt(t, key); ok {
		t.Fatalf("A's abandoned batch stored %s = %q at %d after B's batch", key, value, seq)
	}
}

// requireNoneOfTheBatch fails the test where key holds a value or partition's checkpoint is other
// than the one the owner key's creation stored, below through: the state batch that would have
// written them did not commit.
func (w *world) requireNoneOfTheBatch(t *testing.T, partition uint32, key string, through uint64) {
	t.Helper()
	if value, seq, ok := w.stateAt(t, key); ok {
		t.Fatalf("a part of the abandoned batch is stored: %s = %q at %d", key, value, seq)
	}
	if checkpoint, ok := w.checkpoint(t, partition); !ok || checkpoint.SourceSeq >= through {
		t.Fatalf("the abandoned batch stored partition %d's checkpoint %+v, want the one the owner key's creation stored, below %d", partition, checkpoint, through)
	}
}

// An owner acknowledges a source it pulled only once a state batch it committed carries a
// checkpoint at or past it: neither the source whose copy it stored nor the one with no recipients
// is acknowledged before its checkpoint is accepted. When B takes the key, A's batch past its
// accepted checkpoint is refused, and the source with no recipients stays unacknowledged on the
// durable, where the delivery to A holds it for an hour; B recovers A's accepted checkpoint, below
// that source, and reads the source directly from the stream when a later delivery skips it,
// rather than wait for its redelivery.
func TestNoAcknowledgementPassesTheAcceptedCheckpoint(t *testing.T) {
	w := startWorld(t, durable(0))
	const p = 0
	w.createDurable(t, p)
	a, aJS, _ := w.acquire(t, 0, config(p, holderA))
	sources := consumer(t, aJS, p)

	// s1 has a recipient, whose copy A stores; s2 has none.
	s1, s2 := w.source(t, p), w.source(t, p)
	m1, m2 := pull(t, sources), pull(t, sources)
	copied, err := w.copyUnder(t, aJS, p, s1, a.MailboxFence().Seq)
	if err != nil {
		t.Fatalf("A's copy of %d: %v", s1, err)
	}
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1, copied.Sequence), nil); err != nil {
		t.Fatalf("A's progress through %d: %v", s1, err)
	}
	if err := a.Hold(sequence(t, m1), ackOf(t, m1)); err != nil {
		t.Fatalf("hold %d: %v", s1, err)
	}
	if floor, _ := w.acked(t, p); floor != 0 {
		t.Fatalf("the acknowledgement floor is %d before any checkpoint is accepted, want 0", floor)
	}
	if err := a.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("A's checkpoint at %d: %v", s1, err)
	}
	if floor, _ := w.acked(t, p); floor != s1 {
		t.Fatalf("the acknowledgement floor is %d once the checkpoint at %d is accepted, want %d", floor, s1, s1)
	}

	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s2, copied.Sequence), nil); err != nil {
		t.Fatalf("A's progress through %d: %v", s2, err)
	}
	if err := a.Hold(sequence(t, m2), ackOf(t, m2)); err != nil {
		t.Fatalf("hold %d: %v", s2, err)
	}
	if floor, pending := w.acked(t, p); floor != s1 || pending != 1 {
		t.Fatalf("the floor is %d with %d pending while the checkpoint is at %d, want %d with the source at %d pending", floor, pending, s1, s1, s2)
	}

	b, bJS, _ := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	requireStop(t, "A's batch through the source with no recipients", a.Checkpoint(testnats.Context(t)), store.ErrStateWriteRefused)
	if floor, pending := w.acked(t, p); floor != s1 || pending != 1 {
		t.Fatalf("the floor is %d with %d pending after A stopped, want %d with the source at %d pending", floor, pending, s1, s2)
	}

	installBoth(t, b)
	bOwner, err := b.Activate(testnats.Context(t))
	if err != nil {
		t.Fatalf("B's activation: %v", err)
	}
	recovered, _ := w.checkpoint(t, p)
	if recovered.SourceSeq != s1 {
		t.Fatalf("B recovers the checkpoint at %d, want A's accepted %d", recovered.SourceSeq, s1)
	}
	s3 := w.source(t, p)
	m3 := pull(t, consumer(t, bJS, p))
	if got := sequence(t, m3); got != s3 {
		t.Fatalf("B's pull delivered %d, want %d: the source at %d waits for its delivery to A to lapse", got, s3, s2)
	}
	skipped, through, err := bOwner.ReadSkipped(testnats.Context(t), sourceSubjectOf(p), recovered.SourceSeq, s3)
	if err != nil {
		t.Fatalf("B's read of the sources its delivery skipped: %v", err)
	}
	if len(skipped) != 1 || skipped[0].Sequence != s2 || through != s3-1 {
		t.Fatalf("B read %d skipped sources (%+v) through %d, want the one at %d through %d", len(skipped), skipped, through, s2, s3-1)
	}
}

// A checkpoint's state batch that the stream answers as a wrong last sequence, 10071 and then
// 10164, decides nothing by itself: the owner reads the owner key at envoy_fanout's leader before it
// acts. While the key holds the owner's revision, the owner sends the batch again, five batches in
// all, each after its read, and then answers store.ErrWriteUnavailable: it goes on at its term,
// acknowledges nothing the refused checkpoint would cover and keeps its progress, which its next
// checkpoint commits and acknowledges. Once another term holds the key, the first refusal's read
// finds it and the owner stops (store.ErrStateWriteRefused).
func TestACheckpointRefusedAsAWrongLastSequenceReadsTheOwnerKeyFirst(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	for _, row := range []struct {
		name  string
		moved bool
	}{
		{"the owner key still the owner's", false},
		{"the owner key moved", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := uint32(0)
			if row.moved {
				p = 1
			}
			a, _, proxy := w.acquire(t, 0, config(p, holderA))
			s1 := w.source(t, p)
			if err := a.Advance(ctx, w.checkpointAt(t, a, nil, s1), nil); err != nil {
				t.Fatalf("A's progress through %d: %v", s1, err)
			}
			var acked atomic.Int32
			if err := a.Hold(s1, store.Delivery{Ack: func() error { acked.Add(1); return nil }}); err != nil {
				t.Fatalf("hold %d: %v", s1, err)
			}
			reads := proxy.RecordAnswers(fanouttest.StreamInfo(stateStream), filterOf(stateSubject(store.OwnerKey(p))))
			if row.moved {
				b, _, _ := w.contender(t, 1, config(p, holderB))
				defer b.Close()
				takeKey(t, b)
				requireStop(t, "A's checkpoint once B took the owner key", a.Checkpoint(ctx), store.ErrStateWriteRefused)
				if read := len(reads.Answers()); read != 1 || acked.Load() != 0 {
					t.Fatalf("A read the owner key %d times and acknowledged %d sources before it stopped, want 1 read and none", read, acked.Load())
				}
				return
			}
			refused := refuseWrites(proxy, stateSubject(listenerwire.CheckpointKey(p)), "")
			err := a.Checkpoint(ctx)
			refused.release()
			if !errors.Is(err, store.ErrWriteUnavailable) || a.Err() != nil {
				t.Fatalf("a checkpoint the stream answered as a wrong last sequence under the owner's revision answered %v with the owner's stop %v, want store.ErrWriteUnavailable and no stop", err, a.Err())
			}
			if sent, read := refused.sent(), len(reads.Answers()); sent != 5 || read != 5 || acked.Load() != 0 {
				t.Fatalf("A sent %d batches, read the owner key %d times and acknowledged %d sources, want 5 batches, each answered by a read, and none acknowledged", sent, read, acked.Load())
			}
			if err := a.Checkpoint(ctx); err != nil {
				t.Fatalf("A's next checkpoint: %v", err)
			}
			if acked.Load() != 1 {
				t.Fatalf("A acknowledged %d sources at its next checkpoint, want the one at %d", acked.Load(), s1)
			}
			w.awaitCheckpoint(t, p, s1)
		})
	}
}

func TestAnIdleReadinessBatchCarriesTheLastCheckpointAndCannotOutliveItsOwner(t *testing.T) {
	w := startWorld(t)
	a, _, proxy := w.acquire(t, 0, config(0, holderA))
	checkpoint, exists := w.checkpoint(t, 0)
	if !exists {
		t.Fatal("the active owner's checkpoint is missing")
	}
	checkpoint.SourceSeq = w.source(t, 0)
	checkpoint.Unknown = listenerwire.FanoutUnknown{"future_checkpoint": `{"kept":true}`}
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := w.ops.JetStream(stateStream).KeyValue(testnats.Context(t), "envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(testnats.Context(t), listenerwire.CheckpointKey(0), encoded); err != nil {
		t.Fatal(err)
	}
	a, _, proxy = w.acquire(t, 1, config(0, holderB))
	cw, err := a.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: 1})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint.OpenRebuild = &listenerwire.FanoutOpenRebuild{StreamID: checkpoint.SourceStreamID, RecoveryIDs: []string{"readiness-recovery"}}
	if err := cw.StoreOpenRebuild(testnats.Context(t), checkpoint); err != nil {
		t.Fatal(err)
	}
	committed, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0))
	body := []byte(`{"google":null,"oidc":null,"owner_phases":[{"slot":"0","phase":"active"}],"partitions":1,"service":"envoy-fanout","status":"healthy"}`)
	var acknowledged atomic.Int32
	if err := a.Hold(checkpoint.SourceSeq, store.Delivery{Ack: func() error { acknowledged.Add(1); return nil }}); err != nil {
		t.Fatal(err)
	}
	var previous uint64
	for range 2 {
		if err := a.PutReadiness(testnats.Context(t), body); err != nil {
			t.Fatalf("put idle readiness: %v", err)
		}
		stored, sequence, ok := w.stateAt(t, "readiness")
		if !ok || !bytes.Equal(stored, body) || sequence <= previous {
			t.Fatalf("idle readiness is %q at %d after %d; want the next stored batch", stored, sequence, previous)
		}
		previous = sequence
		current, _ := w.checkpoint(t, 0)
		if current.SourceSeq != checkpoint.SourceSeq || current.SourceStreamID != checkpoint.SourceStreamID {
			t.Fatalf("idle batch moved the checkpoint from %+v to %+v", checkpoint, current)
		}
		if raw, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0)); !bytes.Equal(raw, committed) {
			t.Fatalf("idle readiness changed the committed checkpoint: %s; want %s", raw, committed)
		}
	}
	refusedIdle := refuseWrites(proxy, stateSubject(listenerwire.CheckpointKey(0)), "")
	err = a.PutReadiness(testnats.Context(t), []byte(`{"stale":true}`))
	refusedIdle.release()
	if !errors.Is(err, store.ErrWriteUnavailable) {
		t.Fatalf("refused idle readiness: %v; want write unavailable", err)
	}
	through := checkpoint.SourceSeq
	checkpoint.OpenRebuild.Through = &through
	if err := cw.StoreOpenRebuild(testnats.Context(t), checkpoint); err != nil {
		t.Fatalf("a failed idle readiness batch prevents the rebuild's boundary: %v", err)
	}
	committed, _, _ = w.stateAt(t, listenerwire.CheckpointKey(0))
	if err := a.PutReadiness(testnats.Context(t), body); err != nil {
		t.Fatal(err)
	}
	if raw, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0)); !bytes.Equal(raw, committed) {
		t.Fatalf("idle readiness changed the rebuild's committed boundary: %s; want %s", raw, committed)
	}
	if n := acknowledged.Load(); n != 0 {
		t.Fatalf("idle readiness acknowledged %d sources before the first Advance; want none", n)
	}
	for _, pending := range []bool{false, true} {
		if pending {
			source := w.source(t, 0)
			if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, cw, source), nil); err != nil {
				t.Fatal(err)
			}
		}
		before, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0))
		held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(0)), "Nats-Batch-Commit")
		done := make(chan error, 1)
		go func() { done <- a.PutReadiness(testnats.Context(t), body) }()
		testwait.Receive(t, "readiness's checkpoint commit", held.Held())
		next := w.source(t, 0)
		advanced := make(chan error, 1)
		key := contextKey(t, 0)
		value := stateValue(t, next)
		nextCheckpoint := w.checkpointAt(t, a, cw, next)
		go func() {
			advanced <- a.Advance(testnats.Context(t), nextCheckpoint, map[string][]byte{key: value})
		}()
		if err := testwait.Receive(t, "progress while readiness's batch is on the network", advanced); err != nil {
			held.Release()
			t.Fatal(err)
		}
		if current, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0)); !bytes.Equal(current, before) {
			held.Release()
			t.Fatalf("readiness's uncommitted batch changed the checkpoint: %s; want %s", current, before)
		}
		held.Release()
		if err := testwait.Receive(t, "readiness and the queued progress to commit", done); err != nil {
			t.Fatal(err)
		}
		if current, _ := w.checkpoint(t, 0); current.SourceSeq != next || current.Unknown["future_checkpoint"] != `{"kept":true}` {
			t.Fatalf("readiness lost queued checkpoint %d or its unknown field: %+v", next, current)
		}
		raw, stateSeq, _ := w.stateAt(t, key)
		committed, checkpointSeq, _ := w.stateAt(t, listenerwire.CheckpointKey(0))
		if !bytes.Equal(raw, value) || checkpointSeq <= stateSeq {
			t.Fatalf("queued state at %d = %s, checkpoint at %d = %s; want state stored before its checkpoint", stateSeq, raw, checkpointSeq, committed)
		}
		if err := a.PutReadiness(testnats.Context(t), body); err != nil {
			t.Fatal(err)
		}
		if current, _, _ := w.stateAt(t, listenerwire.CheckpointKey(0)); !bytes.Equal(current, committed) {
			t.Fatalf("idle readiness changed the committed checkpoint: %s; want %s", current, committed)
		}
	}
	if n := acknowledged.Load(); n != 1 {
		t.Fatalf("normal progress acknowledged %d sources after readiness; want one", n)
	}
	refused := refuseWrites(proxy, stateSubject(listenerwire.CheckpointKey(0)), "")
	err = a.PutReadiness(testnats.Context(t), []byte(`{"stale":true}`))
	refused.release()
	if !errors.Is(err, store.ErrWriteUnavailable) {
		t.Fatalf("refused readiness: %v; want write unavailable", err)
	}
	uncertain, uncertainSeq, _ := w.stateAt(t, "readiness")
	if err := a.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if raw, seq, _ := w.stateAt(t, "readiness"); !bytes.Equal(raw, uncertain) || seq != uncertainSeq {
		t.Fatalf("a later checkpoint replayed uncertain readiness: %s at %d; before %s at %d", raw, seq, uncertain, uncertainSeq)
	}
	b, _, _ := w.contender(t, 2, config(0, holderC))
	takeKey(t, b)
	if err := a.PutReadiness(testnats.Context(t), body); !errors.Is(err, store.ErrStateWriteRefused) {
		t.Fatalf("superseded readiness put: %v; want owner-revision refusal", err)
	}
}
