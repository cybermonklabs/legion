package session

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

// The samples of the native lifecycle counts a row reads (NewLifecycleCounts).
var (
	startsSample    = SessionStartsMetric
	cleanStopSample = SessionEndsMetric + `{how="` + EndCleanStop + `"}`
	reapedSample    = SessionEndsMetric + `{how="` + EndReaped + `"}`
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
// arrival, waits for the row's release, then reaches the bucket and reports the bucket's answer. A
// row cancels the caller's context while the call waits, so the call's caller stops waiting
// (bus.BoundedOn) before the native call lands.
type nativeHold struct {
	natsgo.KeyValue

	key         string
	delete      bool
	armed       atomic.Bool
	arrived     chan struct{}
	release     chan struct{}
	answered    chan error
	releaseOnce sync.Once
	observing   atomic.Bool
	completed   chan error
	overflow    atomic.Bool
}

func newNativeHold(key string, delete bool) *nativeHold {
	return &nativeHold{key: key, delete: delete, arrived: make(chan struct{}), release: make(chan struct{}), answered: make(chan error, 1), completed: make(chan error, 8)}
}

func (kv *nativeHold) unblock() { kv.releaseOnce.Do(func() { close(kv.release) }) }

func (kv *nativeHold) nativeCompleted(err error) {
	if !kv.observing.Load() {
		return
	}
	select {
	case kv.completed <- err:
	default:
		kv.overflow.Store(true)
	}
}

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
// hold's own state. The held call stands for one already on the wire when its caller stops waiting,
// so it is sent under a context its caller's end does not end (context.WithoutCancel), as the
// legacy call, which takes no context, went on; its answer is reported as the legacy handle names
// it (bustest.LegacyNamed), so bus.IsCASConflict reads a lost reap.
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
	revision, err := bustest.LegacyNamed(j.KeyValue.Update(context.WithoutCancel(ctx), key, value, last))
	j.kv.answered <- err
	return revision, err
}

func (j *nativeHoldJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if !j.kv.take(key, true) {
		return j.KeyValue.Delete(ctx, key, opts...)
	}
	close(j.kv.arrived)
	<-j.kv.release
	_, err := bustest.LegacyNamed(0, j.KeyValue.Delete(context.WithoutCancel(ctx), key, opts...))
	j.kv.answered <- err
	return err
}

// lateNative runs call, whose native call kv holds, on a context the row cancels once that call
// has arrived at the hold: the caller's answer is its context's end, and only then does the row
// release the native call and wait for the bucket's answer, which must be success.
func lateNative(t *testing.T, kv *nativeHold, what string, call func(ctx context.Context) error) {
	t.Helper()
	defer kv.unblock()
	kv.armed.Store(true)
	kv.observing.Store(true)
	defer kv.observing.Store(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- call(ctx) }()
	awaitNativeArrival(t, what, kv.arrived)
	cancel()
	if err := testwait.Receive(t, what+": the caller to stop waiting", returned); !errors.Is(err, context.Canceled) {
		t.Fatalf("%s: the caller answered %v while its native call was held, want its context's end (context.Canceled)", what, err)
	}
	kv.unblock()
	if err := testwait.Receive(t, what+": the bucket's answer to the held native call", kv.answered); err != nil {
		t.Fatalf("%s: the held native call answered %v, want success", what, err)
	}
	if err, ok := testwait.Within(kv.completed, lifecycleCountBound); !ok || err != nil || kv.overflow.Load() {
		t.Fatalf("%s: native closure completion = %v (reported %t, overflow %t), want a reported native success", what, err, ok, kv.overflow.Load())
	}
}

// Each session start and each end is counted once, by the process whose native call took effect,
// in the closure of the bounded call, whatever its caller then answers: a start is a registration
// write whose winning attempt read no registration (an absent key, a delete marker, or a value that
// is no registration), never a renewal; an end is a stop's or a reap's delete of a present
// registration, by how it ended, and never a delete of nothing, of a value that is no registration,
// a refused delete, a delete candidate or a local expiry.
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
	})

	t.Run("a native call whose caller stopped waiting counts once it lands", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{"unused-create", "marker-create", "unconditional-delete", "conditional-delete", "reap"} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				const key = "ses_late_native"
				deleting := operation == "unconditional-delete" || operation == "conditional-delete" || operation == "reap"
				hold := newNativeHold(key, deleting)
				now := &clock{}
				met := metrics.New()
				legacy := met.NewCounter("envoy_sessions_reaped_total", "existing reaper count")
				reg := lifecycleRegistry(t, setupNATS(t), met,
					WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute),
					WithSessionBucketWrap(hold.wrap), withSessionNativeSettled(hold.nativeCompleted))
				ctx := testwait.Context(t)
				if operation != "unused-create" {
					if err := reg.Put(key, lifecycleEntry("")); err != nil {
						t.Fatal(err)
					}
				}
				if operation == "marker-create" {
					if err := reg.Delete(ctx, key); err != nil {
						t.Fatal(err)
					}
				}
				beforeStarts := lifecycleSample(t, met, startsSample)
				beforeStops := lifecycleSample(t, met, cleanStopSample)
				if operation == "reap" {
					now.advance(3 * time.Minute)
					candidates := reg.goneCandidates(now.Now())
					if len(candidates) != 1 || candidates[0].revision == 0 {
						t.Fatalf("the pass judged %+v, want one present registration", candidates)
					}
				}
				lateNative(t, hold, operation, func(ctx context.Context) error {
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
						return ctx.Err()
					default:
						_, _, err := reg.PutWithin(ctx, key, lifecycleEntry(""))
						return err
					}
				})
				switch operation {
				case "reap":
					requireLateLifecycle(t, met, reapedSample, 0, operation)
					requireLifecycle(t, met, "envoy_sessions_reaped_total", 0, "the caller-abandoned pass preserves the existing Reaped counter")
				case "unconditional-delete", "conditional-delete":
					requireLateLifecycle(t, met, cleanStopSample, beforeStops, operation)
				default:
					requireLateLifecycle(t, met, startsSample, beforeStarts, operation)
				}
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

func requireLateLifecycle(t *testing.T, met *metrics.Registry, series string, before int64, operation string) {
	t.Helper()
	if delta := lifecycleSample(t, met, series) - before; delta != 1 {
		t.Fatalf("%s after its caller stopped waiting: %s delta = %d, want 1 after independently reported native completion", operation, series, delta)
	}
}
