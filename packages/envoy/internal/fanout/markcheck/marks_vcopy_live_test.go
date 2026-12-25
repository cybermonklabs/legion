//go:build natslive

package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// vcopyQuiet is how long a marks-v-copy case reads the lane after an answer before it counts the
// answers: many times an answer's latency on the rig, so a second answer would be stored within it.
const vcopyQuiet = time.Second

// vcopyHold is a test hook's hold: Reached is closed once the hooked code reaches it, and Release
// lets that code go on.
type vcopyHold struct {
	reached, released chan struct{}
	reachOnce, once   sync.Once
}

func newVcopyHold(t *testing.T) *vcopyHold {
	h := &vcopyHold{reached: make(chan struct{}), released: make(chan struct{})}
	t.Cleanup(h.Release)
	return h
}

// wait marks the hold reached and waits for its release.
func (h *vcopyHold) wait() {
	h.reachOnce.Do(func() { close(h.reached) })
	<-h.released
}

// Release lets the held code go on.
func (h *vcopyHold) Release() { h.once.Do(func() { close(h.released) }) }

// await waits until the hooked code has reached the hold.
func (h *vcopyHold) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, h.reached)
}

// vcopySignal is closed once a hook has seen its session.
type vcopySignal struct {
	sid  string
	once sync.Once
	seen chan struct{}
}

func newVcopySignal(sid string) *vcopySignal {
	return &vcopySignal{sid: sid, seen: make(chan struct{})}
}

// see is the hook: it closes the signal at sid.
func (s *vcopySignal) see(sid string) {
	if sid == s.sid {
		s.once.Do(func() { close(s.seen) })
	}
}

// vcopyOptions are holder's service options on r with the marks store adapter's writes held through
// the hooks it answers.
func vcopyOptions(r *Rig, holder string) (service.Options, *fanouttest.MarkHooks) {
	hooks := fanouttest.NewMarkHooks()
	opts := r.FanoutOptions(holder)
	opts.Marks.TestHooks = &service.MarksTestHooks{Writes: hooks.Hooks()}
	return opts, hooks
}

// vcopyCrash stops f as a crashed process stops: every connection through its proxy, the pinned
// one among them, is cut and no new one is let through, so nothing it still holds is sent; then
// each of release lets a write the case holds go on, to fail on the cut connection, and the
// service is drained in the background, as a crashed process's goroutines end on their own, since
// a drain waits for work that can no longer reach its stores.
func vcopyCrash(t *testing.T, f *Fanout, release ...func()) {
	t.Helper()
	f.once.Do(func() {
		f.Proxy.Cut()
		for _, r := range release {
			r()
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = f.Drain(ctx)
			f.conn.Close()
		}()
	})
	t.Logf("crashed %s at %s", f.Holder, time.Now().UTC().Format(time.RFC3339Nano))
}

// vcopyPut puts value on key of bucket as the operator of the bucket's account, and answers the
// put's sequence.
func vcopyPut(t *testing.T, r *Rig, bucket, key string, value []byte) uint64 {
	t.Helper()
	stream := "KV_" + bucket
	ack, err := r.Ops.JetStream(stream).Publish(testnats.Context(t), "$KV."+bucket+"."+key, value)
	if err != nil {
		t.Fatalf("put %s into %s as its operator: %v", key, bucket, err)
	}
	return ack.Sequence
}

// vcopyPutCopy puts c as sid's copy into envoy_fanout as its operator.
func vcopyPutCopy(t *testing.T, r *Rig, sid string, c native.MarkCopy) uint64 {
	t.Helper()
	value, err := native.EncodeMarkCopy(c)
	if err != nil {
		t.Fatalf("encode the copy of %s: %v", sid, err)
	}
	return vcopyPut(t, r, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, value)
}

// vcopyCopy is sid's copy in envoy_fanout, read at its leader; false for none, and for a key whose
// last message is a delete or a purge.
func vcopyCopy(t *testing.T, r *Rig, sid string) (native.MarkCopy, bool) {
	t.Helper()
	value, ok := fanoutKey(t, r, native.MarkCopyKeyPrefix+sid)
	if !ok {
		return native.MarkCopy{}, false
	}
	c, err := native.DecodeMarkCopy(value)
	if err != nil {
		t.Fatalf("decode the copy of %s: %v", sid, err)
	}
	return c, true
}

// vcopyTombstone is the tombstone of the rig owner's mark of sid at N n of binding, ended (a), as
// an earlier owner of f's envoy_fanout identity left it a minute ago, at version.
func vcopyTombstone(t *testing.T, r *Rig, binding, n, version uint64) native.MarkTombstone {
	t.Helper()
	return native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, Case: native.MarkEndCaseA, N: n,
		DeletedAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Second), Version: version,
		Term: native.MarkTerm{Counter: 1, StreamID: r.StreamIdentity(t, "KV_"+native.FanoutBucket)},
	}
}

// sameTombstone reports whether a and b are one tombstone.
func sameTombstone(a, b native.MarkTombstone) bool {
	return a.Owner == b.Owner && a.Actor == b.Actor && a.BindingGeneration == b.BindingGeneration && a.Case == b.Case && a.N == b.N &&
		a.DeletedAt.Equal(b.DeletedAt) && a.Version == b.Version && a.Term == b.Term
}

// vcopyBelowFor fails the test unless partition 0's checkpoint stays below p for d.
func vcopyBelowFor(t *testing.T, r *Rig, what string, p uint64, d time.Duration) {
	t.Helper()
	for until := time.Now().Add(d); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if got := r.Checkpoint(t, 0); got >= p {
			t.Fatalf("%s: partition 0's checkpoint is at %d, at or past the mark's source %d", what, got, p)
		}
	}
}

// vcopyAwaitRecordBelow waits until sid's record holds N n and fails the test where partition 0's
// checkpoint passes the mark's source p before that record is written: each read takes the
// checkpoint first, so a record still absent after it was absent when the checkpoint was read.
func vcopyAwaitRecordBelow(t *testing.T, r *Rig, what, sid string, n, p uint64) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, what, func() (native.MarkRecord, bool) {
		checkpoint := r.Checkpoint(t, 0)
		rec, ok := r.Record(t, sid)
		if written := ok && rec.N == n; !written && checkpoint >= p {
			t.Fatalf("%s: partition 0's checkpoint is at %d, past the mark's source %d, while %s's record reads %+v (present %t)", what, checkpoint, p, sid, rec, ok)
		}
		return rec, ok && rec.N == n
	})
}

// vcopyAnsweredOnce waits for the answer to sid's mark under id, which must be applied, reads the
// lane a quiet span longer, and fails the test unless the lane holds that one answer to any mark of
// sid.
func vcopyAnsweredOnce(t *testing.T, r *Rig, what, sid, id string) LaneAnswer {
	t.Helper()
	answer := r.AwaitAnswer(t, sid, id)
	if answer.Applied == nil {
		t.Fatalf("%s: the mark of %s under %s is answered %+v, want applied", what, sid, id, answer.MarkAnswer)
	}
	testwait.Span(t, vcopyQuiet, "a second answer to the mark would be stored within this span")
	if answers := r.AnswersOf(t, nativeaccounts.RigOwner, sid); len(answers) != 1 {
		t.Errorf("%s: the owner's lane holds %d answers to marks of %s, want the one applied answer: %+v", what, len(answers), sid, answers)
	}
	return answer
}

// vcopyNoRestoreWake fails the test where the rig owner's lane holds a restore wake stored after
// seq, or where published, the restarted replica's publishes to that lane, sends a restore wake
// again: the first turn-on stores one for each store's first identity, and one sent again under the
// same message id is deduplicated, so only the publish shows it.
func vcopyNoRestoreWake(t *testing.T, r *Rig, what string, seq uint64, published *testnats.RecordedPublishes) {
	t.Helper()
	wakes := map[string]bool{}
	for _, msg := range r.Messages(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("the message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		if m.MarksRestored == nil {
			continue
		}
		wakes[natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader)] = true
		if msg.Sequence > seq {
			t.Errorf("%s: the owner's lane holds the restore wake %+v at %d, want none", what, *m.MarksRestored, msg.Sequence)
		}
	}
	for _, p := range published.Publishes() {
		for line := range strings.Lines(string(p.Header)) {
			if id, ok := strings.CutPrefix(strings.TrimSpace(line), jetstream.MsgIDHeader+":"); ok && wakes[strings.TrimSpace(id)] {
				t.Errorf("%s: the restarted replica sent the restore wake %s again, want none", what, strings.TrimSpace(id))
			}
		}
	}
}

// vcopyLanePublishes starts the record of a replica's publishes to the rig owner's lane, as a
// StartFanout prepare function, into *published.
func vcopyLanePublishes(published **testnats.RecordedPublishes) func(*testnats.Proxy) {
	return func(p *testnats.Proxy) {
		*published = p.RecordPublishes(native.OwnerWakePrefix + nativeaccounts.RigOwner)
	}
}

// vcopyRetryEvery is how long a case waits for fan-out's answer to a mark before it sends the
// owner's mark again under a fresh publication id: fan-out sets back a mark it cannot decide, such
// as one whose store generation changed under it, for the owner's retry.
const vcopyRetryEvery = 5 * time.Second

// vcopyMarkAnswer sends the rig owner's mark of sid at N n of binding, and again each
// vcopyRetryEvery as the owner does, and returns fan-out's first answer to any of them.
func vcopyMarkAnswer(t *testing.T, r *Rig, sid string, binding, n uint64) LaneAnswer {
	t.Helper()
	id, _ := r.Mark(t, sid, binding, n)
	ids, sent := []string{id}, time.Now()
	return testwait.Until(t, "fan-out's answer to the mark of "+sid+" at N "+strconv.FormatUint(n, 10)+", sent again as the owner does", func() (LaneAnswer, bool) {
		for _, a := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
			if slices.Contains(ids, a.Echo.PublicationID) {
				return a, true
			}
		}
		if time.Since(sent) >= vcopyRetryEvery {
			id, _ := r.Mark(t, sid, binding, n)
			ids, sent = append(ids, id), time.Now()
		}
		return LaneAnswer{}, false
	})
}

// vcopyMail stores a daemon message for sid and answers its sequence.
func vcopyMail(t *testing.T, r *Rig, sid, text string) uint64 {
	t.Helper()
	seq, err := r.Senders.Daemon(testnats.Context(t), sid, []byte(strconv.Quote(text)))
	if err != nil {
		t.Fatalf("store %s's message %q: %v", sid, text, err)
	}
	return seq
}

// vcopyCrashedCreate runs fan-out on r with sid's context c registered and the tombstone older as
// sid's copy, holds the record put of the owner's mark of sid at N n of binding after the mark's
// copy, has a later source of the session copied while the checkpoint stays below the mark's
// source, and crashes fan-out with the put never sent. It answers the mark's publication id and
// its P.
func vcopyCrashedCreate(t *testing.T, r *Rig, c *fanouttest.HeadContext, older native.MarkTombstone, binding, n uint64) (string, uint64) {
	t.Helper()
	sid := c.SID
	opts, hooks := vcopyOptions(r, "fanout-a")
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	c.Register()
	r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	vcopyPutCopy(t, r, sid, native.MarkCopy{Tombstone: &older})
	put := hooks.HoldRecordWrite(sid)
	t.Cleanup(put.Release)
	id, p := r.Mark(t, sid, binding, n)
	testwait.Receive(t, "the crashing process's record put of "+sid+" to be held after its copy", put.Held())
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != n || got.Record.PublicationID != id || got.Prior == nil || !sameTombstone(*got.Prior, older) {
		t.Fatalf("with the record put held %s's copy is %+v (found %t), want the create of N %d with the older tombstone as its prior", sid, got, ok, n)
	}
	later := vcopyMail(t, r, sid, "after the mark")
	r.AwaitItems(t, "the session's later source copied while its record put is held", c, native.MarkerRegistration, CopyOf(later))
	vcopyBelowFor(t, r, "while the record put is held", p, 1500*time.Millisecond)
	vcopyCrash(t, f, put.Release)
	if rec, ok := r.Record(t, sid); ok {
		t.Fatalf("after the crash %s's record reads %+v, want none: the put was never sent", sid, rec)
	}
	return id, p
}

// marks-v-copy (1): crash fan-out after its copy of a new record and before the record, then restart
// it, once with the replay of the mark's source held (scan.MarksHooks.BeforeMarkDecision) until the
// start's reconcile has written that copy back, and once with no hold, so that the replay may decide
// first; in a third run, let the restarted owner's reconcile list a second session's existing copy
// key and stop it (scan.MarksHooks.BeforeReconcileSession) before it sends that key's read; then let
// that owner apply a higher N for that session, rewriting the listed key with a copy of its
// activation's term while fanouttest.HoldRecordWrite holds the record write; release the hook, wait
// until the reconcile reports that session settled (scan.MarksHooks.ReconcileSettled), read the copy
// while the record write is still held, then release the record write. The crashed mark is a create
// over an older tombstone, its prior. Pass: in the held run the restarted fan-out writes the copy back
// to its prior and the replay at P then applies the mark again; in the run with no hold either that
// order holds or the replay applies the mark first and its create keeps the copy's prior; in both the
// mark stands, answered once, no restore wake is stored, and the checkpoint never passes the mark's
// source before the record is written; in the third run the copy read after the reconcile settles the
// second session holds the higher N while its record write is held, then its record lands and its
// mark stands, answered applied once.
func TestMarksVCopy1(t *testing.T) {
	t.Parallel()

	t.Run("the replay held until the reconcile wrote the copy back", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		sid := "ses_copy1_held"
		c := r.Context(sid, 1, 1)
		older := vcopyTombstone(t, r, 1, 1, 2)
		id, p := vcopyCrashedCreate(t, r, c, older, 1, 2)

		replay, settled := newVcopyHold(t), newVcopySignal(sid)
		defer replay.Release()
		opts := r.FanoutOptions("fanout-a")
		opts.LagReadHooks.BeforeMarkDecision = func(s string) {
			if s == sid {
				replay.wait()
			}
		}
		opts.LagReadHooks.ReconcileSettled = settled.see
		var published *testnats.RecordedPublishes
		r.StartFanout(t, 0, opts, vcopyLanePublishes(&published))
		testwait.Receive(t, "the restart's reconcile to settle "+sid, settled.seen)
		if got, ok := vcopyCopy(t, r, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil || got.Pending == nil ||
			got.Pending.N != 2 || got.Pending.PublicationID != id {
			t.Fatalf("once the restart's reconcile settled %s the copy is %+v (found %t), want it written back to its prior, the older tombstone, holding the create of N 2 as pending", sid, got, ok)
		}
		if got := r.Checkpoint(t, 0); got >= p {
			t.Fatalf("with the replay held partition 0's checkpoint is at %d, past the mark's source %d", got, p)
		}
		replay.Release()
		rec := vcopyAwaitRecordBelow(t, r, "the replay at P to write the record", sid, 2, p)
		if rec.PublicationID != id || rec.Ended != nil {
			t.Errorf("%s's record reads %+v, want the replay's write of the mark under %s standing", sid, rec, id)
		}
		vcopyAnsweredOnce(t, r, "the replay at P", sid, id)
		vcopyNoRestoreWake(t, r, "the restart", p, published)
	})

	t.Run("no hold", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		sid := "ses_copy1_free"
		c := r.Context(sid, 1, 1)
		older := vcopyTombstone(t, r, 1, 1, 2)
		id, p := vcopyCrashedCreate(t, r, c, older, 1, 2)

		var published *testnats.RecordedPublishes
		r.StartFanout(t, 0, r.FanoutOptions("fanout-a"), vcopyLanePublishes(&published))
		rec := vcopyAwaitRecordBelow(t, r, "the replay at P to write the record", sid, 2, p)
		if rec.PublicationID != id || rec.Ended != nil {
			t.Errorf("%s's record reads %+v, want the replay's write of the mark under %s standing", sid, rec, id)
		}
		vcopyAnsweredOnce(t, r, "the replay at P", sid, id)
		if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != 2 || got.Record.PublicationID != id || got.Pending != nil ||
			got.Prior == nil || !sameTombstone(*got.Prior, older) {
			t.Errorf("once the replay applied the mark %s's copy is %+v (found %t), want the replayed create of N 2 keeping the older tombstone as its prior", sid, got, ok)
		}
		vcopyNoRestoreWake(t, r, "the restart", p, published)
	})

	t.Run("the reconcile held at a listed copy while this activation raises it", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		const sid = "ses_copy1_listed"
		f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
		r.AwaitMarksOn(t, f)
		registered(t, r, sid)
		markApplied(t, r, sid, 1, 1)
		if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != 1 {
			t.Fatalf("before the restart %s's copy is %+v (found %t), want its record of N 1", sid, got, ok)
		}
		f.Stop(t)

		listed, settled := newVcopyHold(t), newVcopySignal(sid)
		defer listed.Release()
		opts, hooks := vcopyOptions(r, "fanout-a")
		opts.LagReadHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				listed.wait()
			}
		}
		opts.LagReadHooks.ReconcileSettled = settled.see
		r.StartFanout(t, 0, opts)
		listed.await(t, "the restart's reconcile to hold "+sid+"'s listed copy before its read")
		put := hooks.HoldRecordWrite(sid)
		t.Cleanup(put.Release)
		id, p := r.Mark(t, sid, 1, 2)
		testwait.Receive(t, "the raise's record write to be held", put.Held())
		if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != 2 || got.Record.PublicationID != id {
			t.Fatalf("with the raise's record write held %s's copy is %+v (found %t), want the raise of N 2 this activation wrote", sid, got, ok)
		}
		listed.Release()
		testwait.Receive(t, "the reconcile to report "+sid+" settled", settled.seen)
		if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != 2 || got.Record.PublicationID != id || got.Pending != nil {
			t.Errorf("once the reconcile settled %s, its record write still held, the copy is %+v (found %t), want the raise of N 2 as this activation wrote it", sid, got, ok)
		}
		if rec, ok := r.Record(t, sid); !ok || rec.N != 1 {
			t.Errorf("with the raise's record write held %s's record reads %+v (present %t), want N 1", sid, rec, ok)
		}
		put.Release()
		rec := vcopyAwaitRecordBelow(t, r, "the raise's record to land", sid, 2, p)
		if rec.PublicationID != id || rec.Ended != nil {
			t.Errorf("%s's record reads %+v, want the raise under %s standing", sid, rec, id)
		}
		answer := r.AwaitAnswer(t, sid, id)
		testwait.Span(t, vcopyQuiet, "a second answer to the raise would be stored within this span")
		if answer.Applied == nil {
			t.Errorf("the raise is answered %+v, want applied", answer.MarkAnswer)
		}
		if got := r.AnswersTo(t, sid, id); len(got) != 1 {
			t.Errorf("the raise is answered %d times, want once: %+v", len(got), got)
		}
	})
}

// marks-v-copy (2): end and delete a record, then restore envoy_session_marks alone from a backup
// that still holds it standing. The end is its owner's end (a), whose record fan-out deletes at the
// later of EndKeyKeep after the write that ended it and its end key's delete, leaving its tombstone.
// Pass: the record reads ended or absent after the repair.
func TestMarksVCopy2(t *testing.T) {
	t.Parallel()
	const sid = "ses_copy2_deleted"
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	registered(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)

	if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", sid, err)
	}
	awaitRecord(t, r, "the owner's end (a) of "+sid+" to apply", sid, endedBy(native.MarkEndCaseA, 1))
	awaitRecord(t, r, "fan-out to delete the ended record once its keep and its end key's have passed", sid, func(_ native.MarkRecord, ok bool) bool { return !ok })
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Tombstone == nil || got.Tombstone.Case != native.MarkEndCaseA || got.Tombstone.N != 1 {
		t.Fatalf("once fan-out deleted %s's record its copy is %+v (found %t), want its tombstone of case a at N 1", sid, got, ok)
	}

	restoreMarks(t, r, f, backup, fanouttest.RestoreMarksOptions{MarksAlone: true})
	for _, when := range []string{"once the repair's reconcile opened the gate", "a quiet span later"} {
		if rec, ok := r.Record(t, sid); ok && rec.Ended == nil {
			t.Fatalf("%s %s's record reads %+v, standing again; want it ended or absent", when, sid, rec)
		}
		testwait.Span(t, vcopyQuiet, "a forward write of the restored record would land within this span")
	}
}

// marks-v-copy (2b): as (2), but the mark ends by its owner's end (a), whose context stays live, and
// marks-identity in envoy_fanout is unreadable when the repair of envoy_session_marks alone lands:
// fan-out holds the unreadable record for the checks' IdentityPurge, the held series naming it, then
// purges it by its own purge path, and the missing marks-identity counts as a change of both stores
// while the current envoy_fanout still holds the tombstone. Pass: the held series names marks-identity
// before the purge; after the reconcile the tombstone, newer than the brought-back record, has deleted
// it: the record reads absent and the copy is still that tombstone.
func TestMarksVCopy2b(t *testing.T) {
	t.Parallel()
	const sid = "ses_copy2b_deleted"
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	registered(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", sid, err)
	}
	awaitRecord(t, r, "the owner's end (a) of "+sid+" to apply", sid, endedBy(native.MarkEndCaseA, 1))
	awaitRecord(t, r, "fan-out to delete the ended record once its keep and its end key's have passed", sid, func(_ native.MarkRecord, ok bool) bool { return !ok })
	tomb, ok := vcopyCopy(t, r, sid)
	if !ok || tomb.Tombstone == nil || tomb.Tombstone.Case != native.MarkEndCaseA || tomb.Tombstone.N != 1 {
		t.Errorf("once fan-out deleted %s's record its copy is %+v (found %t), want its tombstone of case a at N 1", sid, tomb, ok)
	}
	f.Stop(t)

	fanouttest.RestoreMarks(t, r.Ops, backup, fanouttest.RestoreMarksOptions{MarksAlone: true}).Lift()
	vcopyPut(t, r, native.FanoutBucket, native.MarksIdentityKey, vcopyUndecodable)
	if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil {
		t.Fatalf("the repair brought %s's record back as %+v (present %t), want it standing as the backup holds it", sid, rec, ok)
	}
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	testwait.Until(t, "the held series to name the unreadable marks-identity", func() ([]scan.ReconcileHold, bool) {
		p := f.Owner(0)
		if p == nil {
			return nil, false
		}
		held := p.MarkStats().ReconcileHeld
		return held, slices.ContainsFunc(held, func(h scan.ReconcileHold) bool { return h.Key == native.MarksIdentityKey })
	})
	r.AwaitMarksOn(t, f)
	for _, when := range []string{"once the reconcile of both stores opened the gate", "a quiet span later"} {
		if rec, ok := r.Record(t, sid); ok {
			t.Fatalf("%s %s's record reads %+v, back; want the tombstone to have deleted it", when, sid, rec)
		}
		testwait.Span(t, vcopyQuiet, "a forward write of the brought-back record would land within this span")
	}
	if got, ok := vcopyCopy(t, r, sid); tomb.Tombstone != nil && (!ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, *tomb.Tombstone)) {
		t.Errorf("after the reconcile %s's copy is %+v (found %t), want the tombstone %+v", sid, got, ok, *tomb.Tombstone)
	}
}

// vcopyRetired retires c as its stored head shows it: by the session's own retirement, with no
// retirement member, or, with other, by an owner's requested retirement, an end (b)'s or an absence
// retirement's, with the term and the head key's revision that request read; with lost, the head
// keeps its loss mark, Lost, and its status before reads unknown.
func vcopyRetired(t *testing.T, r *Rig, c *fanouttest.HeadContext, other, lost bool) {
	t.Helper()
	head := c.Head()
	if lost {
		head.Lost = listenerwire.CatchupLostKept
		c.Write(head)
		head.StatusBefore = listenerwire.CatchupStatusUnknown
	} else {
		head.StatusBefore = head.Status
	}
	if other {
		key, err := native.ContextHeadKey(c.SID, c.Ctx)
		if err != nil {
			t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
		}
		kv, err := r.Ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket)
		if err != nil {
			t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
		}
		entry, err := kv.Get(testnats.Context(t), key)
		if err != nil {
			t.Fatalf("read the head of %s/%s: %v", c.SID, c.Ctx, err)
		}
		head.Retirement = &listenerwire.CatchupHeadRetirement{Term: 1, Revision: entry.Revision()}
	}
	var change [16]byte
	if _, err := rand.Read(change[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	head.Status = listenerwire.CatchupStatusRetired
	head.Change = listenerwire.CatchupHeadChange{ID: hex.EncodeToString(change[:]), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	c.Write(head)
}

// vcopyPlantRecord puts the rig owner's standing record of sid at N n of binding into
// envoy_session_marks as its operator, as a restore brings back a record that envoy_fanout holds
// no copy of: marked an hour ago at sequence 1, version 1, under the term of envoy_fanout's identity
// now.
func vcopyPlantRecord(t *testing.T, r *Rig, sid string, binding, n uint64) {
	t.Helper()
	var publication [16]byte
	if _, err := rand.Read(publication[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	rec := native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: n, PublicationID: hex.EncodeToString(publication[:]),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: r.StreamIdentity(t, bus.Stream), Seq: 1},
		MarkedAt: time.Now().Add(-time.Hour).UTC().Truncate(time.Second), Version: 1,
		Term: native.MarkTerm{Counter: 1, StreamID: r.StreamIdentity(t, "KV_"+native.FanoutBucket)},
	}
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the record of %s: %v", sid, err)
	}
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+sid, value)
}

// vcopyEndCAnswered waits until sid's record reads ended (c) at N n and the rig owner's lane holds
// the end (c) answer of it.
func vcopyEndCAnswered(t *testing.T, r *Rig, what, sid string, n uint64) {
	t.Helper()
	awaitRecord(t, r, what+": "+sid+"'s mark ended by (c)", sid, endedBy(native.MarkEndCaseC, n))
	answer := testwait.Until(t, what+": the end (c) answer of "+sid+" on its owner's lane", func() (LaneEnd, bool) {
		for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
			if a.Echo.Case == native.MarkEndCaseC {
				return a, true
			}
		}
		return LaneEnd{}, false
	})
	if answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseC || answer.Ended.N != n {
		t.Errorf("%s: the end (c) of %s is answered %+v, want ended (c) at N %d", what, sid, answer.EndAnswer, n)
	}
}

// vcopyStands fails the test unless sid's record stands at N n.
func vcopyStands(t *testing.T, r *Rig, what, sid string, n uint64) {
	t.Helper()
	if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil || rec.N != n {
		t.Errorf("%s: %s's record reads %+v (present %t), want its mark standing at N %d", what, sid, rec, ok, n)
	}
}

// marks-v-copy (3): start envoy_fanout with no copy of six sessions, change both stores' identities in
// place, as a forced recovery of both does, and restore six standing records with no copy: one whose
// binding's contexts the session retired by its own stored retirement after the mark; one whose
// binding's contexts an operator's end (b) retired before the loss, its end key gone and its owner's
// stand-in putting nothing; one with a live context; one of whose binding no context exists, its
// session holding a live context at binding_generation 0; one whose mark applied after its binding's
// contexts had all retired for absence while live contexts of binding_generation 0 kept the session;
// and one whose mark applied after the session had retired its binding's contexts itself while live
// contexts of binding_generation 0 kept it. Then the owner's marks touch every restored record that
// stands but the end (b)'s, and the restored-record window passes. Then the last two marks run again
// in normal running, with both stores current and no loss. The whole case runs again with the
// retired contexts' stored heads keeping Lost, which fan-out reads raw at the leader while its core
// holds them unknown. Pass: the reconcile ends by (c) the first and the last and leaves the other
// four standing, and the restored-record count at the window's close names the end (b) record
// alone; in normal running the mark over the session's own retirement ends by (c) at its first
// check, answered ended on its owner's lane, and the one over absence retirements stands.
func TestMarksVCopy3(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lost bool
	}{
		{name: "stored heads as retired"},
		{name: "stored heads keeping Lost", lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
			r.AwaitMarksOn(t, f)
			const own, endB, live, nobind, absentGen0, ownGen0 = "ses_copy3_own", "ses_copy3_end_b", "ses_copy3_live", "ses_copy3_nobind", "ses_copy3_absent_gen0", "ses_copy3_own_gen0"
			register := func(sid string, n int, binding uint64) *fanouttest.HeadContext {
				c := r.Context(sid, n, binding)
				c.Register()
				r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
				return c
			}
			ownCtx := register(own, 1, 1)
			vcopyPlantRecord(t, r, own, 1, 1)
			vcopyRetired(t, r, ownCtx, false, row.lost)
			vcopyRetired(t, r, register(endB, 1, 1), true, row.lost)
			vcopyPlantRecord(t, r, endB, 1, 1)
			register(live, 1, 1)
			vcopyPlantRecord(t, r, live, 1, 1)
			register(nobind, 1, 0)
			vcopyPlantRecord(t, r, nobind, 1, 1)
			vcopyRetired(t, r, register(absentGen0, 1, 1), true, row.lost)
			register(absentGen0, 2, 0)
			vcopyPlantRecord(t, r, absentGen0, 1, 1)
			vcopyRetired(t, r, register(ownGen0, 1, 1), false, row.lost)
			register(ownGen0, 2, 0)
			vcopyPlantRecord(t, r, ownGen0, 1, 1)
			f.Stop(t)
			for _, bucket := range []string{native.MarksBucket, native.FanoutBucket} {
				identity := id.New()
				fanouttest.Reidentify(t, r.Ops, bucket, identity, "recover-"+identity)
			}
			for _, family := range []struct{ bucket, prefix string }{
				{native.FanoutBucket, native.MarkCopyKeyPrefix},
				{native.FanoutBucket, native.MarkHeldKeyPrefix},
				{native.FanoutBucket, native.AnsweredKeyPrefix},
				{native.MarksBucket, native.HeldKeyPrefix},
			} {
				stream := "KV_" + family.bucket
				listing, err := r.Ops.Leader(stream).ListSubjects(testnats.Context(t), stream, "$KV."+family.bucket+"."+family.prefix+">")
				if err != nil || len(listing.Subjects) != 0 {
					t.Fatalf("when the restore lands %s holds the keys %v of %s*, %v; want none: envoy_fanout starts with no mark of these sessions", family.bucket, listing.Subjects, family.prefix, err)
				}
			}

			f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
			r.AwaitMarksOn(t, f)
			// The reconcile settles every session before it puts marks-reconciled, and the end step's
			// own end (c) waits for that put, so an end (c) written after it is not the reconcile's.
			_, reconciledAt, _ := vcopyReconciled(t, r)
			for _, sid := range []string{own, ownGen0} {
				vcopyEndCAnswered(t, r, "after both identities changed", sid, 1)
				if written := vcopyRecordMessage(t, r, sid).Time; written.After(reconciledAt) {
					t.Errorf("after both identities changed %s's end (c) was written at %s, after the reconcile put marks-reconciled at %s; want the reconcile to apply it",
						sid, written.Format(time.RFC3339Nano), reconciledAt.Format(time.RFC3339Nano))
				}
			}
			standing := []string{endB, live, nobind, absentGen0}
			for _, when := range []string{"once the reconcile opened the gate", "a quiet span later"} {
				for _, sid := range standing {
					vcopyStands(t, r, when, sid, 1)
				}
				testwait.Span(t, vcopyQuiet, "an end (c) the reconcile wrote would land within this span")
			}
			for _, sid := range standing {
				if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.Ended != nil || got.Restored == "" {
					t.Errorf("after the reconcile %s's copy is %+v (found %t), want its restored standing record's, flagged restored", sid, got, ok)
				}
			}
			for _, sid := range []string{live, nobind, absentGen0} {
				markApplied(t, r, sid, 1, 2)
			}
			window := testwait.Until(t, "partition 0's restored-record window to close", func() (native.MarksRepairPartition, bool) {
				value, ok := fanoutKey(t, r, native.MarksRepairKeyPrefix+"0")
				if !ok {
					return native.MarksRepairPartition{}, false
				}
				w, err := native.DecodeMarksRepairPartition(value)
				return w, err == nil && w.Untouched != nil
			})
			if *window.Untouched != 1 {
				t.Errorf("at its window's close partition 0 counts %d restored records untouched, want 1, the end (b) record %s's: %+v", *window.Untouched, endB, window)
			}
			vcopyStands(t, r, "at the window's close", endB, 1)

			again, kept := "ses_copy3_own_again", "ses_copy3_absent_again"
			vcopyRetired(t, r, register(again, 1, 1), false, row.lost)
			register(again, 2, 0)
			vcopyRetired(t, r, register(kept, 1, 1), true, row.lost)
			register(kept, 2, 0)
			vcopyMarkAnswer(t, r, again, 1, 1)
			vcopyEndCAnswered(t, r, "in normal running", again, 1)
			if answer := vcopyMarkAnswer(t, r, kept, 1, 1); answer.Applied == nil {
				t.Fatalf("in normal running the mark of %s is answered %+v, want applied", kept, answer.MarkAnswer)
			}
			testwait.Span(t, vcopyQuiet, "an end (c) of the mark over absence retirements would land within this span")
			vcopyStands(t, r, "in normal running", kept, 1)
		})
	}
}

// vcopyScrapeEvery is how often a case's scraper reads fan-out's /metrics.
const vcopyScrapeEvery = 500 * time.Millisecond

// vcopyScraper scrapes the fan-out it watches each vcopyScrapeEvery until the test ends, keeping
// each sample of the series it is given; while it watches none it keeps none, as a stopped fan-out
// exports nothing.
type vcopyScraper struct {
	names []string

	mu      sync.Mutex
	f       *Fanout
	samples []Sample
	failed  error
}

// startVcopyScraper starts a scraper of the series names, watching no fan-out yet.
func startVcopyScraper(t *testing.T, names ...string) *vcopyScraper {
	s := &vcopyScraper{names: names}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(vcopyScrapeEvery)
		defer ticker.Stop()
		for {
			s.scrape()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := s.err(); err != nil {
			t.Errorf("the scraper of %v: %v", names, err)
		}
	})
	return s
}

// Watch has the scraper read f from now on; nil for none.
func (s *vcopyScraper) Watch(f *Fanout) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.f = f
}

func (s *vcopyScraper) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// scrape reads the watched fan-out's /metrics once and keeps the samples of the scraper's series.
func (s *vcopyScraper) scrape() {
	s.mu.Lock()
	f := s.f
	s.mu.Unlock()
	if f == nil {
		return
	}
	at := time.Now()
	values, err := f.scrapeValues()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.failed = err
		return
	}
	for key, value := range values {
		for _, name := range s.names {
			if key == name || strings.HasPrefix(key, name+"{") {
				s.samples = append(s.samples, Sample{Series: key, At: at, Value: value})
			}
		}
	}
}

// Before are the samples scraped before at.
func (s *vcopyScraper) Before(at time.Time) []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Sample
	for _, sample := range s.samples {
		if sample.At.Before(at) {
			out = append(out, sample)
		}
	}
	return out
}

// scrapeValues is f's /metrics as Scrape reads it, with an error in place of a failed test, for a
// scraper's own goroutine.
func (f *Fanout) scrapeValues() (map[string]float64, error) {
	recorder := httptest.NewRecorder()
	f.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		return nil, fmt.Errorf("%s's /metrics answered %d", f.Holder, recorder.Code)
	}
	out := map[string]float64{}
	for line := range strings.Lines(recorder.Body.String()) {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return nil, fmt.Errorf("%s's /metrics line %q holds no value: %w", f.Holder, line, err)
		}
		out[fields[0]] = value
	}
	return out, nil
}

// vcopyRule is the rule name of the alert rules file, read through alertrules as the deployment's
// alert policies read it.
func vcopyRule(t *testing.T, name string) alertrules.Rule {
	t.Helper()
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatalf("load the alert rules: %v", err)
	}
	for _, rule := range file.Rules {
		if rule.Name == name {
			return rule
		}
	}
	t.Fatalf("the alert rules hold no rule %s", name)
	return alertrules.Rule{}
}

// vcopyJudge is JudgeRule of rule at hold over samples, failing the test where promtool cannot
// judge it.
func vcopyJudge(t *testing.T, rule alertrules.Rule, hold time.Duration, samples []Sample) bool {
	t.Helper()
	fired, err := JudgeRule(rule, hold, samples)
	if err != nil {
		t.Fatalf("judge %s at for %s over %d samples: %v", rule.Name, hold, len(samples), err)
	}
	return fired
}

// vcopySampleRuns names samples as runs of one series at one value, each with its first and last
// scrape time and its count, for a failure message.
func vcopySampleRuns(samples []Sample) string {
	var b strings.Builder
	for i := 0; i < len(samples); {
		j := i
		for j+1 < len(samples) && samples[j+1].Series == samples[i].Series && samples[j+1].Value == samples[i].Value {
			j++
		}
		fmt.Fprintf(&b, " %s=%v %s..%s (%d)", samples[i].Series, samples[i].Value, samples[i].At.Format("15:04:05.000"), samples[j].At.Format("15:04:05.000"), j-i+1)
		i = j + 1
	}
	return b.String()
}

// marks-v-copy (4): with the restored-record window, and with it envoy_marks_restored_untouched's for,
// at the checks' RestoredWindow, restore a standing record that no owner's mark or end touches,
// through a repair of envoy_session_marks alone, and read the restored-record series; then let the
// owner's mark touch it. The rule is rendered through alertrules with its for at that window and
// judged by JudgeRule over the series scraped from the rig through the run; the production for of
// 60 minutes stays asserted by the rule's own promtool test in //packages/envoy/alerts:test_rules.
// Pass: the series counts the untouched record; the rule fires after its for and not before; and it
// is quiet once an owner's mark touches the record.
func TestMarksVCopy4(t *testing.T) {
	t.Parallel()
	const sid = "ses_copy4_untouched"
	r := StartRig(t, RigOptions{})
	rule, hold := vcopyRule(t, service.RestoredUntouchedSeries), r.Settings.RestoredWindow
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	scraper := startVcopyScraper(t, service.RestoredUntouchedSeries)
	scraper.Watch(f)
	registered(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)

	restoreMarks(t, r, f, backup, fanouttest.RestoreMarksOptions{MarksAlone: true})
	counted := testwait.Until(t, "the restored-record series to count the untouched record", func() (time.Time, bool) {
		return time.Now(), f.Scrape(t)[service.RestoredUntouchedSeries] == 1
	})
	early := counted.Add(hold - 3*time.Second)
	testwait.Until(t, "the series to have counted the record for its for and a scrape more", func() (time.Duration, bool) {
		since := time.Since(counted)
		return since, since > hold+3*time.Second
	})
	if got := f.Scrape(t)[service.RestoredUntouchedSeries]; got != 1 {
		t.Fatalf("the restored-record series reads %v past its for, want the untouched record counted, 1", got)
	}
	if before := scraper.Before(early); vcopyJudge(t, rule, hold, before) {
		t.Errorf("%s fired over the samples before %s, %s after the series counted the record at %s, short of its for %s; samples:%s",
			rule.Name, early.Format(time.RFC3339Nano), early.Sub(counted), counted.Format(time.RFC3339Nano), hold, vcopySampleRuns(before))
	}
	if all := scraper.Before(time.Now()); !vcopyJudge(t, rule, hold, all) {
		t.Errorf("%s did not fire over the samples once the series had counted the record at %s for its for %s; samples:%s",
			rule.Name, counted.Format(time.RFC3339Nano), hold, vcopySampleRuns(all))
	}

	markApplied(t, r, sid, 1, 2)
	testwait.Until(t, "the restored-record series to stop counting the record its owner's mark touched", func() (float64, bool) {
		got := f.Scrape(t)[service.RestoredUntouchedSeries]
		return got, got == 0
	})
	testwait.Span(t, 3*vcopyScrapeEvery, "the scraper takes the series at 0 within this span")
	if all := scraper.Before(time.Now()); vcopyJudge(t, rule, hold, all) {
		t.Errorf("%s still fires once the owner's mark touched the restored record; samples:%s", rule.Name, vcopySampleRuns(all))
	}
}

// vcopyRemovalSlack is how much earlier than its keep a removal may be read: the case reads both
// buckets each poll, and fan-out's timers fire within this of their due time.
const vcopyRemovalSlack = 2 * time.Second

// vcopyEndKeyStands reports whether the end key put at seq still stands in envoy_session_ends, read
// at its leader: fan-out removes an end key by deleting its one message.
func vcopyEndKeyStands(t *testing.T, r *Rig, key string, seq uint64) bool {
	t.Helper()
	stream := "KV_" + native.EndsBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.EndsBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return false
	}
	if err != nil {
		t.Fatalf("read the end key %s at its leader: %v", key, err)
	}
	return msg.Sequence == seq
}

// vcopyRecordMessage is sid's record's last message in envoy_session_marks, read at its leader.
func vcopyRecordMessage(t *testing.T, r *Rig, sid string) bus.SubjectMessage {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	if err != nil {
		t.Fatalf("read the record of %s at its leader: %v", sid, err)
	}
	return msg
}

// vcopyAnswered is the answered key of the rig owner's end key of sid, false for none.
func vcopyAnswered(t *testing.T, r *Rig, sid string, op bool) (native.EndAnswered, bool) {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, op)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	value, ok := fanoutKey(t, r, native.AnsweredKeyPrefix+strings.TrimPrefix(key, native.EndKeyPrefix))
	if !ok {
		return native.EndAnswered{}, false
	}
	a, err := native.DecodeEndAnswered(value)
	if err != nil {
		t.Fatalf("decode the answered key of %s: %v", key, err)
	}
	return a, true
}

// vcopyRemoval is one ended record the case reads until it goes: its end key's put, none for an
// end (c) or (m), and when each removal was first read.
type vcopyRemoval struct {
	sid, endCase string
	key          string
	keySeq       uint64
	answeredAt   time.Time
	endedAt      time.Time
	keyGone      time.Time
	recordGone   time.Time
	tombstone    *native.MarkTombstone
}

// vcopyRetireAtRequest commits c's retirement as catch-up does at fan-out's retirement request of it,
// once fan-out has stored that request: retired, with the request's term and revision.
func vcopyRetireAtRequest(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	req := testwait.Until(t, "fan-out's retirement request of "+c.SID+"/"+c.Ctx, func() (listenerwire.CatchupOwnerRetirementRequest, bool) {
		for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(0)) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
			if err != nil {
				t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
			}
			if req.SessionID == c.SID && req.ContextID == c.Ctx {
				return req, true
			}
		}
		return listenerwire.CatchupOwnerRetirementRequest{}, false
	})
	var change [16]byte
	if _, err := rand.Read(change[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	head := c.Head()
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: req.Term, Revision: req.Revision}
	head.Change = listenerwire.CatchupHeadChange{ID: hex.EncodeToString(change[:]), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	c.Write(head)
}

// vcopyMoveBack ends c's session's mark by (m): the move tool's stand-in sends retire until done, and
// the case stands in for catch-up's retirement at fan-out's request.
func vcopyMoveBack(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	type retired struct {
		replies []native.MoveBackReply
		err     error
	}
	tool := r.Rig.MoveTool(t, 0)
	done := make(chan retired, 1)
	go func() {
		replies, err := tool.Retire(testnats.Context(t), c.SID, "run-"+c.SID)
		done <- retired{replies, err}
	}()
	vcopyRetireAtRequest(t, r, c)
	if got := testwait.Receive(t, "the move tool's retire of "+c.SID+" to answer done", done); got.err != nil {
		t.Fatalf("the move tool's retire of %s answered %+v, %v; want done", c.SID, got.replies, got.err)
	}
}

// vcopyLeastRewake is the least re-wake interval V17 sets for (5) and (7), also in their scaled
// runs: a fence put again only once each re-wake interval lands more than a minute after the raise,
// and an end key's removal is checked against a keep longer than that interval, only where the
// interval passes a minute.
const vcopyLeastRewake = 3 * time.Minute

// vcopyLateAck is how long (5) holds back the acknowledgement of fan-out's first end answer, so the
// answer, from which the end key's keep counts, comes after the write that ended the record, from
// which the record's own clock counts.
const vcopyLateAck = 3 * time.Second

// marks-v-copy (5): with EndKeyKeep and ENVOY_NOTIFICATIONS' age at the checks' settings, EndKeyKeep
// longer than the re-wake interval of at least three minutes (vcopyLeastRewake), put an end key while
// fan-out is stopped, start fan-out a third of a re-wake interval after the write, its first end
// answer's acknowledgement held back vcopyLateAck at its proxy, so its answer comes late, after the
// end key's write and after the write that ended the record, and read the end key and the record
// until both go; end other marks by (a), (c) and (m), and read both buckets until each keep has
// passed; after each (c) and (m) record goes, read its tombstone in markcopy.<sid> at the leader.
// Pass: each end key goes within a minute of EndKeyKeep after fan-out's answer, not after its write;
// each record an end (a) ended goes once its end key has gone and not before EndKeyKeep after the
// stored time of the write that ended it; the (c) and (m) records go a stream's age after fan-out
// wrote the end, none earlier, and the tombstone each delete writes holds that record's own case, c
// or m, and its N.
func TestMarksVCopy5(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	s := r.Settings
	rewake := max(s.ReWake, vcopyLeastRewake)
	options := func(holder string) service.Options {
		opts := r.FanoutOptions(holder)
		opts.Marks.RewakeInterval = rewake
		return opts
	}
	f := r.StartFanout(t, 0, options("fanout-a"))
	r.AwaitMarksOn(t, f)
	const late, ownerEnd, retired, moved = "ses_copy5_late", "ses_copy5_a", "ses_copy5_c", "ses_copy5_m"
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{late, ownerEnd, retired, moved} {
		contexts[sid] = registered(t, r, sid)
		markApplied(t, r, sid, 1, 1)
	}
	ctx := testnats.Context(t)
	f.Stop(t)

	put, err := r.Owner.End(ctx, late, native.MarkEndCaseA, 1, 1)
	if err != nil {
		t.Fatalf("the owner's end of %s while fan-out is stopped: %v", late, err)
	}
	written := time.Now()
	testwait.Span(t, rewake/3, "fan-out starts this long after the end key's write, so its answer comes late")
	var slow *testnats.LostAnswers
	f = r.StartFanout(t, 0, options("fanout-b"), func(p *testnats.Proxy) {
		slow = p.SlowAnswers(native.OwnerWakePrefix+nativeaccounts.RigOwner, native.LaneKindEndAnswer, 1, vcopyLateAck)
	})
	r.AwaitMarksOn(t, f)
	testwait.Receive(t, "the late end's answer acknowledged "+vcopyLateAck.String()+" late", slow.Lost())
	putA, err := r.Owner.End(ctx, ownerEnd, native.MarkEndCaseA, 1, 1)
	if err != nil {
		t.Fatalf("the owner's end of %s: %v", ownerEnd, err)
	}
	contexts[retired].Retire()
	vcopyMoveBack(t, r, contexts[moved])

	removals := []*vcopyRemoval{
		{sid: late, endCase: native.MarkEndCaseA, keySeq: put.Seq},
		{sid: ownerEnd, endCase: native.MarkEndCaseA, keySeq: putA.Seq},
		{sid: retired, endCase: native.MarkEndCaseC},
		{sid: moved, endCase: native.MarkEndCaseM},
	}
	for _, m := range removals {
		awaitRecord(t, r, "the end ("+m.endCase+") of "+m.sid, m.sid, endedBy(m.endCase, 1))
		m.endedAt = vcopyRecordMessage(t, r, m.sid).Time
		if m.keySeq == 0 {
			continue
		}
		key, err := native.MarkEndKey(nativeaccounts.RigOwner, m.sid, false)
		if err != nil {
			t.Fatalf("the end key of %s: %v", m.sid, err)
		}
		m.key = key
		answered := testwait.Until(t, "fan-out's answered key of "+m.sid+"'s end", func() (native.EndAnswered, bool) { return vcopyAnswered(t, r, m.sid, false) })
		m.answeredAt = answered.AnsweredAt
	}
	if late := removals[0]; late.answeredAt.Sub(written) < rewake/3 {
		t.Fatalf("the end key of %s written at %s is answered at %s, want its answer to come late, past the start %s after the write", late.sid, written.Format(time.RFC3339Nano), late.answeredAt.Format(time.RFC3339Nano), rewake/3)
	}

	vcopyAwaitRemovals(t, r, removals)
	for _, m := range removals {
		if m.keySeq != 0 {
			due := m.answeredAt.Add(s.EndKeyKeep)
			if m.keyGone.Before(due.Add(-vcopyRemovalSlack)) || m.keyGone.After(due.Add(time.Minute)) {
				t.Errorf("%s's end key went at %s, want within a minute of EndKeyKeep %s after fan-out's answer at %s, at %s", m.sid, m.keyGone.Format(time.RFC3339Nano), s.EndKeyKeep, m.answeredAt.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
			}
			if due := m.endedAt.Add(s.EndKeyKeep); m.recordGone.Before(due.Add(-vcopyRemovalSlack)) {
				t.Errorf("%s's ended record went at %s, before EndKeyKeep %s after the write that ended it at %s", m.sid, m.recordGone.Format(time.RFC3339Nano), s.EndKeyKeep, m.endedAt.Format(time.RFC3339Nano))
			}
			continue
		}
		if due := m.endedAt.Add(s.NotificationsAge); m.recordGone.Before(due.Add(-vcopyRemovalSlack)) {
			t.Errorf("%s's record ended (%s) went at %s, before a stream's age %s after fan-out wrote the end at %s", m.sid, m.endCase, m.recordGone.Format(time.RFC3339Nano), s.NotificationsAge, m.endedAt.Format(time.RFC3339Nano))
		}
		if m.tombstone == nil || m.tombstone.Case != m.endCase || m.tombstone.N != 1 {
			t.Errorf("once %s's record ended (%s) went, its copy read at the leader is the tombstone %+v, want the record's own case %s and N 1", m.sid, m.endCase, m.tombstone, m.endCase)
		}
	}
}

// vcopyLastSeqBefore rewrites a STREAM.INFO answer so its state names seq's value as the stream's
// last sequence, as a leader frozen before the barrier answers it; at 0 it passes the answer on.
func vcopyLastSeqBefore(seq *atomic.Uint64) func(testnats.Answer) testnats.Answer {
	return func(a testnats.Answer) testnats.Answer {
		at := seq.Load()
		var info map[string]json.RawMessage
		if at == 0 || json.Unmarshal(a.Data, &info) != nil {
			return a
		}
		var state map[string]json.RawMessage
		if json.Unmarshal(info["state"], &state) != nil || state == nil {
			return a
		}
		state["last_seq"] = json.RawMessage(strconv.FormatUint(at, 10))
		var err error
		if info["state"], err = json.Marshal(state); err != nil {
			return a
		}
		if data, err := json.Marshal(info); err == nil {
			a.Data = data
		}
		return a
	}
}

// vcopyRecordsUpTo answers each read through proxy of envoy_session_marks' records beside
// fanout-fence as a frozen copy that holds the stream up to seq answers it: sid's record as it
// stands, then an end of batch at seq.
func vcopyRecordsUpTo(t *testing.T, r *Rig, proxy *testnats.Proxy, sid string, seq uint64) *testnats.StreamAnswers {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	subject := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid
	rec := vcopyRecordMessage(t, r, sid)
	header := fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: %d\r\nNats-Time-Stamp: %s\r\n\r\n", stream, subject, rec.Sequence, rec.Time.UTC().Format(time.RFC3339Nano))
	return proxy.StaleStreamAnswers(t, "$JS.API.DIRECT.GET."+stream, native.FanoutFenceKey, testnats.UntilReleased, []testnats.Answer{
		{Header: []byte(header), Data: rec.Data},
		{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", seq))},
	})
}

// vcopyRestoreWakeAt is the stored time of the restore wake on the rig owner's lane naming marks as
// envoy_session_marks' identity, false for none.
func vcopyRestoreWakeAt(t *testing.T, r *Rig, marks string) (time.Time, bool) {
	t.Helper()
	for _, m := range r.Lane(t, nativeaccounts.RigOwner) {
		if w := m.MarksRestored; w != nil && w.Bucket == native.MarksBucket && w.StreamID == marks {
			return m.Time, true
		}
	}
	return time.Time{}, false
}

// vcopyReconciled is marks-reconciled as envoy_fanout's leader holds it, with its stored time; false
// for none.
func vcopyReconciled(t *testing.T, r *Rig) (native.MarksReconciled, time.Time, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+native.MarksReconciledKey)
	if errors.Is(err, bus.ErrNoMessage) {
		return native.MarksReconciled{}, time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read marks-reconciled at envoy_fanout's leader: %v", err)
	}
	rec, err := native.DecodeMarksReconciled(msg.Data)
	if err != nil {
		return native.MarksReconciled{}, time.Time{}, false
	}
	return rec, msg.Time, true
}

// vcopyFenceHeld is how long (6) reads that nothing settles while every answer stays short of the
// fence: many reconcile passes.
const vcopyFenceHeld = 2 * time.Second

// marks-v-copy (6): after a repair of envoy_session_marks, let a frozen fixture leader answer
// fan-out's first reads, through testnats.Proxy, from a point before the barrier: its listings'
// STREAM.INFO names a last sequence before the restore's reconcile-gen put, and its record reads
// come from a copy that holds the stream up to just before that put. Pass: the reconcile waits until
// an answer reaches the fence's F: while every answer is short of it, the reconcile settles nothing,
// no restore wake is stored and marks-reconciled does not name the new identity; once answers reach
// F, the reconcile settles, the restore wake is stored, and marks-reconciled names the new identity,
// written only after the wake.
func TestMarksVCopy6(t *testing.T) {
	t.Parallel()
	const sid = "ses_copy6_fence"
	r := StartRig(t, RigOptions{})
	var armed, settled atomic.Bool
	opts := r.FanoutOptions("fanout-a")
	opts.LagReadHooks.ReconcileSettled = func(s string) {
		if s == sid && armed.Load() {
			settled.Store(true)
		}
	}
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	registered(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	stream := "KV_" + native.MarksBucket

	status, err := r.Ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	var before atomic.Uint64
	before.Store(status.LastSequence)
	frozen := f.Proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", vcopyLastSeqBefore(&before))
	t.Cleanup(frozen.Release)
	listings := f.Proxy.RecordAnswers("$JS.API.STREAM.INFO."+stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix)
	armed.Store(true)
	restore := fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{f.Proxy}, MarksAlone: true})
	marks := r.StreamIdentity(t, stream)
	gen, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey)
	if err != nil {
		t.Fatalf("read the restore's reconcile-gen put: %v", err)
	}
	before.Store(gen.Sequence - 1)
	reads := vcopyRecordsUpTo(t, r, f.Proxy, sid, gen.Sequence-1)
	t.Cleanup(reads.Release)
	lifted := len(listings.Answers())
	restore.Lift()
	testwait.Until(t, "the frozen leader to answer the reconcile's listings from before the barrier, or the reconcile to settle", func() (string, bool) {
		listed := len(listings.Answers()) >= lifted+2
		return fmt.Sprintf("listings answered %t, settled %t", listed, settled.Load()), listed || settled.Load()
	})
	for until := time.Now().Add(vcopyFenceHeld); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if settled.Load() {
			t.Fatalf("while every answer is short of the fence the reconcile settled %s", sid)
		}
		if m, _, ok := vcopyReconciled(t, r); ok && m.MarksStreamID == marks {
			t.Fatalf("while every answer is short of the fence marks-reconciled names the new identity: %+v", m)
		}
		if at, ok := vcopyRestoreWakeAt(t, r, marks); ok {
			t.Fatalf("while every answer is short of the fence the restore wake is stored at %s", at)
		}
	}

	before.Store(0)
	reads.Release()
	r.AwaitMarksOn(t, f)
	if !settled.Load() {
		t.Errorf("once answers reached the fence the reconcile reports %s unsettled", sid)
	}
	wake, ok := vcopyRestoreWakeAt(t, r, marks)
	reconciled, at, found := vcopyReconciled(t, r)
	switch {
	case !ok:
		t.Errorf("the owner's lane holds no restore wake naming envoy_session_marks' new identity %s", marks)
	case !found || reconciled.MarksStreamID != marks || !wake.Before(at):
		t.Errorf("the restore wake is stored at %s, and marks-reconciled reads %+v written at %s (found %t); want it naming %s, written after the wake", wake, reconciled, at, found, marks)
	}
}

// vcopyMarksLimit is envoy_session_marks' test byte limit in the full-bucket cases.
const vcopyMarksLimit = 64 << 10

// vcopyRolesFenceBytes is the most the role service's roles-fence takes of the room: a roles-fence
// that took the whole bucket, about 62 KB, left the owner's requests on its pinned connection through
// testnats.Proxy unanswered for minutes in mm-restore's TestAFullBucketHoldsOnlyThePartitionsMarkWork,
// so filler keys that no fan-out reader takes fill the rest.
const vcopyRolesFenceBytes = 4 << 10

// vcopyFill fills envoy_session_marks to its byte limit as the operator of its account: the role
// service's roles-fence put of up to vcopyRolesFenceBytes, then filler keys of a kilobyte, 64 bytes
// and a byte until the limit refuses one more; it answers the fillers' sequences.
func vcopyFill(t *testing.T, r *Rig, rolesFence bool) []uint64 {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	if rolesFence {
		status, err := r.Ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		if room := min(vcopyMarksLimit-int(status.Bytes)-1<<10, vcopyRolesFenceBytes); room > 0 {
			fanouttest.PutRolesFence(t, r.Ops, room)
		}
	}
	var seqs []uint64
	js := r.Ops.JetStream(stream)
	for n, size := 0, 0; size < 3; size++ {
		for ; ; n++ {
			ack, err := js.Publish(testnats.Context(t), "$KV."+native.MarksBucket+".filler."+strconv.Itoa(n), make([]byte, []int{1 << 10, 64, 1}[size]))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler in %s: %v", native.MarksBucket, err)
				}
				break
			}
			seqs = append(seqs, ack.Sequence)
		}
	}
	return seqs
}

// vcopyFree deletes the fillers at seqs from envoy_session_marks as the operator of its account.
func vcopyFree(t *testing.T, r *Rig, seqs []uint64) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	s, err := r.Ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	for _, seq := range seqs {
		if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", stream, seq, err)
		}
	}
}

// vcopyRaiseLimit raises envoy_session_marks' byte limit sixteenfold, as an operator frees the
// bucket, and answers when.
func vcopyRaiseLimit(t *testing.T, r *Rig) time.Time {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	js := r.Ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := s.CachedInfo().Config
	config.MaxBytes = 16 * vcopyMarksLimit
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("raise %s's byte limit: %v", stream, err)
	}
	return time.Now()
}

// vcopyFence watches the reconcile's fanout-fence puts through the partition's marks store: once
// armed, a put waits for the hold's release, and each refusal for room and the first put that lands
// after arming are noted.
type vcopyFence struct {
	armed atomic.Bool
	hold  *vcopyHold

	mu      sync.Mutex
	refused []time.Time
	landed  time.Time
}

func (f *vcopyFence) note(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var refusal *jetstream.APIError
	switch {
	case errors.As(err, &refusal) && refusal.ErrorCode == 10077:
		f.refused = append(f.refused, time.Now())
	case err == nil && f.armed.Load() && f.landed.IsZero():
		f.landed = time.Now()
	}
}

// refusals is how many fence puts were refused for room, and when the fence landed, zero before.
func (f *vcopyFence) refusals() (int, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refused), f.landed
}

// vcopyFenceStore is a partition's marks store whose fence puts f watches.
type vcopyFenceStore struct {
	scan.MarkStore
	f *vcopyFence
}

func (s vcopyFenceStore) PutFence(ctx context.Context) (uint64, error) {
	if s.f.armed.Load() {
		s.f.hold.wait()
	}
	seq, err := s.MarkStore.PutFence(ctx)
	s.f.note(err)
	return seq, err
}

// vcopyRetirementsOf are the contexts of sid that partition 0's retirement requests name.
func vcopyRetirementsOf(t *testing.T, r *Rig, sid string) []string {
	t.Helper()
	var out []string
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(0)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if req.SessionID == sid {
			out = append(out, req.ContextID)
		}
	}
	return out
}

// vcopyFenceHeldSeries is the held-reconcile series of partition 0's fence step.
const vcopyFenceHeldSeries = service.ReconcileHeldSeries + `{partition="0",step="fence",key=""}`

// marks-v-copy (7): mark one session after a backup was taken; restore envoy_session_marks from that
// backup under a test byte limit; once the restore's own reconcile-gen put has landed under its
// writer hold, fill the bucket to its limit with a stand-in put of the role service's roles-fence
// (fanouttest.PutRolesFence), which no fan-out reader takes, and filler keys, so that the
// reconcile's fence put is refused. While it is refused, keep the session marked after the backup
// without presence past fan-out's absence bound, mark a second session, end a third session's mark,
// and store copies for marked and unmarked sessions above those sources; then raise the limit right
// after a refused fence put, with the re-wake interval at least three minutes (vcopyLeastRewake),
// also in the scaled run. The reconcile's fence put is held from the restore until the bucket is
// full, since a put the writer hold drops draws no answer until its request bound. Pass: copying
// goes on for every session while the fence put is refused; the second session's mark is answered
// refused: full; the session marked after the backup keeps its contexts until the raise and its
// record is written forward after it; the held-reconcile series reads 1; the fence put lands within
// a minute of the raise, after which the reconcile finishes, the gate opens and the held end applies.
func TestMarksVCopy7(t *testing.T) {
	t.Parallel()
	const after, second, third, unmarked = "ses_copy7_after", "ses_copy7_second", "ses_copy7_third", "ses_copy7_unmarked"
	r := StartRig(t, RigOptions{MarksMaxBytes: vcopyMarksLimit})
	s := r.Settings
	fence := &vcopyFence{hold: newVcopyHold(t)}
	defer fence.hold.Release()
	opts := r.FanoutOptions("fanout-a")
	opts.Marks.RewakeInterval = max(s.ReWake, vcopyLeastRewake)
	opts.LagReadHooks.MarkStore = func(_ uint32, ms scan.MarkStore) scan.MarkStore { return vcopyFenceStore{MarkStore: ms, f: fence} }
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{third, unmarked, second} {
		contexts[sid] = registered(t, r, sid)
	}
	markApplied(t, r, third, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	contexts[after] = registered(t, r, after)
	markApplied(t, r, after, 1, 1)

	fence.armed.Store(true)
	fanouttest.RestoreMarks(t, r.Ops, backup, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{f.Proxy}, MarksAlone: true}).Lift()
	marks := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	vcopyFill(t, r, true)
	filled := time.Now()
	fence.hold.Release()
	testwait.Until(t, "the held-reconcile series to read the refused fence put", func() (float64, bool) {
		got := f.Scrape(t)[vcopyFenceHeldSeries]
		return got, got == 1
	})

	refusedID, _ := r.Mark(t, second, 1, 1)
	if answer := r.AwaitAnswer(t, second, refusedID); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Errorf("the second session's mark while the fence put is refused is answered %+v, want refused: full", answer.MarkAnswer)
	}
	if _, err := r.Owner.End(ctx, third, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", third, err)
	}
	for _, sid := range []string{after, third, unmarked} {
		mail := vcopyMail(t, r, sid, "while the fence put is refused")
		r.AwaitItems(t, "copying while the fence put is refused", contexts[sid], native.MarkerRegistration, CopyOf(mail))
		testwait.Until(t, "partition 0's checkpoint to pass "+sid+"'s mail while the fence put is refused", func() (uint64, bool) {
			got := r.Checkpoint(t, 0)
			return got, got >= mail
		})
	}
	testwait.Until(t, "the session marked after the backup to stand without presence past the absence bound", func() (time.Duration, bool) {
		left := time.Until(filled.Add(s.AbsenceBound + s.HandBackReap))
		return left, left <= 0
	})
	if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, third); len(answers) != 0 {
		t.Errorf("while the fence put is refused the end of %s is answered %+v, want it held", third, answers)
	}
	vcopyStands(t, r, "while the fence put is refused", third, 1)
	if rec, ok := r.Record(t, after); ok {
		t.Errorf("while the fence put is refused %s's record reads %+v, want none: the backup holds none and nothing writes it forward yet", after, rec)
	}
	if value, kept := r.Kept(t, contexts[after]); !kept {
		t.Errorf("while the fence put is refused, past the absence bound, %s's context reads %+v, want it kept", after, value)
	}
	if got := f.Scrape(t)[vcopyFenceHeldSeries]; got != 1 {
		t.Errorf("while the fence put is refused the held-reconcile series reads %v, want 1", got)
	}
	if m, _, ok := vcopyReconciled(t, r); ok && m.MarksStreamID == marks {
		t.Fatalf("while the fence put is refused marks-reconciled names the new identity: %+v", m)
	}

	refused, _ := fence.refusals()
	testwait.Until(t, "a refused fence put", func() (int, bool) {
		n, _ := fence.refusals()
		return n, n > refused
	})
	raised := vcopyRaiseLimit(t, r)
	landed := testwait.Until(t, "the fence put to land once the limit is raised", func() (time.Time, bool) {
		_, at := fence.refusals()
		return at, !at.IsZero()
	})
	if took := landed.Sub(raised); took > time.Minute {
		t.Errorf("the fence put landed %s after the raise, want within a minute", took)
	}
	r.AwaitMarksOn(t, f)
	awaitRecord(t, r, "the held end of "+third+" to apply once the gate opens", third, endedBy(native.MarkEndCaseA, 1))
	testwait.Until(t, "the held end of "+third+" to be answered", func() ([]LaneEnd, bool) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, third)
		return answers, len(answers) > 0 && answers[0].Ended != nil && answers[0].Ended.Case == native.MarkEndCaseA
	})
	awaitRecord(t, r, "the record of the session marked after the backup to be written forward", after, func(rec native.MarkRecord, ok bool) bool { return ok && rec.N == 1 && rec.Ended == nil })
	if written := vcopyRecordMessage(t, r, after).Time; written.Before(raised) {
		t.Errorf("%s's record was written forward at %s, before the raise at %s", after, written, raised)
	}
	if requested := vcopyRetirementsOf(t, r, after); len(requested) != 0 {
		t.Errorf("fan-out requested the retirement of %s's contexts %v, want none", after, requested)
	}
	if value, kept := r.Kept(t, contexts[after]); !kept {
		t.Errorf("after the raise %s's context reads %+v, want it kept", after, value)
	}
	if got := f.Scrape(t)[vcopyFenceHeldSeries]; got != 0 {
		t.Errorf("once the reconcile finished the held-reconcile series reads %v, want 0", got)
	}
}

// vcopyRefused fails the test unless sid's mark under id is answered refused: full.
func vcopyRefused(t *testing.T, r *Rig, what, sid, id string) {
	t.Helper()
	if answer := r.AwaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Errorf("%s: the mark of %s under %s is answered %+v, want refused: full", what, sid, id, answer.MarkAnswer)
	}
}

// vcopyNeverLands is how long (8) reads that a refused write does not land once room frees: many of
// the background retries a forward write takes, each a few seconds apart at most.
const vcopyNeverLands = 5 * time.Second

// marks-v-copy (8): with the bucket full, let a create over an older tombstone, of a record an end (a)
// ended, be refused, crash fan-out before its write-back (fanouttest.MarkHooks.HoldBeforeWriteBack),
// restart it with the create's replay held until the start's reconcile has settled the session, then
// let the owner retry the same N and let a late mark of the older binding arrive; the same with a
// raise refused over a standing record, crashed before its write-back; then free room and read that
// neither refused write lands. Pass: the older tombstone stands again with its binding and N, no
// tombstone stands for the refused create, the retry is answered refused, and the late mark is
// answered ended with case a and the older tombstone's N; with the raise the copy reads as the
// record and the raise never lands.
func TestMarksVCopy8(t *testing.T) {
	t.Parallel()
	const created, raised = "ses_copy8_create", "ses_copy8_raise"
	r := StartRig(t, RigOptions{MarksMaxBytes: vcopyMarksLimit})
	opts, hooks := vcopyOptions(r, "fanout-a")
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	createCtx := r.Context(created, 1, 2)
	createCtx.Register()
	r.AwaitItems(t, "the registration", createCtx, native.MarkerRegistration)
	registered(t, r, raised)
	markApplied(t, r, raised, 1, 1)
	standing, ok := r.Record(t, raised)
	if !ok {
		t.Fatalf("%s's record reads none once its mark applied", raised)
	}
	older := vcopyTombstone(t, r, 1, 3, 4)
	vcopyPutCopy(t, r, created, native.MarkCopy{Tombstone: &older})
	filler := vcopyFill(t, r, false)

	backCreate, backRaise := hooks.HoldBeforeWriteBack(created), hooks.HoldBeforeWriteBack(raised)
	t.Cleanup(backCreate.Release)
	t.Cleanup(backRaise.Release)
	createID, createP := r.Mark(t, created, 2, 1)
	raiseID, raiseP := r.Mark(t, raised, 1, 2)
	testwait.Receive(t, "the refused create's write-back to be held", backCreate.Held())
	testwait.Receive(t, "the refused raise's write-back to be held", backRaise.Held())
	if got, ok := vcopyCopy(t, r, created); !ok || got.Record == nil || got.Record.BindingGeneration != 2 || got.Prior == nil || !sameTombstone(*got.Prior, older) {
		t.Fatalf("before the write-back %s's copy is %+v (found %t), want the create of binding 2 with the older tombstone as its prior", created, got, ok)
	}
	if got, ok := vcopyCopy(t, r, raised); !ok || got.Record == nil || got.Record.N != 2 {
		t.Fatalf("before the write-back %s's copy is %+v (found %t), want the raise of N 2", raised, got, ok)
	}
	vcopyCrash(t, f, backCreate.Release, backRaise.Release)
	for sid, p := range map[string]uint64{created: createP, raised: raiseP} {
		if got := r.Checkpoint(t, 0); got >= p {
			t.Fatalf("after the crash partition 0's checkpoint is at %d, past %s's refused mark at %d", got, sid, p)
		}
	}

	replay := newVcopyHold(t)
	defer replay.Release()
	settledCreate, settledRaise := newVcopySignal(created), newVcopySignal(raised)
	restart := r.FanoutOptions("fanout-a")
	restart.LagReadHooks.BeforeMarkDecision = func(s string) {
		if s == created || s == raised {
			replay.wait()
		}
	}
	restart.LagReadHooks.ReconcileSettled = func(s string) {
		settledCreate.see(s)
		settledRaise.see(s)
	}
	r.StartFanout(t, 0, restart)
	testwait.Receive(t, "the restart's reconcile to settle "+created, settledCreate.seen)
	testwait.Receive(t, "the restart's reconcile to settle "+raised, settledRaise.seen)
	if got, ok := vcopyCopy(t, r, created); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil {
		t.Errorf("after the restart %s's copy is %+v (found %t), want the older tombstone standing again with its binding 1 and N 3 at its own version", created, got, ok)
	}
	if got, ok := vcopyCopy(t, r, raised); !ok || got.Record == nil || got.Record.N != standing.N || got.Record.Version != standing.Version {
		t.Errorf("after the restart %s's copy is %+v (found %t), want it to read as the record %+v", raised, got, ok, standing)
	}
	replay.Release()
	vcopyRefused(t, r, "the refused create's replay", created, createID)
	vcopyRefused(t, r, "the refused raise's replay", raised, raiseID)
	retry, _ := r.Mark(t, created, 2, 1)
	vcopyRefused(t, r, "the owner's retry of the refused create", created, retry)
	retryRaise, _ := r.Mark(t, raised, 1, 2)
	vcopyRefused(t, r, "the owner's retry of the refused raise", raised, retryRaise)
	late, _ := r.Mark(t, created, 1, 2)
	if answer := r.AwaitAnswer(t, created, late); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != older.N {
		t.Errorf("the late mark of the older binding is answered %+v, want ended with case a and the older tombstone's N %d", answer.MarkAnswer, older.N)
	}
	if got, ok := vcopyCopy(t, r, created); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) {
		t.Errorf("after the retry and the late mark %s's copy is %+v (found %t), want the older tombstone alone, no tombstone of the refused create", created, got, ok)
	}

	vcopyFree(t, r, filler)
	testwait.Span(t, vcopyNeverLands, "a refused write fan-out kept would land within this span once room frees")
	if rec, ok := r.Record(t, created); ok {
		t.Errorf("once room freed %s's record reads %+v, want none: the refused create never lands", created, rec)
	}
	if rec, ok := r.Record(t, raised); !ok || rec.N != standing.N || rec.Ended != nil {
		t.Errorf("once room freed %s's record reads %+v (present %t), want the standing record of N %d: the raise never lands", raised, rec, ok, standing.N)
	}
	if got, ok := vcopyCopy(t, r, raised); !ok || got.Record == nil || got.Record.N != standing.N {
		t.Errorf("once room freed %s's copy is %+v (found %t), want it to read as the record of N %d", raised, got, ok, standing.N)
	}
}

// vcopyAwaitRemovals reads both buckets until each end key and each ended record of removals has
// gone, noting when each was first read gone and each deleted record's tombstone, and fails the
// test where a record goes while its end key stands.
func vcopyAwaitRemovals(t *testing.T, r *Rig, removals []*vcopyRemoval) {
	t.Helper()
	testwait.Until(t, "each end key and each ended record to go", func() (string, bool) {
		var waiting []string
		for _, m := range removals {
			now := time.Now()
			if m.keySeq != 0 && m.keyGone.IsZero() {
				if !vcopyEndKeyStands(t, r, m.key, m.keySeq) {
					m.keyGone = now
				} else {
					waiting = append(waiting, m.sid+"'s end key")
				}
			}
			if !m.recordGone.IsZero() {
				continue
			}
			if _, ok := r.Record(t, m.sid); ok {
				waiting = append(waiting, m.sid+"'s record")
				continue
			}
			m.recordGone = now
			if m.keySeq != 0 && m.keyGone.IsZero() {
				t.Fatalf("%s's ended record went at %s while its end key at %d stands", m.sid, now.Format(time.RFC3339Nano), m.keySeq)
			}
			if c, ok := vcopyCopy(t, r, m.sid); ok && c.Tombstone != nil {
				m.tombstone = c.Tombstone
			}
		}
		return strings.Join(waiting, ", "), len(waiting) == 0
	})
}

// vcopyMarksKeySeq is key's last sequence in bucket, read at its leader; 0 for none.
func vcopyMarksKeySeq(t *testing.T, r *Rig, bucket, key string) uint64 {
	t.Helper()
	stream := "KV_" + bucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+bucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read %s of %s at its leader: %v", key, bucket, err)
	}
	return msg.Sequence
}

// vcopyReconcileWrites are the last sequences of the keys a reconcile under a new identity writes:
// fanout-fence and reconcile-gen in envoy_session_marks and marks-reconciled in envoy_fanout.
func vcopyReconcileWrites(t *testing.T, r *Rig) [3]uint64 {
	t.Helper()
	return [3]uint64{
		vcopyMarksKeySeq(t, r, native.MarksBucket, native.FanoutFenceKey),
		vcopyMarksKeySeq(t, r, native.MarksBucket, native.ReconcileGenKey),
		vcopyMarksKeySeq(t, r, native.FanoutBucket, native.MarksReconciledKey),
	}
}

// vcopyGateOnFor fails the test unless partition 0's marks gate on f answers On at each read for d.
func vcopyGateOnFor(t *testing.T, f *Fanout, what string, d time.Duration) {
	t.Helper()
	for until := time.Now().Add(d); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		owner := f.Owner(0)
		if owner == nil {
			t.Fatalf("%s: %s runs no partition 0", what, f.Holder)
		}
		if answer := owner.MarksGate().MarksOn(testnats.Context(t)); answer != (scan.On{}) {
			t.Fatalf("%s: partition 0's marks gate answers %T %+v, want On", what, answer, answer)
		}
	}
}

// marks-v-copy (9): restore envoy_session_ends alone from a backup that lacks one end key whose end
// fan-out had applied and one whose end it had not, the latter put while fan-out was stopped, and let
// the owner put its last intents again at the restore wake; beside them an ended record whose end came
// by an operator's .op key, which the restore also lost and no owner puts back. Pass: no gate holds and
// no reconcile runs: the gate answers On, and neither fanout-fence, reconcile-gen nor marks-reconciled
// is written; the restore wake is stored; the owner's re-put applies the end fan-out had not applied;
// each record whose end the owner put again goes at the later of EndKeyKeep after the write that ended
// it and fan-out's delete of that key, none earlier; and the .op record goes within a minute of
// EndKeyKeep after the write that ended it, none earlier.
func TestMarksVCopy9(t *testing.T) {
	t.Parallel()
	const applied, unapplied, operated = "ses_copy9_applied", "ses_copy9_unapplied", "ses_copy9_op"
	r := StartRig(t, RigOptions{})
	s := r.Settings
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	for _, sid := range []string{applied, unapplied, operated} {
		registered(t, r, sid)
		markApplied(t, r, sid, 1, 1)
	}
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.EndsBucket)
	if _, err := r.Owner.End(ctx, applied, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", applied, err)
	}
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s: %v", operated, err)
	}
	awaitRecord(t, r, "the owner's end of "+applied+" to apply", applied, endedBy(native.MarkEndCaseA, 1))
	awaitRecord(t, r, "the operator's end of "+operated+" to apply", operated, endedBy(native.MarkEndCaseB, 2))
	opEnded := vcopyRecordMessage(t, r, operated).Time
	f.Stop(t)
	if _, err := r.Owner.End(ctx, unapplied, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s while fan-out is stopped: %v", unapplied, err)
	}
	writes := vcopyReconcileWrites(t, r)
	identity := id.New()
	fanouttest.RestoreBucket(t, r.Ops, native.EndsBucket, backup, 1, identity, "restore-ends-"+identity)
	for _, sid := range []string{applied, unapplied, operated} {
		for _, op := range []bool{false, true} {
			key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, op)
			if err != nil {
				t.Fatalf("the end key of %s: %v", sid, err)
			}
			if seq := vcopyMarksKeySeq(t, r, native.EndsBucket, key); seq != 0 {
				t.Fatalf("the restored envoy_session_ends holds %s at %d, want the backup without it", key, seq)
			}
		}
	}

	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	testwait.Until(t, "the restore wake naming envoy_session_ends' new identity", func() ([]native.MarksRestored, bool) {
		var wakes []native.MarksRestored
		for _, m := range r.Lane(t, nativeaccounts.RigOwner) {
			if w := m.MarksRestored; w != nil {
				wakes = append(wakes, *w)
				if w.Bucket == native.EndsBucket && w.StreamID == identity {
					return wakes, true
				}
			}
		}
		return wakes, false
	})
	awaitRecord(t, r, "the owner's re-put to apply the end fan-out had not applied", unapplied, endedBy(native.MarkEndCaseA, 1))
	vcopyGateOnFor(t, f, "after a new identity of envoy_session_ends alone", vcopyQuiet)
	if got := vcopyReconcileWrites(t, r); got != writes {
		t.Errorf("after a new identity of envoy_session_ends alone fanout-fence, reconcile-gen and marks-reconciled stand at %v, want them unwritten since %v: no reconcile", got, writes)
	}
	if listing, err := r.Ops.Leader("KV_"+native.FanoutBucket).ListSubjects(ctx, "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix+">"); err != nil || len(listing.Subjects) != 0 {
		t.Errorf("after a new identity of envoy_session_ends alone envoy_fanout's markheld keys are %v, %v; want none", listing.Subjects, err)
	}

	removals := []*vcopyRemoval{
		{sid: applied, endCase: native.MarkEndCaseA},
		{sid: unapplied, endCase: native.MarkEndCaseA},
	}
	for _, m := range removals {
		key, err := native.MarkEndKey(nativeaccounts.RigOwner, m.sid, false)
		if err != nil {
			t.Fatalf("the end key of %s: %v", m.sid, err)
		}
		m.key = key
		answered := testwait.Until(t, "fan-out's answer to the owner's re-put of "+m.sid+"'s end", func() (native.EndAnswered, bool) {
			a, ok := vcopyAnswered(t, r, m.sid, false)
			return a, ok && a.EndsStreamID == identity
		})
		m.keySeq, m.answeredAt = answered.EndSeq, answered.AnsweredAt
		m.endedAt = vcopyRecordMessage(t, r, m.sid).Time
	}
	opRemoval := &vcopyRemoval{sid: operated, endCase: native.MarkEndCaseB, endedAt: opEnded}
	vcopyAwaitRemovals(t, r, append(removals, opRemoval))
	for _, m := range removals {
		due := m.endedAt.Add(s.EndKeyKeep)
		if keyDue := m.answeredAt.Add(s.EndKeyKeep); keyDue.After(due) {
			due = keyDue
		}
		if m.recordGone.Before(due.Add(-vcopyRemovalSlack)) {
			t.Errorf("%s's record went at %s, before the later of EndKeyKeep after the write that ended it at %s and its re-put key's delete, due at %s", m.sid, m.recordGone.Format(time.RFC3339Nano), m.endedAt.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
		}
	}
	due := opEnded.Add(s.EndKeyKeep)
	if opRemoval.recordGone.Before(due.Add(-vcopyRemovalSlack)) {
		t.Errorf("the .op record of %s went at %s, before EndKeyKeep %s after the write that ended it at %s: it must stand until %s", operated, opRemoval.recordGone.Format(time.RFC3339Nano), s.EndKeyKeep, opEnded.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	}
	if opRemoval.recordGone.After(due.Add(time.Minute)) {
		t.Errorf("the .op record of %s went at %s, more than a minute after EndKeyKeep %s after the write that ended it at %s", operated, opRemoval.recordGone.Format(time.RFC3339Nano), s.EndKeyKeep, opEnded.Format(time.RFC3339Nano))
	}
}

// marks-v-copy (10): with the bucket full, hold fan-out (fanouttest.MarkHooks.HoldBeforeWriteBack)
// between a refused create's copy over an older tombstone, of a record an end (a) ended, and its
// write-back, back up envoy_fanout there, and release it; let the owner end that N by (a); free room;
// stop fan-out and restore envoy_fanout alone from that backup; after marks-reconciled, publish that
// mark again with the same N and a new publication_id in its body and its Nats-Msg-Id, as the owner's
// retry of the same N does, and let the older binding's late mark arrive. Pass: the copy reads its
// prior again, no record stands for the refused create, the republished mark of that N is answered
// ended while its owner's end (a) for it stands, and the older binding's late mark is answered ended
// with case a and its tombstone's N.
func TestMarksVCopy10(t *testing.T) {
	t.Parallel()
	const sid = "ses_copy10_refused"
	r := StartRig(t, RigOptions{MarksMaxBytes: vcopyMarksLimit})
	opts, hooks := vcopyOptions(r, "fanout-a")
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	c := r.Context(sid, 1, 2)
	c.Register()
	r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	older := vcopyTombstone(t, r, 1, 3, 4)
	vcopyPutCopy(t, r, sid, native.MarkCopy{Tombstone: &older})
	filler := vcopyFill(t, r, false)

	back := hooks.HoldBeforeWriteBack(sid)
	t.Cleanup(back.Release)
	refused, _ := r.Mark(t, sid, 2, 1)
	testwait.Receive(t, "the refused create's write-back to be held", back.Held())
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.BindingGeneration != 2 || got.Prior == nil || !sameTombstone(*got.Prior, older) {
		t.Fatalf("before the write-back the copy is %+v (found %t), want the create of binding 2 with the older tombstone as its prior", got, ok)
	}
	snap := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	back.Release()
	vcopyRefused(t, r, "the create over the full bucket", sid, refused)
	if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 2, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s at N 1: %v", sid, err)
	}
	vcopyFree(t, r, filler)
	f.Stop(t)
	identity := id.New()
	fanouttest.RestoreBucket(t, r.Ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.BindingGeneration != 2 {
		t.Fatalf("the restored envoy_fanout holds %s's copy %+v (found %t), want the refused create's copy as the backup took it", sid, got, ok)
	}

	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Record != nil || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) {
		t.Errorf("after the restore %s's copy is %+v (found %t), want its prior, the older tombstone, again", sid, got, ok)
	}
	if rec, ok := r.Record(t, sid); ok {
		t.Errorf("after the restore the refused create's record %+v stands, want none", rec)
	}
	again, _ := r.Mark(t, sid, 2, 1)
	if answer := r.AwaitAnswer(t, sid, again); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
		t.Errorf("the republished mark of N 1 is answered %+v, want ended by its owner's end (a) at N 1", answer.MarkAnswer)
	}
	late, _ := r.Mark(t, sid, 1, 2)
	if answer := r.AwaitAnswer(t, sid, late); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != older.N {
		t.Errorf("the older binding's late mark is answered %+v, want ended with case a and its tombstone's N %d", answer.MarkAnswer, older.N)
	}
	if rec, ok := r.Record(t, sid); ok {
		t.Errorf("after the republished and the late mark %s's record reads %+v, want none", sid, rec)
	}
}

// vcopyScrapeBound is the longest (12) lets one scrape of fan-out's /metrics take while the marks-on
// read fails: a healthy scrape on the rig takes milliseconds, and a scrape a failing read holds up is
// a series no scraper reads.
const vcopyScrapeBound = time.Second

// vcopyPlantedHeld are partition 0's held-reconcile samples of its planted_key step that read 1, each
// by its series: the step's own sample, key "", and one for each key the hold names. It fails the test
// where the scrape takes longer than vcopyScrapeBound.
func vcopyPlantedHeld(t *testing.T, f *Fanout) []string {
	t.Helper()
	began := time.Now()
	samples := f.Scrape(t)
	if took := time.Since(began); took > vcopyScrapeBound {
		t.Fatalf("a scrape of %s's /metrics took %s while the marks-on read fails, want within %s", f.Holder, took, vcopyScrapeBound)
	}
	var held []string
	for series, value := range samples {
		if strings.HasPrefix(series, service.ReconcileHeldSeries+`{partition="0",step="planted_key",`) && value == 1 {
			held = append(held, series)
		}
	}
	return held
}

// vcopyNoDecision is how long (12) reads that a mark gets no answer: many times an answer's latency.
const vcopyNoDecision = 3 * time.Second

// marks-v-copy (12): before the first turn-on, with ENVOY_FANOUT_MARKS on and its start guard
// answered, as on a stack that turned the setting on early, and with a mark-family key planted in
// envoy_fanout, make the read of the marks-on object fail (fanouttest.MarksObjectFailing), store
// copies for marked and unmarked sessions, and send a mark; then the same with the setting off.
// Pass: copies and checkpoints go on for every session, the mark gets no decision while the read
// fails, and the hold series reads 1 at planted_key, each scrape answering within vcopyScrapeBound;
// with the setting off the mark is answered refused: off though the read fails, and fan-out creates
// no wake-key to answer it.
func TestMarksVCopy12(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		on   bool
	}{
		{name: "the setting on", on: true},
		{name: "the setting off"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const marked, unmarked, planted = "ses_copy12_marked", "ses_copy12_unmarked", "ses_copy12_planted"
			r := StartRig(t, RigOptions{})
			older := vcopyTombstone(t, r, 1, 1, 2)
			vcopyPutCopy(t, r, planted, native.MarkCopy{Tombstone: &older})
			r.Object.Set(fanouttest.MarksObjectFailing)
			opts := r.FanoutOptions("fanout-a")
			opts.Settings.Marks = row.on
			f := r.StartFanout(t, 0, opts)
			testwait.Until(t, "fan-out to run partition 0", func() (*scan.Partition, bool) {
				p := f.Owner(0)
				return p, p != nil
			})
			if row.on {
				testwait.Until(t, "the start guard to answer", func() (scan.GuardAnswer, bool) {
					a := f.Owner(0).MarkStats().GuardLastAnswer
					return a, a == scan.GuardAnswered
				})
			}
			contexts := map[string]*fanouttest.HeadContext{}
			for _, sid := range []string{marked, unmarked} {
				contexts[sid] = registered(t, r, sid)
			}
			id, p := r.Mark(t, marked, 1, 1)
			for _, sid := range []string{marked, unmarked} {
				mail := vcopyMail(t, r, sid, "while the marks-on read fails")
				r.AwaitItems(t, "copying while the marks-on read fails", contexts[sid], native.MarkerRegistration, CopyOf(mail))
				testwait.Until(t, "partition 0's checkpoint to pass "+sid+"'s mail while the marks-on read fails", func() (uint64, bool) {
					got := r.Checkpoint(t, 0)
					return got, got >= mail
				})
			}
			if !row.on {
				answer := r.AwaitAnswer(t, marked, id)
				if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
					t.Errorf("with the setting off the mark at %d is answered %+v, want refused: off", p, answer.MarkAnswer)
				}
				if _, ok := fanoutKey(t, r, native.WakeKeyKey); ok {
					t.Errorf("with the setting off fan-out created wake-key to answer the mark, want none")
				}
				return
			}
			testwait.Until(t, "the hold series to read 1 at planted_key", func() ([]string, bool) {
				held := vcopyPlantedHeld(t, f)
				return held, len(held) > 0
			})
			for until := time.Now().Add(vcopyNoDecision); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
				if answers := r.AnswersTo(t, marked, id); len(answers) != 0 {
					t.Fatalf("while the marks-on read fails the mark at %d is answered %+v, want no decision", p, answers[0].MarkAnswer)
				}
				if rec, ok := r.Record(t, marked); ok {
					t.Fatalf("while the marks-on read fails %s's record reads %+v, want none", marked, rec)
				}
			}
			if held := vcopyPlantedHeld(t, f); len(held) == 0 {
				t.Errorf("while the marks-on read fails no hold series reads 1 at planted_key")
			}
		})
	}
}

// vcopyEndHeld is how long (13) reads that an end waits while the mark's record write is held.
const vcopyEndHeld = 2 * time.Second

// vcopyReadHold is the longest (13) keeps a put the adapter sent after a leader read on the wire
// while it waits for fan-out to answer the end.
const vcopyReadHold = 30 * time.Second

// marks-v-copy (13): hold a session's mark record write (fanouttest.MarkHooks.HoldRecordWrite), let its
// owner put end (a) of that N while the write is held, then let the write land; then the same with the
// write held past fan-out's acknowledgement timeout (HoldRecordWritePastTheTimeout), any resend held
// behind it on the same connection, and released at fan-out's first resend of that put or after its
// next leader read of the record, whichever comes first. Pass: the end waits until the write lands,
// then applies, and the record reads ended by that end (a), in both runs, its answer ended, never
// against no record.
func TestMarksVCopy13(t *testing.T) {
	t.Parallel()
	const held, timedOut = "ses_copy13_held", "ses_copy13_timed_out"
	r := StartRig(t, RigOptions{})
	opts, hooks := vcopyOptions(r, "fanout-a")
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	for _, sid := range []string{held, timedOut} {
		registered(t, r, sid)
	}
	endAnswer := func(sid string) LaneEnd {
		t.Helper()
		return testwait.Until(t, "the end (a) of "+sid+" to be answered", func() (LaneEnd, bool) {
			answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
			if len(answers) == 0 {
				return LaneEnd{}, false
			}
			return answers[0], true
		})
	}
	// envoy_session_marks keeps one message a key, so the mark's write is read back only through the
	// ended record's version: the mark's create is version 1, and an end applied over it version 2.
	requireEndedByIt := func(what, sid string, answer LaneEnd) {
		t.Helper()
		awaitRecord(t, r, what+": the end (a) of "+sid+" to apply", sid, endedBy(native.MarkEndCaseA, 1))
		if answer.Absent || answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
			t.Errorf("%s: the end (a) of %s is answered %+v, want ended (a) at N 1, not against no record", what, sid, answer.EndAnswer)
		}
		if rec, ok := r.Record(t, sid); !ok || rec.N != 1 || rec.Version != 2 {
			t.Errorf("%s: %s's ended record is %+v (found %t), want version 2: the end applied over the mark's write at N 1", what, sid, rec, ok)
		}
	}

	put := hooks.HoldRecordWrite(held)
	t.Cleanup(put.Release)
	r.Mark(t, held, 1, 1)
	testwait.Receive(t, "the mark's record write to be held", put.Held())
	if _, err := r.Owner.End(ctx, held, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", held, err)
	}
	for until := time.Now().Add(vcopyEndHeld); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, held); len(answers) != 0 {
			t.Fatalf("while the mark's record write is held the end of %s is answered %+v, want it waiting", held, answers[0].EndAnswer)
		}
		if rec, ok := r.Record(t, held); ok {
			t.Fatalf("while the mark's record write is held %s's record reads %+v, want none", held, rec)
		}
	}
	put.Release()
	requireEndedByIt("the write held", held, endAnswer(held))

	// The adapter sends the kept put ahead of fan-out's first resend, or right after any leader read
	// of the record answers, before the read returns. Held at the proxy, a put sent after a read stays
	// in flight until fan-out has acted on what that read showed, as a put still on the wire would.
	past := hooks.HoldRecordWritePastTheTimeout(timedOut)
	wire := f.Proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+timedOut, "")
	t.Cleanup(wire.Drop)
	r.Mark(t, timedOut, 1, 1)
	testwait.Receive(t, "the mark's record write to be kept past its timeout", past.Held())
	if _, err := r.Owner.End(ctx, timedOut, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", timedOut, err)
	}
	testwait.Receive(t, "the kept put to be sent", wire.Held())
	select {
	case <-past.Read():
		for until := time.Now().Add(vcopyReadHold); time.Now().Before(until) && len(r.EndAnswersOf(t, nativeaccounts.RigOwner, timedOut)) == 0; {
			time.Sleep(100 * time.Millisecond)
		}
	case <-time.After(vcopyQuiet):
	}
	wire.Release()
	requireEndedByIt("the write held past its timeout", timedOut, endAnswer(timedOut))
}

// vcopyUndecodable is a value no mark codec decodes, as a backup's snapshot chunk can leave a key.
var vcopyUndecodable = []byte(`{"v":1,"not":"a mark"}`)

// vcopyRawKey is key's last value in bucket, read at its leader; false for none.
func vcopyRawKey(t *testing.T, r *Rig, bucket, key string) ([]byte, bool) {
	t.Helper()
	stream := "KV_" + bucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+bucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s of %s at its leader: %v", key, bucket, err)
	}
	return msg.Data, natsgo.Header(msg.Header).Get("KV-Operation") == ""
}

// vcopyNoAnswerFor fails the test where any of ids is answered within d.
func vcopyNoAnswerFor(t *testing.T, r *Rig, what string, d time.Duration, ids map[string]string) {
	t.Helper()
	for until := time.Now().Add(d); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		for id, sid := range ids {
			if answers := r.AnswersTo(t, sid, id); len(answers) != 0 {
				t.Fatalf("%s: the mark of %s under %s is answered %+v, want no answer", what, sid, id, answers[0].MarkAnswer)
			}
		}
	}
}

// marks-v-copy (14): replace with bytes that do not decode, as a backup's snapshot chunk can, the
// markcopy.<sid> of a marked session; the mark.<sid> and the markcopy.<sid> of a second marked
// session; the mark.<sid> alone of a third marked session, whose copy still decodes; the answered.*
// key of an end fan-out has answered; and marks-reconciled after a reconcile under a new identity of
// envoy_session_marks. Restart fan-out, send a fourth session's mark at once, let the second and third
// sessions' owners retry their N, keep those two sessions without presence past fan-out's absence
// bound, and store copies for all three sessions. Pass: fan-out applies and answers nothing from those
// keys, and copying goes on for every session; the first session's copy is rewritten from its record
// and its mark stands; the second and third sessions are each held in markheld.<sid> and held.<sid>,
// keep their contexts, get no answer to their retries, and the held-session count counts both; the
// end is answered again, and its answered key decodes again after the restart, naming the end key's
// sequence; and mark and end decisions wait until the reconcile has put marks-reconciled again: the
// fourth session's mark, set back under the hold until then, is decided by its owner's retry.
func TestMarksVCopy14(t *testing.T) {
	t.Parallel()
	const copyBad, bothBad, recordBad, answered, later = "ses_copy14_copy", "ses_copy14_both", "ses_copy14_record", "ses_copy14_answered", "ses_copy14_later"
	r := StartRig(t, RigOptions{})
	s := r.Settings
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{copyBad, bothBad, recordBad, answered, later} {
		contexts[sid] = registered(t, r, sid)
	}
	for _, sid := range []string{copyBad, bothBad, recordBad, answered} {
		if answer := vcopyMarkAnswer(t, r, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
		}
	}
	if _, err := r.Owner.End(ctx, answered, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", answered, err)
	}
	testwait.Until(t, "the end of "+answered+" to be answered", func() (int, bool) {
		n := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, answered))
		return n, n == 1
	})
	restoreMarks(t, r, f, fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket), fanouttest.RestoreMarksOptions{MarksAlone: true})
	f.Stop(t)

	answeredKey := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + answered
	for _, plant := range []struct{ bucket, key string }{
		{native.FanoutBucket, native.MarkCopyKeyPrefix + copyBad},
		{native.MarksBucket, native.MarkRecordKeyPrefix + bothBad},
		{native.FanoutBucket, native.MarkCopyKeyPrefix + bothBad},
		{native.MarksBucket, native.MarkRecordKeyPrefix + recordBad},
		{native.FanoutBucket, answeredKey},
		{native.FanoutBucket, native.MarksReconciledKey},
	} {
		vcopyPut(t, r, plant.bucket, plant.key, vcopyUndecodable)
	}
	_, reconciledBefore, _ := vcopyReconciled(t, r)

	restarted := time.Now()
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	laterID, _ := r.Mark(t, later, 1, 1)
	retries := map[string]string{}
	for _, sid := range []string{bothBad, recordBad} {
		id, _ := r.Mark(t, sid, 1, 1)
		retries[id] = sid
	}
	r.AwaitMarksOn(t, f)
	_, reconciledAt, _ := vcopyReconciled(t, r)
	if !reconciledAt.After(reconciledBefore) {
		t.Fatalf("marks-reconciled was last written at %s, want the reconcile to put it again after the restart", reconciledAt)
	}
	for _, answer := range r.AnswersTo(t, later, laterID) {
		if answer.Time.Before(reconciledAt) {
			t.Errorf("the mark sent at the restart is answered %+v at %s, before the reconcile put marks-reconciled again at %s", answer.MarkAnswer, answer.Time, reconciledAt)
		}
	}
	retryID, _ := r.Mark(t, later, 1, 1)
	if answer := r.AwaitAnswer(t, later, retryID); answer.Applied == nil || answer.Time.Before(reconciledAt) {
		t.Errorf("the owner's retry of the mark sent at the restart is answered %+v at %s, want applied, after the reconcile put marks-reconciled again at %s", answer.MarkAnswer, answer.Time, reconciledAt)
	}
	again := testwait.Until(t, "the end of "+answered+" whose answered key does not decode to be answered again", func() (LaneEnd, bool) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, answered)
		if len(answers) < 2 {
			return LaneEnd{}, false
		}
		return answers[1], true
	})
	if again.Time.Before(reconciledAt) {
		t.Errorf("the end of %s is answered again at %s, before the reconcile put marks-reconciled again at %s", answered, again.Time, reconciledAt)
	}
	ownerKey, err := native.MarkEndKey(nativeaccounts.RigOwner, answered, false)
	if err != nil {
		t.Fatalf("the end key of %s: %v", answered, err)
	}
	endsStream := "KV_" + native.EndsBucket
	endPut, err := r.Ops.Leader(endsStream).LastBySubject(ctx, endsStream, "$KV."+native.EndsBucket+"."+ownerKey)
	if err != nil {
		t.Fatalf("read the end key %s at its leader: %v", ownerKey, err)
	}
	testwait.Until(t, "the answered key of "+answered+"'s end to decode again after the restart, naming its end key's sequence", func() (string, bool) {
		value, ok := vcopyRawKey(t, r, native.FanoutBucket, answeredKey)
		if !ok {
			return "absent", false
		}
		a, err := native.DecodeEndAnswered(value)
		if err != nil {
			return fmt.Sprintf("%q does not decode: %v", value, err), false
		}
		return fmt.Sprintf("%+v", a), a.EndSeq == endPut.Sequence
	})

	for _, sid := range []string{copyBad, bothBad, recordBad} {
		mail := vcopyMail(t, r, sid, "after the restart")
		r.AwaitItems(t, "copying after the restart", contexts[sid], native.MarkerRegistration, CopyOf(mail))
	}
	testwait.Until(t, "the first session's copy to be rewritten from its record", func() (native.MarkCopy, bool) {
		value, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkCopyKeyPrefix+copyBad)
		if !ok {
			return native.MarkCopy{}, false
		}
		c, err := native.DecodeMarkCopy(value)
		return c, err == nil && c.Record != nil && c.Record.N == 1 && c.Record.Ended == nil
	})
	vcopyStands(t, r, "after the restart", copyBad, 1)
	for _, sid := range []string{bothBad, recordBad} {
		held := testwait.Until(t, sid+" to be held in markheld.<sid>", func() (native.MarkHeld, bool) {
			value, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkHeldKeyPrefix+sid)
			if !ok {
				return native.MarkHeld{}, false
			}
			h, err := native.DecodeMarkHeld(value)
			return h, err == nil
		})
		testwait.Until(t, sid+" to be held in held.<sid>", func() (bool, bool) {
			_, ok := vcopyRawKey(t, r, native.MarksBucket, native.HeldKeyPrefix+sid)
			return ok, ok
		})
		t.Logf("%s is held in markheld.%s as %+v", sid, sid, held)
	}
	testwait.Until(t, "the held-session count to count both held sessions", func() (int, bool) {
		n := f.Owner(0).MarkStats().Held
		return n, n == 2
	})
	testwait.Until(t, "the held sessions to stand without presence past the absence bound", func() (time.Duration, bool) {
		left := time.Until(restarted.Add(s.AbsenceBound + s.HandBackReap))
		return left, left <= 0
	})
	vcopyNoAnswerFor(t, r, "the held sessions' retries", vcopyQuiet, retries)
	for _, sid := range []string{bothBad, recordBad} {
		if value, kept := r.Kept(t, contexts[sid]); !kept {
			t.Errorf("past the absence bound %s's context reads %+v, want it kept", sid, value)
		}
		if requested := vcopyRetirementsOf(t, r, sid); len(requested) != 0 {
			t.Errorf("fan-out requested the retirement of %s's contexts %v, want none", sid, requested)
		}
		if value, ok := vcopyRawKey(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+sid); !ok || string(value) != string(vcopyUndecodable) {
			t.Errorf("%s's record reads %q (found %t), want it left as it stands", sid, value, ok)
		}
	}
	if value, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkCopyKeyPrefix+bothBad); !ok || string(value) != string(vcopyUndecodable) {
		t.Errorf("%s's copy reads %q (found %t), want it left as it stands", bothBad, value, ok)
	}
	if n := f.Owner(0).MarkStats().Held; n != 2 {
		t.Errorf("the held-session count reads %d, want both held sessions", n)
	}
}

// vcopyPastBound is how many sources (11) stores above a pending mark's source: more than the rig's
// Batch of 16, so the deposed owner's checkpoint passes the source at INFRA-8633's batch bound.
const vcopyPastBound = 20

// vcopyDeposed is partition 0 run by a deposed owner a, its record put of the owner's mark of sid,
// a create expecting revision 0, withheld on the wire after its copy (create).
type vcopyDeposed struct {
	r      *Rig
	a      *Fanout
	sid    string
	c      *fanouttest.HeadContext
	id     string
	p      uint64
	n      uint64
	create *testnats.Withheld
}

// vcopyDeposedCreate runs fan-out a on member 0 with sid's context of binding 1 registered, has
// before prepare the session, and withholds at a's proxy, sent and not yet at the server, a's record
// put of the owner's mark of sid at N n after its copy; with past it stores more sources until a's
// checkpoint passes the mark's source at the batch bound, and otherwise it checks the checkpoint
// stays below it. The put is withheld on the wire, not in the store, since a deposed owner's stop
// ends the context of a put it has not yet sent.
func vcopyDeposedCreate(t *testing.T, r *Rig, sid string, n uint64, past bool, before func()) *vcopyDeposed {
	t.Helper()
	opts, _ := vcopyOptions(r, "fanout-a")
	a := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, a)
	c := registered(t, r, sid)
	if before != nil {
		before()
	}
	create := a.Proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, "")
	t.Cleanup(create.Drop)
	id, p := r.Mark(t, sid, 1, n)
	testwait.Receive(t, "the deposed owner's record put of "+sid+" to be withheld after its copy", create.Held())
	if got, ok := vcopyCopy(t, r, sid); !ok || got.Record == nil || got.Record.N != n || got.Record.PublicationID != id {
		t.Fatalf("with its record put withheld the deposed owner's copy of %s is %+v (found %t), want its mark of N %d", sid, got, ok, n)
	}
	if past {
		for i := range vcopyPastBound {
			vcopyMail(t, r, "ses_copy11_filler", "past the batch bound "+strconv.Itoa(i))
		}
		testwait.Until(t, "the deposed owner's checkpoint to pass the mark's source at the batch bound", func() (uint64, bool) {
			got := r.Checkpoint(t, 0)
			return got, got >= p
		})
	} else {
		vcopyBelowFor(t, r, "while the deposed owner's record put is withheld", p, time.Second)
	}
	return &vcopyDeposed{r: r, a: a, sid: sid, c: c, id: id, p: p, n: n, create: create}
}

// takeOver closes the deposed owner's storage connection, so it stops and loses partition 0 while
// its pinned connection, which carries its held put, stays open, and runs b on member 1, which takes
// the partition over once the deposed owner's liveness lapses.
func (d *vcopyDeposed) takeOver(t *testing.T, opts service.Options) *Fanout {
	t.Helper()
	d.a.conn.Close()
	b := d.r.StartFanout(t, 1, opts)
	testwait.Until(t, b.Holder+" to take partition 0 over", func() (*scan.Partition, bool) {
		p := b.Owner(0)
		return p, p != nil
	})
	return b
}

// landCreate releases the deposed create and waits until its record stands, as it wrote it.
func (d *vcopyDeposed) landCreate(t *testing.T) native.MarkRecord {
	t.Helper()
	d.create.Release()
	return testwait.Until(t, "the deposed create of "+d.sid+" to land", func() (native.MarkRecord, bool) {
		rec, ok := d.r.Record(t, d.sid)
		return rec, ok && rec.N == d.n && rec.PublicationID == d.id
	})
}

// requireRefused releases the deposed create and fails the test where the record of rec's write
// changes within a quiet span: the create, expecting revision 0, is refused.
func (d *vcopyDeposed) requireRefused(t *testing.T, what string) {
	t.Helper()
	before := vcopyRecordMessage(t, d.r, d.sid)
	d.create.Release()
	testwait.Span(t, vcopyQuiet, "the released create would land within this span")
	if after := vcopyRecordMessage(t, d.r, d.sid); after.Sequence != before.Sequence {
		t.Errorf("%s: once released the deposed create landed: %s's record moved from %d to %d", what, d.sid, before.Sequence, after.Sequence)
	}
}

// vcopyEndOf waits for the rig owner's end answer of sid of case endCase, its first.
func vcopyEndOf(t *testing.T, r *Rig, what, sid, endCase string) LaneEnd {
	t.Helper()
	return testwait.Until(t, what, func() (LaneEnd, bool) {
		for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
			if a.Echo.Case == endCase {
				return a, true
			}
		}
		return LaneEnd{}, false
	})
}

// vcopyNotPending fails the test where f's partition 0 still holds sid's view pending on a
// written-back mark, or counts it held.
func vcopyNotPending(t *testing.T, f *Fanout, what, sid string) {
	t.Helper()
	testwait.Until(t, what+": "+sid+"'s view to be pending no more", func() (string, bool) {
		p := f.Owner(0)
		if p == nil {
			return "no owner", false
		}
		_, written := p.MarkPending(sid).(marks.PendingWrittenBack)
		held := p.MarkStats().Held
		return fmt.Sprintf("written-back pending %t, held %d", written, held), !written && held == 0
	})
}

// vcopyEndDelivered is the stream sequence of partition 0's end durable's last delivery.
func vcopyEndDelivered(t *testing.T, r *Rig) uint64 {
	t.Helper()
	ends := "KV_" + native.EndsBucket
	consumer, err := r.Ops.JetStream(ends).Consumer(testnats.Context(t), ends, scan.EndReaderConsumerConfig(0).Durable)
	if err != nil {
		t.Fatalf("read partition 0's end durable: %v", err)
	}
	info, err := consumer.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read partition 0's end durable's info: %v", err)
	}
	return info.Delivered.Stream
}

// vcopyWriteBackLine is the first "marks: write-back pending" line logs holds for sid, each
// attribute by its key; false for none.
func vcopyWriteBackLine(logs *logtest.Recorder, sid string) (map[string]string, bool) {
	for _, r := range logs.Records() {
		if r.Level != slog.LevelWarn || r.Message != "marks: write-back pending" {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if attrs["session"] == sid {
			return attrs, true
		}
	}
	return nil, false
}

// marks-v-copy (11): take a partition over while the deposed owner's create, expecting revision 0, is
// in flight. Runs 1 to 3 hold the new owner's replay at the mark's source
// (scan.MarksHooks.BeforeMarkDecision) until its reconcile has written the copy back, and runs 2 and 3
// hold its end reader (store.EndReaderHooks.BeforePull) until the replay has passed P. Run 1: the
// deposed create lands after the write-back and before the replay. Run 2: the owner's end (a) of that
// N is put before the replay, and the deposed create is held until the replay has passed P. Run 3: as
// run 2, with the new owner's compare-and-set put of the ended record timed out and the first refusal
// of its resend dropped (fanouttest.MarkHooks.DropRecordAnswers(sid, 2)), the deposed create landed
// first. Run 4: the deposed owner's checkpoint passes the mark's source at the batch bound before the
// takeover, so the new owner has no replay; the owner, which never retries that N, puts end (a), and
// the create is released once the end is answered. The held-reconcile runs are as run 4 with the new
// owner's reconcile held before its markcopy.* listing returns, and after it before that session's
// copy, while the owner puts end (a) and the end reader reads it; then the deposed create lands, then
// the reconcile goes on. The fifth runs are as run 4 with the new owner's process restarted after its
// write-back and before the end, once for a create where no copy stood and once for one over an older
// tombstone; the aged-out run is as the fifth with ENVOY_NOTIFICATIONS' age passed after the restart.
// The lost-write runs are as run 4 for a create, a retake of a record an end (a) ended, and a create
// with the new owner's process restarted after its write-back, with the owner kept stopped and the
// deposed write dropped; once envoy_marks_reconcile_held's hour, the checks' ReconcileHeld, has passed,
// judged by JudgeRule over the series scraped from the rig, the operator's stand-in puts the .op end of
// the N, actor UID and binding generation that fan-out's log line names, taken from that line alone.
// Pass: in run 1 the copy equals the record the deposed create wrote and the mark is answered applied
// once; in run 2 the record reads ended by that end (a) and the deposed create is refused; in run 3
// the put is settled lost, the stored end (a) applies to the deposed record, which reads ended by it,
// and the pending view ends; in run 4 the record reads ended by that end (a), the end is answered, the
// view is pending no more and the released create is refused; in the held-reconcile runs the end
// applies only once the reconcile has settled the session and the deposed create's record reads ended
// by it; the fifth runs hold the same after the restart; in the aged-out run the record reads ended by
// that end (a) with the mark's actor, publication id and marked_at; in the lost-write runs the
// held-session count counts the session from the write-back, and in the restart variant again from the
// restarted reconcile, whose log line names that N again, envoy_marks_reconcile_held fires after its
// hour and not before, and the operator's end ends the pending view and is answered, each record
// reading ended by that end at that N with the actor UID and binding generation the line named.
func TestMarksVCopy11(t *testing.T) {
	t.Parallel()

	t.Run("1: the deposed create lands before the replay", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		d := vcopyDeposedCreate(t, r, "ses_copy11_landed", 1, false, nil)
		replay, settled := newVcopyHold(t), newVcopySignal(d.sid)
		defer replay.Release()
		opts := r.FanoutOptions("fanout-b")
		opts.LagReadHooks.BeforeMarkDecision = func(s string) {
			if s == d.sid {
				replay.wait()
			}
		}
		opts.LagReadHooks.ReconcileSettled = settled.see
		d.takeOver(t, opts)
		testwait.Receive(t, "the takeover's reconcile to write the deposed copy back", settled.seen)
		if got, ok := vcopyCopy(t, r, d.sid); !ok || got.Pending == nil || got.Pending.N != 1 || got.Record != nil {
			t.Fatalf("after the takeover's write-back the copy is %+v (found %t), want the deposed create held as pending", got, ok)
		}
		landed := d.landCreate(t)
		got := testwait.Until(t, "the copy to be rewritten from the deposed create's record", func() (native.MarkCopy, bool) {
			got, ok := vcopyCopy(t, r, d.sid)
			return got, ok && got.Record != nil && got.Pending == nil
		})
		if got.Record.Version != landed.Version || got.Record.Term != landed.Term || got.Record.PublicationID != landed.PublicationID {
			t.Errorf("the copy holds %+v, want the record the deposed create wrote, %+v", *got.Record, landed)
		}
		replay.Release()
		vcopyAnsweredOnce(t, r, "the replay of the landed create", d.sid, d.id)
	})

	for _, row := range []struct {
		name    string
		dropped bool
	}{
		{name: "2: the owner's end (a) before the replay"},
		{name: "3: the replay's put timed out and the deposed create landed first", dropped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			d := vcopyDeposedCreate(t, r, "ses_copy11_end_first", 1, false, nil)
			replay, settled, pulls := newVcopyHold(t), newVcopySignal(d.sid), newVcopyHold(t)
			defer replay.Release()
			defer pulls.Release()
			opts, hooks := vcopyOptions(r, "fanout-b")
			opts.Marks.TestHooks.Ends.BeforePull = func(uint32) { pulls.wait() }
			opts.LagReadHooks.BeforeMarkDecision = func(s string) {
				if s == d.sid {
					replay.wait()
				}
			}
			opts.LagReadHooks.ReconcileSettled = settled.see
			var put *fanouttest.Hold
			if row.dropped {
				put = hooks.HoldRecordWrite(d.sid)
				defer put.Release()
				hooks.DropRecordAnswers(d.sid, 2)
			}
			b := d.takeOver(t, opts)
			testwait.Receive(t, "the takeover's reconcile to write the deposed copy back", settled.seen)
			if _, err := r.Owner.End(testnats.Context(t), d.sid, native.MarkEndCaseA, 1, 1); err != nil {
				t.Fatalf("the owner's end (a) of %s: %v", d.sid, err)
			}
			replay.Release()
			if row.dropped {
				testwait.Receive(t, "the new owner's put of the ended record to be held", put.Held())
				d.landCreate(t)
				put.Release()
			}
			testwait.Until(t, "the replay to pass the mark's source", func() (uint64, bool) {
				got := r.Checkpoint(t, 0)
				return got, got >= d.p
			})
			pulls.Release()
			rec := testwait.Until(t, "the record to read ended by the owner's end (a)", func() (native.MarkRecord, bool) {
				rec, ok := r.Record(t, d.sid)
				return rec, ok && rec.Ended != nil
			})
			if rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 || rec.N != 1 || rec.PublicationID != d.id {
				t.Errorf("%s's record reads %+v, want the mark of N 1 under %s ended by the owner's end (a) at N 1", d.sid, rec, d.id)
			}
			vcopyEndOf(t, r, "the owner's end (a) to be answered", d.sid, native.MarkEndCaseA)
			vcopyNotPending(t, b, "once the end applied", d.sid)
			if !row.dropped {
				d.requireRefused(t, "the deposed create held until the replay passed P")
			}
		})
	}

	t.Run("4: past the batch bound, the owner's end (a) before the deposed create lands", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		d := vcopyDeposedCreate(t, r, "ses_copy11_bound", 1, true, nil)
		settled := newVcopySignal(d.sid)
		opts := r.FanoutOptions("fanout-b")
		opts.LagReadHooks.ReconcileSettled = settled.see
		b := d.takeOver(t, opts)
		testwait.Receive(t, "the takeover's reconcile to write the deposed copy back", settled.seen)
		vcopyPendingEndedByOwner(t, r, b, d)
	})

	for _, row := range []struct {
		name    string
		listing bool
	}{
		{name: "held reconcile: before the markcopy listing returns", listing: true},
		{name: "held reconcile: after the listing, before the session's copy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			d := vcopyDeposedCreate(t, r, "ses_copy11_held_reconcile", 1, true, nil)
			hold, settled := newVcopyHold(t), newVcopySignal(d.sid)
			defer hold.Release()
			opts := r.FanoutOptions("fanout-b")
			if row.listing {
				opts.LagReadHooks.BeforeMarkcopyListing = hold.wait
			} else {
				opts.LagReadHooks.BeforeReconcileSession = func(s string) {
					if s == d.sid {
						hold.wait()
					}
				}
			}
			opts.LagReadHooks.ReconcileSettled = settled.see
			b := d.takeOver(t, opts)
			hold.await(t, "the takeover's reconcile to be held")
			put, err := r.Owner.End(testnats.Context(t), d.sid, native.MarkEndCaseA, 1, 1)
			if err != nil {
				t.Fatalf("the owner's end (a) of %s: %v", d.sid, err)
			}
			testwait.Until(t, "the new owner's end reader to read the owner's end", func() (uint64, bool) {
				got := vcopyEndDelivered(t, r)
				return got, got >= put.Seq
			})
			landed := d.landCreate(t)
			testwait.Span(t, vcopyQuiet, "an end applied before the reconcile settled the session would land within this span")
			if rec, ok := r.Record(t, d.sid); !ok || rec.Ended != nil {
				t.Fatalf("while the reconcile is held %s's record reads %+v (present %t), want the deposed create standing: the end waits", d.sid, rec, ok)
			}
			if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, d.sid); len(answers) != 0 {
				t.Fatalf("while the reconcile is held the owner's end is answered %+v, want it waiting", answers[0].EndAnswer)
			}
			hold.Release()
			testwait.Receive(t, "the reconcile to settle "+d.sid, settled.seen)
			rec := testwait.Until(t, "the end (a) to apply to the deposed create's record", func() (native.MarkRecord, bool) {
				rec, ok := r.Record(t, d.sid)
				return rec, ok && rec.Ended != nil
			})
			if rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 || rec.PublicationID != landed.PublicationID || rec.Version <= landed.Version {
				t.Errorf("%s's record reads %+v, want the deposed create's record %+v ended by the owner's end (a) at N 1", d.sid, rec, landed)
			}
			vcopyEndOf(t, r, "the owner's end (a) to be answered", d.sid, native.MarkEndCaseA)
			vcopyNotPending(t, b, "once the end applied", d.sid)
		})
	}

	for _, row := range []struct {
		name    string
		prior   bool
		agedOut bool
	}{
		{name: "5: the new owner restarted, a create where no copy stood"},
		{name: "5: the new owner restarted, a create over an older tombstone", prior: true},
		{name: "aged out: ENVOY_NOTIFICATIONS' age passed after the restart", agedOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			const sid = "ses_copy11_restarted"
			var older native.MarkTombstone
			before := func() {}
			if row.prior {
				older = vcopyTombstone(t, r, 1, 1, 2)
				before = func() { vcopyPutCopy(t, r, sid, native.MarkCopy{Tombstone: &older}) }
			}
			var n uint64 = 1
			if row.prior {
				n = 2
			}
			d := vcopyDeposedCreate(t, r, sid, n, true, before)
			deposed, _ := vcopyCopy(t, r, sid)
			settled := newVcopySignal(sid)
			opts := r.FanoutOptions("fanout-b")
			opts.LagReadHooks.ReconcileSettled = settled.see
			b := d.takeOver(t, opts)
			testwait.Receive(t, "the takeover's reconcile to write the deposed copy back", settled.seen)
			if got, ok := vcopyCopy(t, r, sid); !ok || got.Pending == nil || got.Pending.N != n {
				t.Fatalf("after the takeover's write-back the copy is %+v (found %t), want the deposed create of N %d held as pending", got, ok, n)
			}
			if row.prior {
				if got, _ := vcopyCopy(t, r, sid); got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) {
					t.Fatalf("after the takeover's write-back the copy is %+v, want the older tombstone holding the create as pending", got)
				}
			}
			b.Stop(t)
			restarted := time.Now()
			b = r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
			r.AwaitRuns(t, b, 0)
			testwait.Until(t, "the restarted owner to set the view pending again", func() (marks.Pending, bool) {
				pending := b.Owner(0).MarkPending(sid)
				_, ok := pending.(marks.PendingWrittenBack)
				return pending, ok
			})
			if row.agedOut {
				testwait.Until(t, "ENVOY_NOTIFICATIONS' age to pass after the restart, the mark's source aged out", func() (time.Duration, bool) {
					left := time.Until(restarted.Add(r.Settings.NotificationsAge))
					return left, left <= 0
				})
				testwait.Until(t, "the mark's source to age out of ENVOY_NOTIFICATIONS", func() (int, bool) {
					n := len(r.MarkSources(t, nativeaccounts.RigOwner, sid))
					return n, n == 0
				})
			}
			rec := vcopyPendingEndedByOwner(t, r, b, d)
			if rec.N != n || rec.Actor != deposed.Record.Actor || rec.PublicationID != deposed.Record.PublicationID || !rec.MarkedAt.Equal(deposed.Record.MarkedAt) {
				t.Errorf("%s's record reads %+v, want the deposed mark's N %d, actor %s, publication id %s and marked_at %s", sid, rec, n, deposed.Record.Actor, deposed.Record.PublicationID, deposed.Record.MarkedAt)
			}
		})
	}

	for _, row := range []struct {
		name             string
		retake, restarts bool
	}{
		{name: "lost write: a create"},
		{name: "lost write: a retake of a record an end (a) ended", retake: true},
		{name: "lost write: a create, the new owner restarted after its write-back", restarts: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			const sid = "ses_copy11_lost"
			var n uint64 = 1
			before := func() {}
			if row.retake {
				n = 2
				before = func() {
					markApplied(t, r, sid, 1, 1)
					if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1); err != nil {
						t.Fatalf("the owner's end (a) of %s: %v", sid, err)
					}
					awaitRecord(t, r, "the owner's end (a) of "+sid+" to apply", sid, endedBy(native.MarkEndCaseA, 1))
				}
			}
			d := vcopyDeposedCreate(t, r, sid, n, true, before)
			r.Owner.Stop()
			vcopyCrash(t, d.a, d.create.Drop)
			scraper := startVcopyScraper(t, service.ReconcileHeldSeries, service.HeldSessionsSeries)
			logs := &logtest.Recorder{}
			settled := newVcopySignal(sid)
			opts := r.FanoutOptions("fanout-b")
			opts.Logger = slog.New(logs)
			opts.LagReadHooks.ReconcileSettled = settled.see
			b := r.StartFanout(t, 1, opts)
			scraper.Watch(b)
			testwait.Receive(t, "the takeover's reconcile to write the deposed copy back", settled.seen)
			writtenBack := time.Now()
			testwait.Until(t, "the held-session count to count the written-back session", func() (int, bool) {
				p := b.Owner(0)
				if p == nil {
					return -1, false
				}
				n := p.MarkStats().Held
				return n, n == 1
			})
			line := testwait.Until(t, "fan-out's write-back pending line of "+sid, func() (map[string]string, bool) { return vcopyWriteBackLine(logs, sid) })
			if row.restarts {
				scraper.Watch(nil)
				b.Stop(t)
				logs = &logtest.Recorder{}
				restart := r.FanoutOptions("fanout-b")
				restart.Logger = slog.New(logs)
				b = r.StartFanout(t, 1, restart)
				scraper.Watch(b)
				r.AwaitRuns(t, b, 0)
				testwait.Until(t, "the restarted process's held-session count to count the session again", func() (int, bool) {
					p := b.Owner(0)
					if p == nil {
						return -1, false
					}
					n := p.MarkStats().Held
					return n, n == 1
				})
				again := testwait.Until(t, "the restarted process's write-back pending line of "+sid, func() (map[string]string, bool) { return vcopyWriteBackLine(logs, sid) })
				if again["n"] != line["n"] {
					t.Errorf("the restarted process's line names N %q, want the N %q again", again["n"], line["n"])
				}
				line = again
			}
			hold := r.Settings.ReconcileHeld
			rule := vcopyRule(t, service.ReconcileHeldSeries)
			early := writtenBack.Add(hold - 3*time.Second)
			testwait.Until(t, "envoy_marks_reconcile_held's hour, the checks' ReconcileHeld, to pass since the write-back", func() (time.Duration, bool) {
				left := time.Until(writtenBack.Add(hold + 3*time.Second))
				return left, left <= 0
			})
			if !row.restarts && vcopyJudge(t, rule, hold, scraper.Before(early)) {
				t.Errorf("%s fired over the samples before %s, short of its for %s after the write-back", rule.Name, early.Format(time.RFC3339Nano), hold)
			}
			if !vcopyJudge(t, rule, hold, scraper.Before(time.Now())) {
				t.Errorf("%s did not fire once the session had stood held for its for %s", rule.Name, hold)
			}
			if n := b.Owner(0).MarkStats().Held; n != 1 {
				t.Errorf("past the hold the held-session count reads %d, want the session", n)
			}

			mark, err1 := strconv.ParseUint(line["n"], 10, 64)
			binding, err2 := strconv.ParseUint(line["binding_generation"], 10, 64)
			if err1 != nil || err2 != nil || line["actor"] == "" || line["owner"] == "" {
				t.Fatalf("fan-out's write-back pending line %v names no N, actor, binding generation and owner", line)
			}
			if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(testnats.Context(t), line["owner"], sid, mark, line["actor"], binding); err != nil {
				t.Fatalf("the operator's end of %s at N %d from the line %v: %v", sid, mark, line, err)
			}
			rec := testwait.Until(t, "the operator's end to end the pending view", func() (native.MarkRecord, bool) {
				rec, ok := r.Record(t, sid)
				return rec, ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseB
			})
			if rec.Ended.N != mark || rec.N != n || rec.Actor != line["actor"] || rec.BindingGeneration != binding {
				t.Errorf("%s's record reads %+v, want the mark of N %d ended (b) at N %d with the line's actor %s and binding generation %d", sid, rec, n, mark, line["actor"], binding)
			}
			vcopyEndOf(t, r, "the operator's end to be answered", sid, native.MarkEndCaseB)
			vcopyNotPending(t, b, "once the operator's end applied", sid)
		})
	}
}

// vcopyPendingEndedByOwner has the owner, which never retries the pending N, put end (a) of it over
// b's pending view of the deposed create, and releases the create once the end is answered. The
// record must read ended by that end (a), the view pending no more, and the released create
// refused. It answers the ended record.
func vcopyPendingEndedByOwner(t *testing.T, r *Rig, b *Fanout, d *vcopyDeposed) native.MarkRecord {
	t.Helper()
	testwait.Until(t, "the view of "+d.sid+" to stand pending on the written-back mark", func() (marks.Pending, bool) {
		pending := b.Owner(0).MarkPending(d.sid)
		wb, ok := pending.(marks.PendingWrittenBack)
		return pending, ok && wb.Mark.N == d.n
	})
	if _, err := r.Owner.End(testnats.Context(t), d.sid, native.MarkEndCaseA, 1, d.n); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", d.sid, err)
	}
	answer := vcopyEndOf(t, r, "the owner's end (a) to be answered", d.sid, native.MarkEndCaseA)
	if answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != d.n {
		t.Errorf("the owner's end (a) of %s is answered %+v, want ended (a) at N %d", d.sid, answer.EndAnswer, d.n)
	}
	rec, ok := r.Record(t, d.sid)
	if !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != d.n || rec.N != d.n || rec.PublicationID != d.id {
		t.Errorf("once the end is answered %s's record reads %+v (present %t), want the mark of N %d under %s ended by the owner's end (a)", d.sid, rec, ok, d.n, d.id)
	}
	vcopyNotPending(t, b, "once the end applied", d.sid)
	d.requireRefused(t, "the deposed create released once the end is answered")
	return rec
}
