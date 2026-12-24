//go:build natslive

package store_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// endsStreamName is envoy_session_ends' stream.
const endsStreamName = "KV_" + native.EndsBucket

// takes is what an end reader took, by key, in order.
type takes struct {
	mu  sync.Mutex
	all []store.EndDelivery
}

func (k *takes) take(d store.EndDelivery) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.all = append(k.all, d)
}

// of is how many times the reader took key.
func (k *takes) of(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, d := range k.all {
		if d.Key == key {
			n++
		}
	}
	return n
}

// endsWorld is a store world with the mark stores, partition 0's owner and its end durable.
type endsWorld struct {
	*world
	owner *store.Owner
	proxy *testnats.Proxy
}

func startEndsWorld(t *testing.T) *endsWorld {
	t.Helper()
	w := startWorldOf(t, fanouttest.Options{Marks: true})
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	return &endsWorld{world: w, owner: owner, proxy: proxy}
}

// putEnd puts an end (a) of binding 1 at n on key as the operator and returns its sequence.
func (w *endsWorld) putEnd(t *testing.T, key string, n uint64) uint64 {
	t.Helper()
	value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: native.MarkEndCaseA, N: n, Actor: "actor-1", BindingGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := w.ops.JetStream(endsStreamName).Publish(testnats.Context(t), "$KV."+native.EndsBucket+"."+key, value)
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return ack.Sequence
}

// steal takes the next delivery of partition 0's end durable on the operator's connection, as a
// former owner's outstanding pull takes one, and reports whether one came.
func (w *endsWorld) steal(t *testing.T) bool {
	consumer, err := w.ops.JetStream(endsStreamName).Consumer(testnats.Context(t), endsStreamName, scan.EndReaderConsumerConfig(0).Durable)
	if err != nil {
		return false
	}
	_, err = consumer.Next(jetstream.FetchMaxWait(300 * time.Millisecond))
	return err == nil
}

// readEnds starts partition 0's end reader with hooks.
func (w *endsWorld) readEnds(t *testing.T, hooks store.EndReaderHooks) (*store.EndReader, *takes) {
	t.Helper()
	got := &takes{}
	r, err := w.owner.ReadEnds(testnats.Context(t), got.take, hooks)
	if err != nil {
		t.Fatalf("start the end reader: %v", err)
	}
	t.Cleanup(r.Stop)
	return r, got
}

func ownerKey(sid string) string { return native.EndKeyPrefix + "theorem-session." + sid }

// The end reader reads every end key again at each reset (ReadAgain), and takes again a key it had
// already taken; a former owner's outstanding pull, which takes a delivery between two of the
// reader's, makes it reset to 1, so it takes every key; one that takes the only end put after the
// reader's start leaves it to the reset once the longest pull expiry has passed since the start; a
// delivery lost on its way with no later put comes again at the reader's reset to the sequence after
// its last take, once the reader's check of the stream's last sequence shows it below; where the
// original delivery and the first such reset's are both lost, a new forward reset after the next
// check delivers the end, taken once; and the held read's barrier key, then a deleted newest end key,
// at the stream's last sequence make no received end come again and cost at most one forward reset
// each check interval.
func TestTheEndReaderReadsAgainAtEachReset(t *testing.T) {
	t.Parallel()
	t.Run("a reset reads every key again", func(t *testing.T) {
		t.Parallel()
		w := startEndsWorld(t)
		k1, k2 := ownerKey("ses_reset_1"), ownerKey("ses_reset_2")
		w.putEnd(t, k1, 1)
		w.putEnd(t, k2, 1)
		r, got := w.readEnds(t, store.EndReaderHooks{})
		testwait.Until(t, "both end keys taken", func() (int, bool) { return got.of(k1) + got.of(k2), got.of(k1) >= 1 && got.of(k2) >= 1 })
		before := [2]int{got.of(k1), got.of(k2)}
		r.ReadAgain()
		testwait.Until(t, "both end keys taken again after the reset", func() ([2]int, bool) {
			now := [2]int{got.of(k1), got.of(k2)}
			return now, now[0] > before[0] && now[1] > before[1]
		})
	})
	t.Run("a former owner's pull resets the reader to 1", func(t *testing.T) {
		t.Parallel()
		w := startEndsWorld(t)
		k1, k2 := ownerKey("ses_former_1"), ownerKey("ses_former_2")
		var stolen atomic.Bool
		hooks := store.EndReaderHooks{BeforePull: func(uint32) {
			if !stolen.Load() {
				w.putEnd(t, k1, 1)
				w.putEnd(t, k2, 1)
				stolen.Store(w.steal(t))
			}
		}}
		_, got := w.readEnds(t, hooks)
		testwait.Until(t, "the stolen end key taken after the reset to 1", func() (int, bool) { return got.of(k1), stolen.Load() && got.of(k1) >= 1 && got.of(k2) >= 1 })
	})
	t.Run("a deposed owner's pull takes the one end put after the start", func(t *testing.T) {
		t.Parallel()
		w := startEndsWorld(t)
		k1 := ownerKey("ses_expiry_1")
		var stolen atomic.Bool
		hooks := store.EndReaderHooks{BeforePull: func(uint32) {
			if !stolen.Load() {
				w.putEnd(t, k1, 1)
				stolen.Store(w.steal(t))
			}
		}}
		start := time.Now()
		_, got := w.readEnds(t, hooks)
		testwait.Until(t, "the stolen end key taken again", func() (int, bool) { return got.of(k1), stolen.Load() && got.of(k1) >= 1 })
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("the stolen end key was taken %s after the reader's start, want it at the reset once the longest pull expiry has passed, before the first check of the stream's tail a minute on", took)
		}
	})
	for _, losses := range []int{1, 2} {
		t.Run(map[int]string{1: "a lost delivery with no later put", 2: "the delivery and the first forward reset's both lost"}[losses], func(t *testing.T) {
			t.Parallel()
			w := startEndsWorld(t)
			k1, k2 := ownerKey("ses_lost_1"), ownerKey("ses_lost_2")
			w.putEnd(t, k1, 1)
			var steals atomic.Int32
			var armed, put atomic.Bool
			hooks := store.EndReaderHooks{CheckEvery: time.Second, BeforePull: func(uint32) {
				if !armed.Load() || int(steals.Load()) >= losses {
					return
				}
				if !put.Swap(true) {
					w.putEnd(t, k2, 1)
				}
				if w.steal(t) {
					steals.Add(1)
				}
			}}
			_, got := w.readEnds(t, hooks)
			testwait.Until(t, "the first end key taken", func() (int, bool) { return got.of(k1), got.of(k1) >= 1 })
			time.Sleep(2 * store.EndPullExpiry)
			first := got.of(k1)
			armed.Store(true)
			testwait.Until(t, "the lost end key taken after a forward reset", func() (int, bool) { return got.of(k2), got.of(k2) >= 1 })
			if n := int(steals.Load()); n != losses {
				t.Fatalf("the test lost %d deliveries of the second end key, want %d", n, losses)
			}
			time.Sleep(2 * time.Second)
			if n := got.of(k2); n != 1 {
				t.Errorf("the lost end key was taken %d times, want once", n)
			}
			if n := got.of(k1); n != first {
				t.Errorf("the first end key was taken %d times, %d before the losses: no received end comes again", n, first)
			}
		})
	}
	t.Run("an unmatched barrier key at the tail", func(t *testing.T) {
		t.Parallel()
		w := startEndsWorld(t)
		k1 := ownerKey("ses_barrier_1")
		w.putEnd(t, k1, 1)
		if _, err := w.ops.JetStream(endsStreamName).Publish(testnats.Context(t), "$KV."+native.EndsBucket+".hold.barrier", []byte("barrier")); err != nil {
			t.Fatalf("put the held read's barrier key: %v", err)
		}
		resets := w.proxy.RecordAnswers("$JS.API.CONSUMER.RESET."+endsStreamName+"."+scan.EndReaderConsumerConfig(0).Durable, "")
		_, got := w.readEnds(t, store.EndReaderHooks{CheckEvery: time.Second})
		testwait.Until(t, "the end key taken", func() (int, bool) { return got.of(k1), got.of(k1) >= 1 })
		time.Sleep(2 * store.EndPullExpiry)
		first, before := got.of(k1), len(resets.Answers())
		start := time.Now()
		time.Sleep(4 * time.Second)
		elapsed := time.Since(start)
		if n, most := len(resets.Answers())-before, 1+int(elapsed/time.Second); n > most {
			t.Errorf("the reader reset its durable %d times in %s, want at most %d: one forward reset each check interval", n, elapsed, most)
		}
		if n := got.of(k1); n != first {
			t.Errorf("the end key was taken %d times, %d before: no received end comes again", n, first)
		}
	})
}

// The end reader reads only the end keys: the held read's barrier key, put between two end keys,
// is never handed to the step, and the end durable the rig provisions, as nativeaccounts' crossings
// name it, is scan.EndReaderConsumerConfig.
func TestTheEndReaderReadsOnlyEndKeys(t *testing.T) {
	t.Parallel()
	w := startEndsWorld(t)
	want := scan.EndReaderConsumerConfig(0)
	consumer, err := w.ops.JetStream(endsStreamName).Consumer(testnats.Context(t), endsStreamName, want.Durable)
	if err != nil {
		t.Fatalf("read the end durable %s: %v", want.Durable, err)
	}
	got := consumer.CachedInfo().Config
	if got.FilterSubject != want.FilterSubject || got.AckPolicy != want.AckPolicy || got.DeliverPolicy != want.DeliverPolicy || got.InactiveThreshold != want.InactiveThreshold {
		t.Errorf("the provisioned end durable is %+v, want scan.EndReaderConsumerConfig(0) %+v", got, want)
	}
	k1, k2 := ownerKey("ses_only_1"), ownerKey("ses_only_2")
	w.putEnd(t, k1, 1)
	if _, err := w.ops.JetStream(endsStreamName).Publish(testnats.Context(t), "$KV."+native.EndsBucket+".hold.barrier", []byte("barrier")); err != nil {
		t.Fatalf("put the held read's barrier key: %v", err)
	}
	w.putEnd(t, k2, 1)
	_, taken := w.readEnds(t, store.EndReaderHooks{})
	testwait.Until(t, "both end keys taken", func() (int, bool) { return taken.of(k2), taken.of(k1) >= 1 && taken.of(k2) >= 1 })
	if n := taken.of("hold.barrier"); n != 0 {
		t.Errorf("the reader handed the step the barrier key %d times, want never", n)
	}
}
