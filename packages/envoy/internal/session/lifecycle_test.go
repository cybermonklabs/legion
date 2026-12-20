package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The samples of the native lifecycle counts and of the unanswered writes a row reads
// (NewLifecycleCounts), and all of them, which requireLifecycleChange holds whole.
var (
	startsSample              = SessionStartsMetric
	cleanStopSample           = SessionEndsMetric + `{how="` + EndCleanStop + `"}`
	reapedSample              = SessionEndsMetric + `{how="` + EndReaped + `"}`
	unansweredStartSample     = SessionUnansweredWritesMetric + `{kind="` + UnansweredStart + `"}`
	unansweredCleanStopSample = SessionUnansweredWritesMetric + `{kind="` + EndCleanStop + `"}`
	unansweredReapedSample    = SessionUnansweredWritesMetric + `{kind="` + EndReaped + `"}`
	lifecycleSeries           = []string{startsSample, cleanStopSample, reapedSample, unansweredStartSample, unansweredCleanStopSample, unansweredReapedSample}
)

// lifecycleCountBound bounds a wait for a count the native call's own closure makes once that call
// answered: the count follows the answer on the same goroutine, with nothing between them, so a
// count still missing at this bound is a count the code did not make.
const lifecycleCountBound = 10 * time.Second

// lifecycleSample is the value of the sample series on met's own scrape, 0 where met serves no
// such line.
func lifecycleSample(t *testing.T, met *metrics.Registry, series string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		value, found := strings.CutPrefix(strings.TrimSpace(line), series+" ")
		if !found {
			continue
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read the sample %q: %v", line, err)
		}
		return parsed
	}
	return 0
}

// requireLifecycle fails the row unless met serves series at want.
func requireLifecycle(t *testing.T, met *metrics.Registry, series string, want int64, what string) {
	t.Helper()
	if got := lifecycleSample(t, met, series); got != want {
		t.Fatalf("%s: %s = %d, want %d", what, series, got, want)
	}
}

// lifecycleSamples is met's value of each of lifecycleSeries.
func lifecycleSamples(t *testing.T, met *metrics.Registry) map[string]int64 {
	t.Helper()
	samples := make(map[string]int64, len(lifecycleSeries))
	for _, series := range lifecycleSeries {
		samples[series] = lifecycleSample(t, met, series)
	}
	return samples
}

// requireLifecycleChange fails the row unless each of lifecycleSeries changed from before by want's
// change for it, and by nothing where want names none.
func requireLifecycleChange(t *testing.T, met *metrics.Registry, before, want map[string]int64, what string) {
	t.Helper()
	after := lifecycleSamples(t, met)
	for _, series := range lifecycleSeries {
		if delta := after[series] - before[series]; delta != want[series] {
			t.Fatalf("%s: %s changed by %d, want %d", what, series, delta, want[series])
		}
	}
}

// nativeSettles takes, while a row observes them, the answers the registry's native write and
// delete closures report once they have counted (withSessionNativeSettled), so the row reads the
// counts only once the closure of the call it made has counted.
type nativeSettles struct {
	observing atomic.Bool
	completed chan error
	overflow  atomic.Bool
}

func newNativeSettles() *nativeSettles {
	return &nativeSettles{completed: make(chan error, 8)}
}

func (s *nativeSettles) settled(err error) {
	if !s.observing.Load() {
		return
	}
	select {
	case s.completed <- err:
	default:
		s.overflow.Store(true)
	}
}

// await is the answer the closure of the one native call the row observed reported.
func (s *nativeSettles) await(t *testing.T, what string) error {
	t.Helper()
	err, ok := testwait.Within(s.completed, lifecycleCountBound)
	if !ok || s.overflow.Load() {
		t.Fatalf("%s: native closure completion reported %t, overflow %t, want one reported answer", what, ok, s.overflow.Load())
	}
	return err
}

// lifecycleRegistry opens the session registry on client with its native lifecycle counted on met
// (NewLifecycleCounts, WithSessionLifecycle), as the listener opens it, and waits for its cache.
func lifecycleRegistry(t *testing.T, client *bus.Client, met *metrics.Registry, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{
		WithSessionReplicas(1),
		WithSessionTTL(time.Hour),
		WithSessionLifecycle(NewLifecycleCounts(met)),
	}, options...)...)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	return reg
}

// lifecycleEntry is a registration of the machine the rows register on.
func lifecycleEntry(instance string) SessionEntry {
	return SessionEntry{MachineID: "lifecycle-machine", Dir: "/lifecycle", ClientInstanceID: instance}
}

// nativeHold holds the first native call of its kind on key made through it after the row arms it
// (Update for a registration's write, Delete for a stop's or a reap's delete): the call reports its
// arrival, waits for the row's release, then reaches the bucket and reports the bucket's answer, so
// the row sends calls of two listeners only once both have arrived.
type nativeHold struct {
	natsgo.KeyValue

	key         string
	delete      bool
	armed       atomic.Bool
	arrived     chan struct{}
	release     chan struct{}
	answered    chan error
	releaseOnce sync.Once
}

func newNativeHold(key string, delete bool) *nativeHold {
	return &nativeHold{key: key, delete: delete, arrived: make(chan struct{}), release: make(chan struct{}), answered: make(chan error, 1)}
}

func (kv *nativeHold) unblock() { kv.releaseOnce.Do(func() { close(kv.release) }) }

func awaitNativeArrival(t *testing.T, what string, arrived <-chan struct{}) {
	t.Helper()
	if _, ok := testwait.Within(arrived, lifecycleCountBound); !ok {
		t.Fatalf("%s: native call never reached its hold within %s", what, lifecycleCountBound)
	}
}

// wrap is the hold over handle, for WithSessionBucketWrap: over its legacy handle, and as its
// jetstream twin (nativeHoldJS) over the jetstream handle the registry's writes and deletes under
// their caller's context go through (watchHandleFor).
func (kv *nativeHold) wrap(handle bus.KeyValue) bus.KeyValue {
	kv.KeyValue = handle.Legacy()
	return bus.NewKeyValue(kv, watchHandleFor(kv, handle.WatchHandle()), handle.Streams())
}

// take reports whether this call of key is the one the hold holds, disarming it.
func (kv *nativeHold) take(key string, delete bool) bool {
	return key == kv.key && delete == kv.delete && kv.armed.CompareAndSwap(true, false)
}

func (kv *nativeHold) Update(key string, value []byte, last uint64) (uint64, error) {
	if !kv.take(key, false) {
		return kv.KeyValue.Update(key, value, last)
	}
	close(kv.arrived)
	<-kv.release
	revision, err := kv.KeyValue.Update(key, value, last)
	kv.answered <- err
	return revision, err
}

func (kv *nativeHold) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if !kv.take(key, true) {
		return kv.KeyValue.Delete(key, opts...)
	}
	close(kv.arrived)
	<-kv.release
	err := kv.KeyValue.Delete(key, opts...)
	kv.answered <- err
	return err
}

func (kv *nativeHold) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &nativeHoldJS{KeyValue: inner, kv: kv}
}

// nativeHoldJS is nativeHold's jetstream twin, which the registry's native calls reach: a
// registration's write (bus.KeyValue.UpdateWithin) and a stop's or a reap's delete
// (bus.KeyValue.DeleteWithin, and so DeleteAt and DeleteAtRead). It holds the same call over the
// hold's own state, and reports its answer as the legacy handle names it (bustest.LegacyNamed), so
// bus.IsCASConflict reads a lost reap.
type nativeHoldJS struct {
	jetstream.KeyValue
	kv *nativeHold
}

func (j *nativeHoldJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if !j.kv.take(key, false) {
		return j.KeyValue.Update(ctx, key, value, last)
	}
	close(j.kv.arrived)
	<-j.kv.release
	revision, err := bustest.LegacyNamed(j.KeyValue.Update(ctx, key, value, last))
	j.kv.answered <- err
	return revision, err
}

func (j *nativeHoldJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if !j.kv.take(key, true) {
		return j.KeyValue.Delete(ctx, key, opts...)
	}
	close(j.kv.arrived)
	<-j.kv.release
	_, err := bustest.LegacyNamed(0, j.KeyValue.Delete(ctx, key, opts...))
	j.kv.answered <- err
	return err
}

// heldAnswerClient is a bus client whose connection passes a reply hold relay to the test's NATS
// server, which holds nothing until the row arms it (testnats.ReplyHoldRelay.HoldSubject).
func heldAnswerClient(t *testing.T) (*bus.Client, *testnats.ReplyHoldRelay) {
	t.Helper()
	relay := testnats.StartReplyHoldRelay(t, testnats.URL(t), "")
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus through the reply hold relay: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	return client, relay
}

// heldNativeBound is the deadline of the caller of a held native write: long enough for the call
// to reach its write, after which only the held answer keeps it waiting.
const heldNativeBound = 5 * time.Second

// heldNative runs call, which writes or deletes key's entry in the session bucket through the
// registry on relay's client, on a context with a deadline of its own, while relay holds the
// server's answer to each write of key: the server has the write. The native call's wait ends at
// its own bound, its send ending before its caller's deadline (bus.KeyValue.UpdateWithin,
// DeleteWithin), or, where cancelled is set, at the cancel of its caller's context, which the row
// makes once the answer is held. The row waits for the caller to answer that end and for the native
// call's closure to report it, then releases the answer.
func heldNative(t *testing.T, relay *testnats.ReplyHoldRelay, settles *nativeSettles, what, key string, cancelled bool, call func(ctx context.Context) error) {
	t.Helper()
	settles.observing.Store(true)
	defer settles.observing.Store(false)
	relay.HoldSubject("$KV." + bus.SessionBucket + "." + key)
	ctx, cancel := context.WithTimeout(context.Background(), heldNativeBound)
	defer cancel()
	ended := context.DeadlineExceeded
	returned := make(chan error, 1)
	go func() { returned <- call(ctx) }()
	testwait.Eventually(t, what+": the server's answer to the native write held", relay.Held)
	if cancelled {
		ended = context.Canceled
		cancel()
	}
	if err := testwait.Receive(t, what+": the caller to stop waiting", returned); !errors.Is(err, ended) {
		t.Fatalf("%s: the caller answered %v while the answer to its native write was held, want its context's end (%v)", what, err, ended)
	}
	if err := settles.await(t, what); !errors.Is(err, ended) {
		t.Fatalf("%s: the native closure reported %v, want its context's end (%v)", what, err, ended)
	}
	relay.HoldSubject("")
	if err := relay.Release(); err != nil {
		t.Fatalf("%s: release the held answer: %v", what, err)
	}
}

// Each session start and each end is counted once, by the process whose native call took effect,
// in the closure of the bounded call when the native call ends, whatever its caller then answers: a
// start is a registration write whose winning attempt read no registration (an absent key, a delete
// marker, or a value that is no registration), never a renewal; an end is a stop's or a reap's
// delete of a present registration, by how it ended, and never a delete of nothing, of a value that
// is no registration, a refused delete, a delete candidate or a local expiry. Each counts when the
// bucket answered it as landed, and a write that would have counted one whose native call answered
// a context's end or the loss of its connection after the send counts once as an unanswered write
// of its kind instead.
func TestSessionStartsAndEndsAreCountedOnceEach(t *testing.T) {
	t.Parallel()

	t.Run("a first registration counts one start and its renewals none", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		reg := lifecycleRegistry(t, setupNATS(t), met)
		const sessionID = "ses_first_then_renewed"
		for range 3 {
			if err := reg.Put(sessionID, lifecycleEntry("")); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
		}
		requireLifecycle(t, met, startsSample, 1, "a registration and two renewals")
		requireLifecycle(t, met, cleanStopSample, 0, "a registration and two renewals")
		requireLifecycle(t, met, unansweredStartSample, 0, "answered registrations")
	})

	t.Run("a clean stop then a registration of the same session counts one end and two starts", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		reg := lifecycleRegistry(t, setupNATS(t), met)
		const sessionID = "ses_stopped_then_back"
		if err := reg.Put(sessionID, lifecycleEntry("")); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		if err := reg.Delete(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("stop %s: %v", sessionID, err)
		}
		// The registration that follows writes over the stop's delete marker, which a read reports
		// at a nonzero revision.
		if err := reg.Put(sessionID, lifecycleEntry("")); err != nil {
			t.Fatalf("register %s again over its stop's marker: %v", sessionID, err)
		}
		requireLifecycle(t, met, startsSample, 2, "a registration, its clean stop and a registration over the stop's marker")
		requireLifecycle(t, met, cleanStopSample, 1, "a registration, its clean stop and a registration over the stop's marker")
	})

	t.Run("each stop form counts one clean stop and a repeated or refused stop none", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		reg := lifecycleRegistry(t, setupNATS(t), met)
		ctx := testwait.Context(t)
		const plain, conditional, kept = "ses_plain_stop", "ses_conditional_stop", "ses_kept_stop"
		for _, id := range []string{plain, conditional} {
			if err := reg.Put(id, lifecycleEntry("")); err != nil {
				t.Fatalf("register %s: %v", id, err)
			}
		}
		if err := reg.Put(kept, lifecycleEntry("instance-a")); err != nil {
			t.Fatalf("register %s: %v", kept, err)
		}
		// The unconditional stop (Delete), then its repeat over the absent key.
		for range 2 {
			if err := reg.Delete(ctx, plain); err != nil {
				t.Fatalf("stop %s: %v", plain, err)
			}
		}
		requireLifecycle(t, met, cleanStopSample, 1, "an unconditional stop and its repeat")
		// The conditional stop (DeleteIf), then its repeat over the absent key, both answered
		// EntryDeleted.
		stored, err := reg.Get(conditional)
		if err != nil {
			t.Fatalf("read %s: %v", conditional, err)
		}
		for range 2 {
			outcome, err := reg.DeleteIf(ctx, conditional, DeleteConditions{NotRegisteredAfter: stored.UpdatedAt})
			if err != nil || outcome != EntryDeleted {
				t.Fatalf("stop %s conditionally: %s, %v; want %s", conditional, outcome, err, EntryDeleted)
			}
		}
		requireLifecycle(t, met, cleanStopSample, 2, "a conditional stop and its repeat beside the unconditional one")
		// A conditional stop the stored registration refuses keeps it and ends nothing.
		outcome, err := reg.DeleteIf(ctx, kept, DeleteConditions{ClientInstanceID: "instance-b"})
		if err != nil || outcome != EntryKeptForAnotherInstance {
			t.Fatalf("stop %s for another instance: %s, %v; want %s", kept, outcome, err, EntryKeptForAnotherInstance)
		}
		requireLifecycle(t, met, cleanStopSample, 2, "a conditional stop the stored registration refused")
		requireLifecycle(t, met, startsSample, 3, "three registrations")
		requireLifecycle(t, met, unansweredCleanStopSample, 0, "answered stops")
	})

	t.Run("a value that is no registration counts a start when written over and no end when stopped", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		client := setupNATS(t)
		reg := lifecycleRegistry(t, client, met)
		raw := reg.watcher.KV().Legacy()
		ctx := testwait.Context(t)
		const written, plain, conditional = "ses_over_a_malformed_value", "ses_malformed_plain", "ses_malformed_conditional"
		for _, id := range []string{written, plain, conditional} {
			if _, err := raw.Put(id, []byte(`{"machine_id":`)); err != nil {
				t.Fatalf("store a value that is no registration under %s: %v", id, err)
			}
		}
		// A registration over a value no reader reads as a registration starts the session.
		if err := reg.Put(written, lifecycleEntry("")); err != nil {
			t.Fatalf("register %s over a malformed value: %v", written, err)
		}
		requireLifecycle(t, met, startsSample, 1, "a registration over a malformed value")
		if err := reg.Delete(ctx, plain); err != nil {
			t.Fatalf("stop %s: %v", plain, err)
		}
		if outcome, err := reg.DeleteIf(ctx, conditional, DeleteConditions{NotRegisteredAfter: 1}); err != nil || outcome != EntryDeleted {
			t.Fatalf("stop %s conditionally: %s, %v; want %s", conditional, outcome, err, EntryDeleted)
		}
		for _, id := range []string{plain, conditional} {
			if _, err := raw.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("read %s after its stop: %v, want it deleted", id, err)
			}
		}
		requireLifecycle(t, met, cleanStopSample, 0, "stops that deleted values that were no registration")
	})

	t.Run("two listeners judging one session at one revision reap it once", func(t *testing.T) {
		t.Parallel()
		now := &clock{}
		windows := []SessionRegistryOption{WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2 * time.Minute)}
		metA, metB := metrics.New(), metrics.New()
		const sessionID = "ses_reaped_by_two"
		holdA, holdB := newNativeHold(sessionID, true), newNativeHold(sessionID, true)
		defer holdA.unblock()
		defer holdB.unblock()
		a := lifecycleRegistry(t, setupNATS(t), metA, append(windows, WithSessionBucketWrap(holdA.wrap))...)
		b := lifecycleRegistry(t, setupNATS(t), metB, append(windows, WithSessionBucketWrap(holdB.wrap))...)
		if err := a.Put(sessionID, lifecycleEntry("")); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		testwait.Until(t, "listener B's copy to hold "+sessionID, func() (string, bool) {
			_, err := b.Get(sessionID)
			return "not yet", err == nil
		})
		now.advance(3 * time.Minute)
		// Each listener judges the session gone at the same revision before either deletes it.
		judgedA, judgedB := a.goneCandidates(now.Now()), b.goneCandidates(now.Now())
		if len(judgedA) != 1 || len(judgedB) != 1 || judgedA[0].revision == 0 || judgedA[0].revision != judgedB[0].revision {
			t.Fatalf("the listeners judged %+v and %+v, want one candidate each at one revision", judgedA, judgedB)
		}
		ctx := testwait.Context(t)
		legacyA := metA.NewCounter("envoy_sessions_reaped_total", "existing reaper count")
		legacyB := metB.NewCounter("envoy_sessions_reaped_total", "existing reaper count")
		answerA, answerB := make(chan int, 1), make(chan int, 1)
		holdA.armed.Store(true)
		holdB.armed.Store(true)
		go func() { answerA <- a.ReapSessions(ctx, SessionReaper{Reaped: legacyA}) }()
		go func() { answerB <- b.ReapSessions(ctx, SessionReaper{Reaped: legacyB}) }()
		awaitNativeArrival(t, "listener A's conditioned reap", holdA.arrived)
		awaitNativeArrival(t, "listener B's conditioned reap", holdB.arrived)
		holdA.unblock()
		holdB.unblock()
		gotA := testwait.Receive(t, "listener A's conditioned reap to return", answerA)
		gotB := testwait.Receive(t, "listener B's conditioned reap to return", answerB)
		if gotA+gotB != 1 {
			t.Fatalf("the two reaper passes removed %d and %d records, want one successful removal in all", gotA, gotB)
		}
		rawA := testwait.Receive(t, "listener A's native delete result", holdA.answered)
		rawB := testwait.Receive(t, "listener B's native delete result", holdB.answered)
		if !((rawA == nil && bus.IsCASConflict(rawB)) || (rawB == nil && bus.IsCASConflict(rawA))) {
			t.Fatalf("native reaps = %v and %v, want one success and one CAS refusal", rawA, rawB)
		}
		if got := counterValue(t, metA, "envoy_sessions_reaped_total") + counterValue(t, metB, "envoy_sessions_reaped_total"); got != 1 {
			t.Fatalf("existing Reaped counter totals %d, want 1", got)
		}
		if got := lifecycleSample(t, metA, reapedSample) + lifecycleSample(t, metB, reapedSample); got != 1 {
			t.Fatalf("the two listeners counted %d reaped ends in all, want 1: one record was deleted once", got)
		}
		if got := lifecycleSample(t, metA, unansweredReapedSample) + lifecycleSample(t, metB, unansweredReapedSample); got != 0 {
			t.Fatalf("the two listeners counted %d unanswered reaps, want 0: one reap landed and the other was refused", got)
		}
	})

	t.Run("a native call whose caller stopped waiting counts once as unanswered", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{"unused-create", "unused-create-cancelled", "marker-create", "unconditional-delete", "conditional-delete", "reap"} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				const key = "ses_late_native"
				client, relay := heldAnswerClient(t)
				settles := newNativeSettles()
				now := &clock{}
				met := metrics.New()
				legacy := met.NewCounter("envoy_sessions_reaped_total", "existing reaper count")
				reg := lifecycleRegistry(t, client, met,
					WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute),
					withSessionNativeSettled(settles.settled))
				ctx := testwait.Context(t)
				if operation != "unused-create" && operation != "unused-create-cancelled" {
					if err := reg.Put(key, lifecycleEntry("")); err != nil {
						t.Fatal(err)
					}
				}
				if operation == "marker-create" {
					if err := reg.Delete(ctx, key); err != nil {
						t.Fatal(err)
					}
				}
				unanswered, created := unansweredStartSample, true
				switch operation {
				case "unconditional-delete", "conditional-delete":
					unanswered, created = unansweredCleanStopSample, false
				case "reap":
					unanswered, created = unansweredReapedSample, false
					now.advance(3 * time.Minute)
					candidates := reg.goneCandidates(now.Now())
					if len(candidates) != 1 || candidates[0].revision == 0 {
						t.Fatalf("the pass judged %+v, want one present registration", candidates)
					}
				}
				before := lifecycleSamples(t, met)
				heldNative(t, relay, settles, operation, key, operation == "unused-create-cancelled", func(ctx context.Context) error {
					switch operation {
					case "unconditional-delete":
						return reg.Delete(ctx, key)
					case "conditional-delete":
						_, err := reg.DeleteIf(ctx, key, DeleteConditions{NotRegisteredAfter: now.Now().Add(time.Minute).UnixMilli()})
						return err
					case "reap":
						if reaped := reg.ReapSessions(ctx, SessionReaper{Reaped: legacy}); reaped != 0 {
							t.Errorf("the abandoned reaper pass reported %d removals, want 0", reaped)
						}
						// A pass answers no error, and its delete's send ends before its deadline:
						// the pass's end is its context's.
						<-ctx.Done()
						return ctx.Err()
					default:
						_, _, err := reg.PutWithin(ctx, key, lifecycleEntry(""))
						return err
					}
				})
				stored, err := reg.watcher.KV().Legacy().Get(key)
				switch {
				case created && err != nil:
					t.Fatalf("read %s after its held write: %v, want the write landed", key, err)
				case created:
					if _, err := DecodeEntry(key, stored.Value()); err != nil {
						t.Fatalf("read %s after its held write: %v, want a registration", key, err)
					}
				case !errors.Is(err, natsgo.ErrKeyNotFound):
					t.Fatalf("read %s after its held delete: %v, want the delete landed", key, err)
				}
				requireLifecycleChange(t, met, before, map[string]int64{unanswered: 1}, operation+" after its caller stopped waiting")
				if operation == "reap" {
					requireLifecycle(t, met, "envoy_sessions_reaped_total", 0, "the caller-abandoned pass preserves the existing Reaped counter")
				}
			})
		}
	})

	t.Run("a native call whose answer the drop of its connection lost counts once as unanswered", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{"create", "unconditional-delete", "reap"} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				const key = "ses_lost_native"
				r := newSessionLossRig(t)
				settles := newNativeSettles()
				now := &clock{}
				met := metrics.New()
				legacy := met.NewCounter("envoy_sessions_reaped_total", "existing reaper count")
				reg := lifecycleRegistry(t, r.client, met,
					WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute),
					withSessionNativeSettled(settles.settled))
				unanswered := unansweredStartSample
				if operation != "create" {
					if err := reg.Put(key, lifecycleEntry("")); err != nil {
						t.Fatal(err)
					}
					unanswered = unansweredCleanStopSample
				}
				if operation == "reap" {
					unanswered = unansweredReapedSample
					now.advance(3 * time.Minute)
				}
				before := lifecycleSamples(t, met)
				settles.observing.Store(true)
				err := r.lose(t, "$KV."+bus.SessionBucket+"."+key, func() error {
					switch operation {
					case "unconditional-delete":
						return reg.Delete(r.ctx, key)
					case "reap":
						if reaped := reg.ReapSessions(r.ctx, SessionReaper{Reaped: legacy}); reaped != 0 {
							t.Errorf("the reaper pass whose delete the drop lost reported %d removals, want 0", reaped)
						}
						return nil
					default:
						_, _, err := reg.PutWithin(r.ctx, key, lifecycleEntry(""))
						return err
					}
				})
				if operation != "reap" && !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Fatalf("%s answered %v, want the loss of its connection", operation, err)
				}
				if err := settles.await(t, operation); !errors.Is(err, bus.ErrRequestLostWithConnection) || bus.RequestUnsent(err) {
					t.Fatalf("%s: the native closure reported %v, want the loss of its connection after the send", operation, err)
				}
				requireLifecycleChange(t, met, before, map[string]int64{unanswered: 1}, operation+" whose answer the drop lost")
			})
		}
	})

	t.Run("a record its maximum age drops with no reap counts no end on either of two listeners", func(t *testing.T) {
		t.Parallel()
		metA, metB := metrics.New(), metrics.New()
		// The bucket keeps a record one second, and each copy expires its row at that age on its own
		// timer (expireDue); no reaper pass runs.
		a := lifecycleRegistry(t, setupNATS(t), metA, WithSessionTTL(time.Second))
		b := lifecycleRegistry(t, setupNATS(t), metB, WithSessionTTL(time.Second))
		const sessionID = "ses_dropped_at_its_age"
		if err := a.Put(sessionID, lifecycleEntry("")); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		testwait.Until(t, "listener B's copy to hold "+sessionID, func() (string, bool) {
			_, err := b.Get(sessionID)
			return "not yet", err == nil
		})
		raw := a.watcher.KV().Legacy()
		testwait.Until(t, "the bucket to drop "+sessionID+" at its maximum age and both copies to expire its row", func() (string, bool) {
			_, err := raw.Get(sessionID)
			dropped := errors.Is(err, natsgo.ErrKeyNotFound)
			return "bucket dropped " + strconv.FormatBool(dropped) + ", rows " + strconv.Itoa(a.CacheSize()) + " and " + strconv.Itoa(b.CacheSize()),
				dropped && a.CacheSize() == 0 && b.CacheSize() == 0
		})
		if got := lifecycleSample(t, metA, cleanStopSample) + lifecycleSample(t, metA, reapedSample) + lifecycleSample(t, metB, cleanStopSample) + lifecycleSample(t, metB, reapedSample) + lifecycleSample(t, metA, SessionEndsMetric+`{how="other"}`) + lifecycleSample(t, metB, SessionEndsMetric+`{how="other"}`); got != 0 {
			t.Fatalf("the two listeners counted %d ends of a record its maximum age dropped, want 0", got)
		}
		requireLifecycle(t, metA, startsSample, 1, "the registration through listener A")
		requireLifecycle(t, metB, startsSample, 0, "listener B, which wrote nothing")
	})
}

// unsentLoss is a loss the bus proves unsent (bus.RequestUnsent): a bucket call made under a lock
// (bus.WithLockHeld) while its client's connection is cut, which sends nothing and answers the loss
// at once.
func unsentLoss(t *testing.T) error {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	kv := lifecycleRegistry(t, client, metrics.New()).watcher.KV()
	hold.Cut()
	testwait.Until(t, "the client to lose its connection", func() (string, bool) {
		return client.Connection().Status().String(), !client.Connection().IsConnected()
	})
	_, answered, err := bus.BoundedOn(bus.WithLockHeld(testwait.Context(t)), kv, func() (struct{}, error) { return struct{}{}, nil })
	if answered || !bus.RequestUnsent(err) {
		t.Fatalf("a bucket call under a lock on a cut connection answered %v (answered %t), want the loss, unsent", err, answered)
	}
	return err
}

// A native write's answer leaves unknown whether the write landed (unanswered) unless the bus proves
// the write unsent or the answer proves it did not land: an API error of either nats.go package, a
// compare-and-swap conflict, no stream answering, a denial or a refusal before the send. A
// context's end is unanswered, also where it comes with a reconnect wait that sent nothing.
func TestANativeWriteIsUnansweredUnlessItsAnswerShowsItDidNotLand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, false},
		{"a loss the bus proves unsent", unsentLoss(t), false},
		{"its caller's cancel", fmt.Errorf("write: %w", context.Canceled), true},
		{"a deadline", fmt.Errorf("write: %w", context.DeadlineExceeded), true},
		{"a reconnect wait its deadline ended", fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded), true},
		{"a legacy API error", fmt.Errorf("write: %w", &natsgo.APIError{Code: 404, ErrorCode: natsgo.JSErrCodeStreamNotFound, Description: "stream not found"}), false},
		{"a jetstream API error", fmt.Errorf("write: %w", &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamMessageExceedsMaximum, Description: "message size exceeds maximum allowed"}), false},
		{"a jetstream sentinel carrying an API error", fmt.Errorf("write: %w", jetstream.ErrStreamNotFound), false},
		{"a compare-and-swap conflict", fmt.Errorf("write: %w", natsgo.ErrKeyRevisionMismatch), false},
		{"no responders", natsgo.ErrNoResponders, false},
		{"no stream response", jetstream.ErrNoStreamResponse, false},
		{"a denied publish", fmt.Errorf("bus: %w", bus.ErrPublishDenied), false},
		{"a refusal before the send", fmt.Errorf("%w: a key of 300 bytes", bus.ErrTooLarge), false},
		{"a send refused while reconnecting", fmt.Errorf("write: %w", bus.ErrReconnecting), false},
		{"a loss after the send", fmt.Errorf("bus: a JetStream call: %w", bus.ErrRequestLostWithConnection), true},
		{"a close at shutdown", natsgo.ErrConnectionClosed, true},
		{"a wait that ran out", natsgo.ErrTimeout, true},
	} {
		if got := unanswered(row.err); got != row.want {
			t.Errorf("%s (%v): unanswered %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
