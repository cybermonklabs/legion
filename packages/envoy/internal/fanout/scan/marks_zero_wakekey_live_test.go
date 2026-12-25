//go:build natslive

package scan_test

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// otherOwner is a second owner ENVOY_FANOUT_OWNER_LANES names, so a restore wake goes on two lanes.
const otherOwner = "other-owner"

// firstWakeID is the Nats-Msg-Id of the restore wake wake-key's first_wake_owed owes on owner's
// lane, keyed by key.
func (w *zeroWorld) firstWakeID(t *testing.T, key [native.WakeKeyBytes]byte, owner string) string {
	t.Helper()
	return marks.RestoreWakeID(key[:], owner, native.FanoutBucket, w.streamIdentity(t, "KV_"+native.FanoutBucket))
}

// restoreWakesOn are the Nats-Msg-Ids of the restore wakes on owner's lane, oldest first.
func (w *zeroWorld) restoreWakesOn(t *testing.T, owner string) []string {
	t.Helper()
	var ids []string
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+owner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("decode a message on %s's lane: %v", owner, err)
		}
		if m.MarksRestored != nil {
			ids = append(ids, headerID(msg.Header))
		}
	}
	return ids
}

// headerID is a stored message's Nats-Msg-Id.
func headerID(h map[string][]string) string {
	if v := h["Nats-Msg-Id"]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// awaitFirstWakePaid waits until wake-key reads with its flag cleared and the restore wake it owed
// stands once on each owner's lane, and returns the key.
func (w *zeroWorld) awaitFirstWakePaid(t *testing.T, what string, owners ...string) native.WakeKeyValue {
	t.Helper()
	v := testwait.Until(t, what+": wake-key read with first_wake_owed cleared", func() (native.WakeKeyValue, bool) {
		v, ok := w.wakeKey(t)
		return v, ok && !v.FirstWakeOwed
	})
	for _, owner := range owners {
		want := w.firstWakeID(t, v.Key, owner)
		testwait.Until(t, what+": the restore wake on "+owner+"'s lane", func() ([]string, bool) {
			ids := w.restoreWakesOn(t, owner)
			return ids, slices.Equal(ids, []string{want})
		})
	}
	return v
}

// zeroStepHold holds partition 0's tasks at step until the partition it is set on crashes.
type zeroStepHold struct {
	step    string
	once    sync.Once
	reached chan struct{}
	crashed func() <-chan struct{}
}

func newZeroStepHold(step string) *zeroStepHold {
	return &zeroStepHold{step: step, reached: make(chan struct{})}
}

// hook is MarksHooks.AtZeroStep: at h's step the first time, it waits for the crash.
func (h *zeroStepHold) hook(step string) {
	if step != h.step {
		return
	}
	first := false
	h.once.Do(func() { first = true; close(h.reached) })
	if first {
		<-h.crashed()
	}
}

func TestEachWakeKeyCreateStoresTheRestoreWake(t *testing.T) {
	t.Parallel()

	t.Run("the first create on a stack", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.WakeKeyKey)
		cfg := w.marks(t, true)
		cfg.OwnerLanes = append(cfg.OwnerLanes, otherOwner)
		w.start(t, 0, w.marksConfig("replica-0", cfg), 0, nil)
		w.awaitFirstWakePaid(t, "the first create", nativeaccounts.RigOwner, otherOwner)
		requireFlagWrites(t, kw)
	})

	t.Run("the create after the hour purge of an unreadable wake-key", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		w.plantFanout(t, native.WakeKeyKey, []byte("not a wake-key"))
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.WakeKeyKey)
		cfg := w.marks(t, true)
		cfg.UnreadablePurgeAfter = 2 * time.Second
		w.start(t, 0, w.marksConfig("replica-0", cfg), 0, nil)
		w.awaitFirstWakePaid(t, "the create after the purge", nativeaccounts.RigOwner)
		requireFlagWrites(t, kw)
	})

	t.Run("the create after an empty start of envoy_fanout", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+"ses_standing_0", recordValue(t, "ses_standing_0", 1))
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		w.awaitFirstWakePaid(t, "the create after an empty start", nativeaccounts.RigOwner)
	})

	t.Run("a crash between the create and the wake, the create's answer lost", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		hold := newZeroStepHold("restore-wake")
		cfg := w.marks(t, true)
		cfg.OwnerLanes = append(cfg.OwnerLanes, otherOwner)
		c := w.marksConfig("replica-0", cfg)
		c.MarksHooks.AtZeroStep = hold.hook
		var lost *testnats.LostAnswers
		a := w.start(t, 0, c, 0, func(p *testnats.Proxy) {
			lost = p.LoseAnswers("$KV."+native.FanoutBucket+"."+native.WakeKeyKey, "", 1, 0)
		})
		hold.crashed = func() <-chan struct{} { return a.crashed }
		testwait.Receive(t, "partition 0's tasks to reach the restore wake", hold.reached)
		fanouttest.RequireLost(t, "the create's answer", lost)
		if v, ok := w.wakeKey(t); !ok || !v.FirstWakeOwed {
			t.Fatalf("wake-key is %+v (found %t) before the wake, want it created with first_wake_owed", v, ok)
		}
		a.crash()
		if ids := w.restoreWakesOn(t, nativeaccounts.RigOwner); len(ids) != 0 {
			t.Fatalf("the crashed owner stored restore wakes %v, want none", ids)
		}
		b := w.marksConfig("replica-1", cfg)
		w.start(t, 1, b, 0, nil)
		w.awaitFirstWakePaid(t, "the next owner", nativeaccounts.RigOwner, otherOwner)
	})

	t.Run("a crash between the wake and the flag's clearing stores the wake again", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		hold := newZeroStepHold("flag-clear")
		c := w.marksConfig("replica-0", w.marks(t, true))
		c.MarksHooks.AtZeroStep = hold.hook
		a := w.start(t, 0, c, 0, nil)
		hold.crashed = func() <-chan struct{} { return a.crashed }
		testwait.Receive(t, "partition 0's tasks to reach the flag's clearing", hold.reached)
		v, _ := w.wakeKey(t)
		want := w.firstWakeID(t, v.Key, nativeaccounts.RigOwner)
		a.crash()
		var published *testnats.RecordedPublishes
		w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, func(p *testnats.Proxy) {
			published = p.RecordPublishes(ownerLane)
		})
		w.awaitFirstWakePaid(t, "the next owner", nativeaccounts.RigOwner)
		if ids := publishedIDs(t, published); !slices.Equal(ids, []string{want}) {
			t.Fatalf("the next owner published the restore wakes %v, want the one the flag owes again, %s", ids, want)
		}
	})

	t.Run("two owners of partition 0 race the create", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK, store: fanouttest.Options{LivenessAge: 3 * time.Second}})
		hold := &zeroStepHold{step: "wake-key-create", reached: make(chan struct{})}
		release := make(chan struct{})
		hold.crashed = func() <-chan struct{} { return release }
		c := w.marksConfig("replica-0", w.marks(t, true))
		c.MarksHooks.AtZeroStep = hold.hook
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.WakeKeyKey, native.MarksIdentityKey, native.MarksReconciledKey)
		a := w.start(t, 0, c, 0, nil)
		published := a.proxy.RecordPublishes(ownerLane)
		testwait.Receive(t, "the first owner to reach its create", hold.reached)
		a.proxy.Freeze()
		w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, nil)
		v := w.awaitFirstWakePaid(t, "the second owner", nativeaccounts.RigOwner)
		close(release)
		a.proxy.Restore()
		requireNever(t, 3*time.Second, "a second restore wake after the deposed owner's refused create", func() (string, bool) {
			lane, deposed := w.restoreWakesOn(t, nativeaccounts.RigOwner), publishedIDs(t, published)
			want := w.firstWakeID(t, v.Key, nativeaccounts.RigOwner)
			marksWake := bucketWakeID(v.Key[:], native.MarksBucket, w.streamIdentity(t, "KV_"+native.MarksBucket))
			for _, id := range append(slices.Clone(lane), deposed...) {
				if id != want {
					return fmt.Sprintf("restore wake %s beside %s (the stored key's marks wake is %s; lane %v, the deposed owner's publishes %v, writes %v)", id, want, marksWake, lane, deposed, kw.keys()), true
				}
			}
			return "", false
		})
	})

	t.Run("an owner's loop and its reconcile race the create", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		// With reconcile-gen standing, the reconcile's first pass reaches its create beside the loop's;
		// otherwise it waits for partition 0's create of reconcile-gen, and the loop settles the
		// never-on stack before the reconcile sees a change, so no second create comes.
		w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, 0, true))
		hold := &zeroStepHold{step: "wake-key-create", reached: make(chan struct{})}
		release := make(chan struct{})
		hold.crashed = func() <-chan struct{} { return release }
		c := w.marksConfig("replica-0", w.marks(t, true))
		c.MarksHooks.AtZeroStep = hold.hook
		r := w.start(t, 0, c, 0, nil)
		published := r.proxy.RecordPublishes(ownerLane)
		testwait.Receive(t, "one of the owner's creates to reach its hold", hold.reached)
		v := w.awaitFirstWakePaid(t, "the other create", nativeaccounts.RigOwner)
		close(release)
		want := w.firstWakeID(t, v.Key, nativeaccounts.RigOwner)
		requireNever(t, 3*time.Second, "a second restore wake after the held create was refused", func() (string, bool) {
			ids := append(w.restoreWakesOn(t, nativeaccounts.RigOwner), publishedIDs(t, published)...)
			for _, id := range ids {
				if id != want {
					return "restore wake " + id + " beside " + want, true
				}
			}
			return "", false
		})
	})
}

// requireFlagWrites checks wake-key's writes: a create with first_wake_owed, then the flag cleared
// over the same key.
func requireFlagWrites(t *testing.T, kw *keyWatch) {
	t.Helper()
	var flags []bool
	var keys [][native.WakeKeyBytes]byte
	for _, s := range kw.seen() {
		v, err := native.DecodeWakeKeyValue(s.data)
		if err != nil {
			continue
		}
		flags, keys = append(flags, v.FirstWakeOwed), append(keys, v.Key)
	}
	if !slices.Equal(flags, []bool{true, false}) || keys[0] != keys[1] {
		t.Fatalf("wake-key's writes hold first_wake_owed %v, want the create with it set and then its clearing over the same key", flags)
	}
}
