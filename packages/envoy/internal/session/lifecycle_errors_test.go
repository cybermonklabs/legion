package session

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lifecycleFailures struct {
	natsgo.KeyValue
	writes  atomic.Bool
	deletes atomic.Bool
}

func (kv *lifecycleFailures) Update(key string, value []byte, last uint64) (uint64, error) {
	if kv.writes.Load() {
		return 0, natsgo.ErrTimeout
	}
	return kv.KeyValue.Update(key, value, last)
}

func (kv *lifecycleFailures) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if kv.deletes.Load() {
		return natsgo.ErrTimeout
	}
	return kv.KeyValue.Delete(key, opts...)
}

// wrap is the failures over handle, for WithSessionBucketWrap: over its legacy handle, and as its
// jetstream twin (lifecycleFailuresJS) over the jetstream handle the registry's writes and deletes
// under their caller's context go through (watchHandleFor).
func (kv *lifecycleFailures) wrap(handle bus.KeyValue) bus.KeyValue {
	kv.KeyValue = handle.Legacy()
	return bus.NewKeyValue(kv, watchHandleFor(kv, handle.WatchHandle()), handle.Streams())
}

func (kv *lifecycleFailures) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &lifecycleFailuresJS{KeyValue: inner, kv: kv}
}

// lifecycleFailuresJS is lifecycleFailures' jetstream twin, which the registry's native calls
// reach: a registration's write (bus.KeyValue.UpdateWithin) and a stop's or a reap's delete
// (bus.KeyValue.DeleteWithin, and so DeleteAt and DeleteAtRead). It fails the same calls with the
// same error under the wrapper's own switches.
type lifecycleFailuresJS struct {
	jetstream.KeyValue
	kv *lifecycleFailures
}

func (j *lifecycleFailuresJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if j.kv.writes.Load() {
		return 0, natsgo.ErrTimeout
	}
	return j.KeyValue.Update(ctx, key, value, last)
}

func (j *lifecycleFailuresJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if j.kv.deletes.Load() {
		return natsgo.ErrTimeout
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

// Native errors, lost compares and maintenance writes are not registration changes. A native error
// that leaves unknown whether the write landed, such as a wait that ran out (nats.ErrTimeout), counts
// once as an unanswered write of its kind, and a lost compare, which proves the write did not land,
// counts none. Valid server-written values are removed without counting an end, as invalid values
// are.
func TestSessionLifecycleIgnoresNativeRefusalsAndNonregistrations(t *testing.T) {
	t.Parallel()
	t.Run("native errors and refused conditional deletes", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		faults := &lifecycleFailures{}
		now := &clock{}
		reg := lifecycleRegistry(t, setupNATS(t), met, WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute), WithSessionBucketWrap(faults.wrap))
		const key = "ses_native_error"
		faults.writes.Store(true)
		if _, _, err := reg.PutWithin(testwait.Context(t), key, lifecycleEntry("one")); err == nil {
			t.Fatal("the native failed write passed")
		}
		requireLifecycle(t, met, startsSample, 0, "a failed native registration write")
		requireLifecycle(t, met, unansweredStartSample, 1, "a native registration write whose wait ran out")
		faults.writes.Store(false)
		if err := reg.Put(key, lifecycleEntry("one")); err != nil {
			t.Fatal(err)
		}
		ctx := testwait.Context(t)
		faults.deletes.Store(true)
		if err := reg.Delete(ctx, key); err == nil {
			t.Fatal("the failed unconditional delete passed")
		}
		if _, err := reg.DeleteIf(ctx, key, DeleteConditions{ClientInstanceID: "one"}); err == nil {
			t.Fatal("the failed conditional delete passed")
		}
		now.advance(3 * time.Minute)
		candidates := reg.goneCandidates(now.Now())
		if len(candidates) != 1 {
			t.Fatalf("gone candidates = %v, want one", candidates)
		}
		if deleted, err := reg.deleteGone(ctx, candidates[0]); err == nil || deleted {
			t.Fatalf("failed reap = %t, %v", deleted, err)
		}
		requireLifecycle(t, met, cleanStopSample, 0, "native delete errors")
		requireLifecycle(t, met, reapedSample, 0, "a native reap error")
		requireLifecycle(t, met, unansweredCleanStopSample, 2, "two stops whose native delete's wait ran out")
		requireLifecycle(t, met, unansweredReapedSample, 1, "a reap whose native delete's wait ran out")
		faults.deletes.Store(false)
		if outcome, err := reg.DeleteIf(ctx, key, DeleteConditions{ClientInstanceID: "another"}); err != nil || outcome != EntryKeptForAnotherInstance {
			t.Fatalf("refused stop = %s, %v", outcome, err)
		}
		if err := reg.Put(key, lifecycleEntry("one")); err != nil {
			t.Fatal(err)
		}
		if deleted, err := reg.deleteGone(ctx, candidates[0]); err != nil || deleted {
			t.Fatalf("reap losing to a registration = %t, %v", deleted, err)
		}
		requireLifecycle(t, met, reapedSample, 0, "a reap that lost its compare")
		requireLifecycle(t, met, unansweredReapedSample, 1, "a reap that lost its compare")
		requireLifecycle(t, met, cleanStopSample, 0, "a conditional refusal")
		if err := reg.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		requireLifecycle(t, met, startsSample, 1, "only the successful first registration")
		requireLifecycle(t, met, cleanStopSample, 1, "only the successful actual removal")
		requireLifecycle(t, met, unansweredStartSample, 1, "answered writes after the one whose wait ran out")
		requireLifecycle(t, met, unansweredCleanStopSample, 2, "answered stops after the two whose wait ran out")
	})
	t.Run("a losing absent-write attempt does not become a start on its renewal retry", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		reg := lifecycleRegistry(t, setupNATS(t), met)
		const key = "ses_cas_retry"
		raw := reg.watcher.KV().Legacy()
		race := &raceOnFirstUpdate{KeyValue: raw}
		race.before = func() {
			putRaw(t, raw, key, SessionEntry{MachineID: "racing-machine", UpdatedAt: time.Now().UnixMilli()})
		}
		useKV(t, reg, race)
		if err := reg.Put(key, lifecycleEntry("")); err != nil {
			t.Fatal(err)
		}
		if race.updates < 2 {
			t.Fatalf("the registration made %d native writes, want a lost write and a winning retry", race.updates)
		}
		requireLifecycle(t, met, startsSample, 0, "the winning attempt found a registration")
		if err := reg.Put("ses_not_a_retry", lifecycleEntry("")); err != nil {
			t.Fatal(err)
		}
		requireLifecycle(t, met, startsSample, 1, "a separate successful create")
	})
	t.Run("maintenance writeEntryAt callers add no start", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		reg := lifecycleRegistry(t, setupNATS(t), met)
		ctx := testwait.Context(t)
		const key = "ses_maintenance"
		putRaw(t, reg.watcher.KV().Legacy(), key, SessionEntry{MachineID: "lifecycle-machine", UpdatedAt: time.Now().UnixMilli()})
		if _, _, _, err := reg.PutClearingGap(ctx, key, "lifecycle-machine", true, []string{}); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetRepositoryGap(ctx, key, "gap"); err != nil {
			t.Fatal(err)
		}
		if err := reg.ClearRepositoryGap(ctx, key, "gap"); err != nil {
			t.Fatal(err)
		}
		if err := reg.RenewWithin(ctx, key, func(SessionEntry) bool { return true }); err != nil {
			t.Fatal(err)
		}
		requireLifecycle(t, met, startsSample, 0, "claim refreshes and stored-entry maintenance")
		if err := reg.Put("ses_real_registration", lifecycleEntry("")); err != nil {
			t.Fatal(err)
		}
		requireLifecycle(t, met, startsSample, 1, "a separate registration")
	})
	t.Run("server-written and invalid values are not removed registrations", func(t *testing.T) {
		t.Parallel()
		met := metrics.New()
		client := setupNATS(t)
		reg := lifecycleRegistry(t, client, met)
		raw := reg.watcher.KV().Legacy()
		ctx := testwait.Context(t)
		for _, conditional := range []bool{false, true} {
			for _, validJSON := range []bool{false, true} {
				key := "ses_unregistered_" + strconv.FormatBool(conditional) + "_" + strconv.FormatBool(validJSON)
				if validJSON {
					body := []byte(`{"session_id":"` + key + `","machine_id":"copied-machine","updated_at":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `,"projects":[]}`)
					if _, err := DecodeEntry(key, body); err != nil {
						t.Fatalf("the server-written control needs valid input: %v", err)
					}
					testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, key, body)
				} else if _, err := raw.Put(key, []byte(`{"invalid":`)); err != nil {
					t.Fatal(err)
				}
				if conditional {
					if outcome, err := reg.DeleteIf(ctx, key, DeleteConditions{NotRegisteredAfter: time.Now().Add(time.Minute).UnixMilli()}); err != nil || outcome != EntryDeleted {
						t.Fatalf("delete %s: %s, %v", key, outcome, err)
					}
				} else if err := reg.Delete(ctx, key); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("the native delete did not remove %s: %v", key, err)
				}
			}
		}
		requireLifecycle(t, met, cleanStopSample, 0, "deletes of server-written or invalid values")
		if err := reg.Put("ses_real_removed", lifecycleEntry("")); err != nil {
			t.Fatal(err)
		}
		if err := reg.Delete(ctx, "ses_real_removed"); err != nil {
			t.Fatal(err)
		}
		requireLifecycle(t, met, cleanStopSample, 1, "a separate real registration's removal")
	})
}
