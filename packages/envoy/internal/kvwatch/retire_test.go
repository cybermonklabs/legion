package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// natsFirstHeartbeatCheck is when nats.go first checks an ordered consumer's idle heartbeats after
// its create: two 5 s heartbeat intervals (nats.go v1.55.0 js.go, orderedHeartbeatsInterval and
// hbcThresh). A check that heard nothing makes the consumer again from the record after the last
// one delivered, the stream's first sequence for a read that delivered none.
const natsFirstHeartbeatCheck = 10 * time.Second

// A watcher given a re-read backoff, and no scan idle timeout of its own, times a stalled scan out
// before nats.go first checks the read's consumer, so the retire that follows the time-out deletes
// that consumer before nats.go makes it again from the stream's first sequence, a walk the backoff
// does not hold back. The backoff option sets the timeout itself, so no caller pairs the backoff
// with the 10 s default.
func TestABackoffWatcherTimesAStalledScanOutBeforeNatsGoChecksItsConsumer(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one")
	timers := &pending{}
	w := kvwatch.New("test cache", scripted(kv, stallsAfter(0)).handle(), newSeen(), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithStreamProbeInterval(0), kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's scan idle wait", func() bool { return len(timers.idleWaits()) > 0 })
	if idle := timers.idleWaits()[0].delay; idle >= natsFirstHeartbeatCheck {
		t.Fatalf("the backoff watcher's scan idle wait is %v, want under nats.go's first heartbeat check at %v", idle, natsFirstHeartbeatCheck)
	}
}

// retirementBarriers counts barrier writes and records their goroutine, so a released
// replacedBeforeAck can be observed through its return and the consumer's next parked select.
type retirementBarriers struct {
	jetstream.JetStream
	writes atomic.Int64
	writer atomic.Uint64
	err    error
}

func (b *retirementBarriers) PublishMsg(ctx context.Context, msg *natsgo.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	b.writes.Add(1)
	b.writer.Store(goroutinetest.ID())
	ack, err := b.JetStream.PublishMsg(ctx, msg, opts...)
	if b.err != nil {
		return nil, b.err
	}
	return ack, err
}

// retirementCallbacksTaken waits for this consumer, not a span of time: after the barrier writer
// has returned, a consumer parked in consume's select has taken every ready acknowledgment and
// idle signal. A select inside a stream request does not count: the callback is still running.
func retirementCallbacksTaken(t *testing.T, consumer, writer uint64) {
	t.Helper()
	consumerHeader := fmt.Sprintf("goroutine %d [select", consumer)
	writerHeader := fmt.Sprintf("goroutine %d ", writer)
	eventually(t, "the old consumer to take its pending callbacks and park again", func() bool {
		parked := false
		for _, trace := range goroutinetest.Traces() {
			if writer != 0 && strings.HasPrefix(trace, writerHeader) {
				return false
			}
			_, stack, _ := strings.Cut(trace, "\n")
			if strings.HasPrefix(trace, consumerHeader) &&
				strings.HasPrefix(stack, "github.com/sjawhar/envoy/internal/kvwatch.(*Watcher).consume(") {
				parked = true
			}
		}
		return parked
	})
}

func TestARetiredReadIgnoresLateSettlementCallbacks(t *testing.T) {
	for _, prior := range []bool{false, true} {
		for _, acknowledgment := range []string{"error", "success", "scan-end nil"} {
			for _, afterInstall := range []bool{false, true} {
				if acknowledgment == "scan-end nil" && afterInstall {
					continue // The nil must arrive while the retired generation is still current.
				}
				name := fmt.Sprintf("prior=%t/%s/after-install=%t", prior, acknowledgment, afterInstall)
				t.Run(name, func(t *testing.T) {
					conn, kv := bucket(t, testnats.URL(t))
					now := newClock()
					timers := &pending{}
					into := newSeen()
					var consumer atomic.Uint64
					cache := withApply{seen: into, before: func(natsgo.KeyValueEntry) {
						consumer.Store(goroutinetest.ID())
					}}
					old, next := newFakeWatcher(t), newFakeWatcher(t)
					earlier := newFakeWatcher(t)
					published, release := make(chan struct{}), make(chan struct{})
					var releasing sync.Once
					let := func() { releasing.Do(func() { close(release) }) }
					barriers := &retirementBarriers{JetStream: replacedBeforeAck{
						JetStream: ackedAt{JetStream: kv.Streams(), sequence: 1 << 40},
						published: published, replaced: release, once: &sync.Once{},
					}}
					if acknowledgment == "error" {
						barriers.err = errors.New("the retired read's barrier acknowledgment failed")
					}
					earlierFails := &atomic.Bool{}
					earlierFails.Store(prior)
					streams := failingBarriers{JetStream: barriers, failing: earlierFails}
					steps := []watchStep{old.step()}
					if prior {
						steps = append([]watchStep{earlier.step()}, steps...)
					}
					setupErr := errors.New("the next watch setup was refused")
					steps = append(steps, fails(setupErr), fails(setupErr), fails(setupErr))
					handle := scripted(bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams), steps...)
					retry := kvwatch.Backoff{First: backoff.First, Max: 3 * time.Minute}
					w := kvwatch.New("test cache", handle.handle(), cache, kvwatch.WithNow(now.Now),
						kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()),
						kvwatch.WithRereadBackoff(retry))
					t.Cleanup(w.Stop)
					// Release the held publish before Stop even when an assertion fails.
					t.Cleanup(let)
					w.Start()
					step := 0
					if prior {
						earlier.deliver(t, fakeEntry{key: "earlier"})
						earlier.deliver(t, nil)
						eventually(t, "the earlier failed read's retry", func() bool {
							return len(timers.armed(retry.Wait(step))) == 1
						})
						retirementCallbacksTaken(t, consumer.Load(), 0)
						earlierFails.Store(false)
						now.advance(retry.Wait(step))
						timers.last(t, retry.Wait(step)).fire()
						step++
					}
					// This ordinary record identifies the old consume goroutine before either
					// its scan-end nil or its held acknowledgment can be delivered.
					old.deliver(t, fakeEntry{key: "old"})
					eventually(t, "the old scan's record to apply", func() bool { return into.has("old") })
					oldConsumer := consumer.Load()
					scanIdle := timers.lastIdle(t)
					if acknowledgment != "scan-end nil" {
						old.deliver(t, nil)
						wait(t, published, "the old read's held barrier acknowledgment")
					}
					// A probe finds the bucket recreated while the old acknowledgment or
					// scan-end nil is held. Its backoff retires the old subscription.
					recreate(t, conn, "fresh")
					now.advance(pastTheBound)
					var wantReadErr error
					if prior {
						wantReadErr = w.ReadErr()
						countedOnce(t, wantReadErr, natsgo.ErrConnectionClosed, "write the read barrier")
					}
					generation := kvwatch.Generation(w)
					timers.last(t, probeEvery).fire()
					wait(t, old.stopped, "retirement to stop the old subscription before updates close")
					if kvwatch.Generation(w) != generation {
						t.Fatal("retirement changed the generation instead of preserving the late-record drain")
					}
					if kvwatch.Waiting(w) {
						t.Error("retirement left an active settlement wait")
					}
					// Keep both setup failures within this retired generation. The third
					// refusal below checks that old callbacks did not advance its backoff.
					for range 2 {
						timers.last(t, retry.Wait(step)).fire()
						step++
					}
					pendingReread := timers.last(t, retry.Wait(step))
					retries := func() []*pendingWait {
						timers.mu.Lock()
						defer timers.mu.Unlock()
						var waits []*pendingWait
						for _, wait := range timers.waits {
							if wait.delay != probeEvery {
								waits = append(waits, wait)
							}
						}
						return waits
					}
					wantRetries := len(retries())
					wantIdles := len(timers.idleWaits())
					check := func(when string) {
						t.Helper()
						if got := w.ReadErr(); fmt.Sprint(got) != fmt.Sprint(wantReadErr) ||
							(prior && !errors.Is(got, natsgo.ErrConnectionClosed)) {
							t.Errorf("%s: ReadErr = %v, want unchanged prior since, count and error: %v", when, got, wantReadErr)
						}
						if got := len(retries()); got != wantRetries || pendingReread.stopped.Load() {
							t.Errorf("%s: retries armed = %d, pending retry stopped = %t; want %d and false",
								when, got, pendingReread.stopped.Load(), wantRetries)
						}
						if got := len(timers.idleWaits()); got != wantIdles {
							t.Errorf("%s: idle waits armed = %d, want %d; the retired callback armed settlement", when, got, wantIdles)
						}
					}
					check("while next-watch setup keeps failing")
					// A stopped timer can still signal after retirement. Wait until that
					// exact consumer has taken it before checking the pending recovery.
					scanIdle.fire()
					retirementCallbacksTaken(t, oldConsumer, 0)
					check("after the stale idle signal")
					if acknowledgment == "scan-end nil" {
						writes := barriers.writes.Load()
						old.deliver(t, nil)
						// The valid late ordinary record is the witness: the same consume
						// loop must have processed the preceding nil before applying it.
						putKeys(t, kv, "after-retired-nil")
						old.deliver(t, jetStreamEntry(t, kv, "after-retired-nil"))
						eventually(t, "the ordinary record after the retired scan-end nil to apply", func() bool {
							return into.has("after-retired-nil")
						})
						retirementCallbacksTaken(t, oldConsumer, 0)
						if got, waiting := barriers.writes.Load(), kvwatch.Waiting(w); got != writes || waiting {
							t.Errorf("after retired scan-end nil: barrier writes = %d, active settlement = %t; want %d and false",
								got, waiting, writes)
						}
						check("after the retired scan-end nil")
					} else {
						if afterInstall {
							// This new generation stays scanning; no new settlement or failed
							// run can hide what an old callback would change.
							if err := kvwatch.WatchOn(w, scripted(handle.handle(), next.step()).handle()); err != nil {
								t.Fatalf("install the next generation: %v", err)
							}
							if kvwatch.Generation(w) == generation {
								t.Fatal("the replacement did not install a new generation")
							}
							wantRetries = len(retries())
							wantIdles = len(timers.idleWaits())
						}
						let()
						retirementCallbacksTaken(t, oldConsumer, barriers.writer.Load())
						if kvwatch.Waiting(w) {
							t.Error("the late acknowledgment left an active settlement wait")
						}
						if afterInstall {
							if got := w.ReadErr(); fmt.Sprint(got) != fmt.Sprint(wantReadErr) ||
								len(retries()) != wantRetries || len(timers.idleWaits()) != wantIdles {
								t.Errorf("the old acknowledgment changed the new generation: ReadErr %v, retries %d, idles %d; want %v, %d, %d",
									got, len(retries()), len(timers.idleWaits()), wantReadErr, wantRetries, wantIdles)
							}
						} else {
							check("after the late acknowledgment")
							putKeys(t, kv, "after-retired-ack")
							old.deliver(t, jetStreamEntry(t, kv, "after-retired-ack"))
							eventually(t, "the retired subscription's ordinary late record to apply", func() bool {
								return into.has("after-retired-ack")
							})
							retirementCallbacksTaken(t, oldConsumer, barriers.writer.Load())
							check("after the late ordinary record")
						}
					}
					if afterInstall {
						now.advance(kvwatch.BackoffScanIdleTimeout)
						timers.lastIdle(t).fire()
						eventually(t, "the new generation's timed-out scan to arm recovery", func() bool {
							return len(retries()) > wantRetries
						})
					} else {
						pendingReread.fire()
					}
					step++
					waits := retries()
					if got := waits[len(waits)-1]; len(waits) != wantRetries+1 || got.delay != retry.Wait(step) {
						t.Errorf("the next recovery armed %d retries, last delay %v; want %d and %v, with no old callback backoff increment",
							len(waits), got.delay, wantRetries+1, retry.Wait(step))
					}
					old.end()
					eventually(t, "the retired consumer to end after updates close", func() bool {
						return !goroutinetest.Live(oldConsumer)
					})
					if err := w.Err(); err != nil || w.Following() || len(into.completions()) != 0 {
						t.Errorf("the retired read changed completion or terminal state: Err %v, Following %t, completions %d",
							err, w.Following(), len(into.completions()))
					}
				})
			}
		}
	}
}

// unmarkedHook is a seen that calls its hook before answering each Unmarked call. The watcher asks it
// under applyMu, after the last check that the read may complete and before the leader's reads.
type unmarkedHook struct {
	*seen
	at func()
}

func (c unmarkedHook) Unmarked(stored []string) []string {
	c.at()
	return c.seen.Unmarked(stored)
}

// A read whose connection drops after its key list, while its leader reads are under way, keeps
// its generation and its subscription, unlike a retired one. It applies the valid record the
// leader answers through the copy's fence, but it completes nothing and the copy does not follow.
func TestADisconnectedReadAppliesItsLeaderAnswersButCompletesNothing(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "held-by-the-leader")
	// The scan delivers no record of the key, so only the leader's read can apply it.
	updates := make(chan jetstream.KeyValueEntry, 3)
	updates <- nil
	handle := scripted(kv, func(context.Context, jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		return &scriptedWatcher{updates: updates}, nil
	})
	into := newSeen()
	var w *kvwatch.Watcher
	var disconnect sync.Once
	cache := unmarkedHook{seen: into, at: func() { disconnect.Do(w.Disconnected) }}
	timers := &pending{}
	w = kvwatch.New("test cache", handle.handle(), cache, kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleTimeout(7*time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to wait past its barrier", func() bool { return len(timers.armed(7*time.Hour)) == 2 })
	state, err := kv.ReadStreamState(testContext(t))
	if err != nil {
		t.Fatalf("read the bucket's stream for its barrier: %v", err)
	}
	updates <- scriptedRecord{key: bus.BarrierKey, revision: state.LastSeq, op: jetstream.KeyValueDelete}
	// consume takes this record only once it has handled the barrier's delivery, leader reads and
	// read's end included.
	updates <- scriptedRecord{key: "after-the-read", revision: state.LastSeq + 1, op: jetstream.KeyValuePut}
	eventually(t, "the record after the barrier to apply", func() bool { return into.has("after-the-read") })
	if !into.has("held-by-the-leader") {
		t.Fatalf("the disconnected read left the copy holding %v, want the leader's valid answer held-by-the-leader applied", into.keyList())
	}
	if done := len(into.completions()); done != 0 || w.Following() || w.Err() != nil {
		t.Fatalf("the disconnected read: %d completions, Following %t, Err %v; want none, not following, no error",
			done, w.Following(), w.Err())
	}
}
