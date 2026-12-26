//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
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
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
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

// crcQuiet is how long a case reads that something does not happen: a fan-out that would do it does
// so within a pass or two of its loop, each well under a second on the rig.
const crcQuiet = 5 * time.Second

// crcNoneOptions are holder's options with ENVOY_MARKS_ON_OBJECT rendered none, so the marks-on
// object reads absent and no object is read; h's seams set as HookedFanoutOptions sets them.
func crcNoneOptions(t *testing.T, r *Rig, holder string, h CopyHooks) service.Options {
	t.Helper()
	reader, err := marksobject.New(marksobject.SettingNone)
	if err != nil {
		t.Fatalf("the marks-on object's reader of the setting none: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	opts := r.HookedFanoutOptions(holder, h)
	opts.Marks.Object = reader
	return opts
}

// crcLogs records every line opts' replica logs, beside the default logger's output.
func crcLogs(opts *service.Options) *logtest.Recorder {
	rec := &logtest.Recorder{}
	opts.Logger = slog.New(slog.NewMultiHandler(rec, slog.Default().Handler()))
	return rec
}

// crcLoggedRevision is the revision the first line of logs with message msg names for key, false
// where no such line names it.
func crcLoggedRevision(logs *logtest.Recorder, msg, key string) (uint64, bool) {
	for _, rec := range logs.Records() {
		if rec.Message != msg {
			continue
		}
		var k string
		var rev uint64
		var found bool
		rec.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "key":
				k = a.Value.String()
			case "revision":
				rev, found = a.Value.Uint64(), true
			}
			return true
		})
		if k == key && found {
			return rev, true
		}
	}
	return 0, false
}

// crcPlantedLine is partition 0's log line naming a key it takes as planted, with its revision.
const crcPlantedLine = "partition 0 takes a mark key as planted and acts on none of it"

// crcWakeKey is a wake-key value of fresh random bytes with first_wake_owed as owed.
func crcWakeKey(t *testing.T, owed bool) []byte {
	t.Helper()
	v := native.WakeKeyValue{FirstWakeOwed: owed}
	copy(v.Key[:], id.New()+id.New())
	return encoded(t, "a wake-key", v, native.EncodeWakeKeyValue)
}

// crcStanding is a standing record of sid at n of binding, of the rig's owner, as fan-out writes
// one.
func crcStanding(sid string, binding, n uint64) native.MarkRecord {
	return native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: n, PublicationID: strings.Repeat("a", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: "s", Seq: 1},
		MarkedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "f"},
	}
}

// crcTombstone is the tombstone of the rig owner's record of binding at n, ended by endCase.
func crcTombstone(binding, n uint64, endCase string) native.MarkTombstone {
	return native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, Case: endCase, N: n,
		DeletedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 2, Term: native.MarkTerm{Counter: 1, StreamID: "f"},
	}
}

// crcPlanted are the keys f's partition holds at the reconcile's planted_key step, sorted.
func crcPlanted(t *testing.T, f *Fanout, partition uint32) []string {
	t.Helper()
	var keys []string
	for _, s := range f.Series(t, service.ReconcileHeldSeries) {
		if s.Labels["partition"] == listenerwire.PartitionToken(partition) && s.Labels["step"] == "planted_key" && s.Labels["key"] != "" && s.Value == 1 {
			keys = append(keys, s.Labels["key"])
		}
	}
	slices.Sort(keys)
	return keys
}

// crcAwaitPlanted waits until f's partition 0 holds exactly want at the planted_key step.
func crcAwaitPlanted(t *testing.T, f *Fanout, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	testwait.Until(t, what, func() ([]string, bool) {
		got := crcPlanted(t, f, 0)
		return got, slices.Equal(got, want)
	})
}

// crcMarkFamily are envoy_fanout's mark-work keys that hold a value, wake-key, markcopy.*,
// markheld.*, answered.* and the repair counts, each with its revision.
func crcMarkFamily(t *testing.T, r *Rig) map[string]uint64 {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	listing, err := r.Ops.Leader(stream).ListSubjects(testnats.Context(t), stream, "$KV."+native.FanoutBucket+".>")
	if err != nil {
		t.Fatalf("list envoy_fanout at its leader: %v", err)
	}
	out := map[string]uint64{}
	for subject := range listing.Subjects {
		key := strings.TrimPrefix(subject, "$KV."+native.FanoutBucket+".")
		family := key == native.WakeKeyKey || key == native.MarksRepairKey
		for _, prefix := range []string{native.MarkCopyKeyPrefix, native.MarkHeldKeyPrefix, native.AnsweredKeyPrefix, native.MarksRepairKeyPrefix} {
			family = family || strings.HasPrefix(key, prefix)
		}
		if !family {
			continue
		}
		if msg, ok := r.FanoutAt(t, key); ok {
			out[key] = msg.Sequence
		}
	}
	return out
}

// crcRequireNever fails the test where happened answers true at any of its reads, each tenth of a
// second for d.
func crcRequireNever(t *testing.T, d time.Duration, what string, happened func() (string, bool)) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); testwait.Pause(100 * time.Millisecond) {
		if got, ok := happened(); ok {
			t.Fatalf("%s: %s", what, got)
		}
	}
}

// crcRequireKept checks for crcQuiet that envoy_fanout's mark-work keys stay exactly want, each at
// its revision: nothing removed, rewritten or added.
func crcRequireKept(t *testing.T, r *Rig, what string, want map[string]uint64) {
	t.Helper()
	crcRequireNever(t, crcQuiet, what, func() (string, bool) {
		got := crcMarkFamily(t, r)
		return fmt.Sprintf("envoy_fanout's mark-work keys are %v, want %v", got, want), !maps.Equal(got, want)
	})
}

// crcRequireNoAnswer checks for crcQuiet that no answer to sid's mark under id is on the rig owner's
// lane.
func crcRequireNoAnswer(t *testing.T, r *Rig, what, sid, id string) {
	t.Helper()
	crcRequireNever(t, crcQuiet, what, func() (string, bool) {
		answers := r.AnswersTo(t, sid, id)
		return fmt.Sprintf("the mark of %s under %s is answered %+v, want no answer", sid, id, answers), len(answers) > 0
	})
}

// crcDeleteStream deletes stream as the operator of its account, as a bucket never provisioned, or
// one a held restore left absent, reads.
func crcDeleteStream(t *testing.T, r *Rig, stream string) {
	t.Helper()
	if err := r.Ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
}

// crcAwaitNeverOnSettle waits until partition 0's settle with no gate has written the four identity
// records naming the stores' current identities and marks-reconciled naming both and generation
// gen, and checks reconcile-gen holds gen ended.
func crcAwaitNeverOnSettle(t *testing.T, r *Rig, gen uint64) {
	t.Helper()
	marksID, fanoutID, endsID := r.StreamIdentity(t, "KV_"+native.MarksBucket), r.StreamIdentity(t, "KV_"+native.FanoutBucket), r.StreamIdentity(t, "KV_"+native.EndsBucket)
	r.AwaitReconciled(t, fmt.Sprintf("marks-reconciled naming %s, %s and generation %d", marksID, fanoutID, gen), func(m native.MarksReconciled) bool {
		return m == native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: gen}
	})
	for _, rec := range []struct{ bucket, key, want string }{
		{native.FanoutBucket, native.MarksIdentityKey, marksID},
		{native.MarksBucket, native.FanoutIdentityKey, fanoutID},
		{native.FanoutBucket, native.EndsIdentityKey, endsID},
		{native.MarksBucket, native.EndsIdentityKey, endsID},
	} {
		testwait.Until(t, rec.key+" of "+rec.bucket+" naming "+rec.want, func() (string, bool) {
			got := crcIdentity(t, r, rec.bucket, rec.key)
			return got, got == rec.want
		})
	}
	if g, ok := r.Generation(t); !ok || g != (native.ReconcileGen{Generation: gen, Ended: true}) {
		t.Fatalf("reconcile-gen is %+v (found %t) after the settle with no gate, want generation %d ended", g, ok, gen)
	}
}

// crcIdentity is the identity record key of bucket names, "" where it holds none.
func crcIdentity(t *testing.T, r *Rig, bucket, key string) string {
	t.Helper()
	msg, ok := r.lastAt(t, "KV_"+bucket, "$KV."+bucket+"."+key)
	if !ok {
		return ""
	}
	if key == native.FanoutIdentityKey {
		return decoded(t, key+" of "+bucket, msg, native.DecodeFanoutIdentityRecord).StreamID
	}
	return decoded(t, key+" of "+bucket, msg, native.DecodeIdentityRecord).StreamID
}

// crcAwaitGuard waits until f's partition's start guard has answered its probe.
func crcAwaitGuard(t *testing.T, f *Fanout, partition uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's start guard of partition %d to answer", f.Holder, partition), func() (scan.GuardAnswer, bool) {
		owner := f.Owner(partition)
		if owner == nil {
			return scan.GuardNone, false
		}
		a := owner.MarkStats().GuardLastAnswer
		return a, a == scan.GuardAnswered
	})
}

// crcGate is f's partition's marks gate answer now, nil before its first turn.
func crcGate(t *testing.T, f *Fanout, partition uint32) scan.GateAnswer {
	t.Helper()
	owner := f.Owner(partition)
	if owner == nil {
		return nil
	}
	return owner.MarksGate().MarksOn(testnats.Context(t))
}

// crcRetirementsAsked are the contexts of sid that fan-out's owner of partition asked to retire on
// its retirement request subject, by context id.
func crcRetirementsAsked(t *testing.T, r *Rig, partition uint32, sid string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(uint64(partition))) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err == nil && req.SessionID == sid {
			out[req.ContextID] = true
		}
	}
	return out
}

// crcAwaitRetirementAsked waits until fan-out asks to retire c for its absence.
func crcAwaitRetirementAsked(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext) {
	t.Helper()
	partition := native.FanoutPartition(c.SID, r.partitions)
	testwait.Until(t, what, func() (map[string]bool, bool) {
		asked := crcRetirementsAsked(t, r, partition, c.SID)
		return asked, asked[c.Ctx]
	})
}

// crcMarkRetried publishes the rig owner's mark of sid at n of binding, asked again under a fresh
// publication id where no answer comes within three seconds, as the owner asks again after its
// answer wait, and answers the first answer: a mark set back with no answer, as one decided while a
// repair is not yet read is, is decided by a retry.
func crcMarkRetried(t *testing.T, r *Rig, sid string, binding, n uint64) LaneAnswer {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("fan-out's answer to a mark of %s at N %d, asked again as the owner does", sid, n), func() (LaneAnswer, bool) {
		id, _ := r.Mark(t, sid, binding, n)
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if answers := r.AnswersTo(t, sid, id); len(answers) > 0 {
				return answers[0], true
			}
		}
		return LaneAnswer{}, false
	})
}

// crcMail stores one daemon message to sid and answers its sequence in ENVOY_NOTIFICATIONS.
func crcMail(t *testing.T, r *Rig, sid, body string) uint64 {
	t.Helper()
	seq, err := r.Senders.Daemon(testnats.Context(t), sid, []byte(fmt.Sprintf(`{"test":%q}`, body)))
	if err != nil {
		t.Fatalf("store %s's message %q: %v", sid, body, err)
	}
	return seq
}

// crcRequireCopied waits until c's mailbox holds the copy of seq and partition's checkpoint passes
// seq, and checks the copy carries the checks' copy age as its Nats-TTL.
func crcRequireCopied(t *testing.T, r *Rig, c *fanouttest.HeadContext, seq uint64) {
	t.Helper()
	crcRequireCopy(t, r, c, seq)
	partition := native.FanoutPartition(c.SID, r.partitions)
	testwait.Until(t, fmt.Sprintf("partition %d's checkpoint to pass %d", partition, seq), func() (uint64, bool) {
		at := r.Checkpoint(t, partition)
		return at, at >= seq
	})
}

// crcRequireCopy waits until c's mailbox holds the copy of seq and checks it carries the checks' copy
// age as its Nats-TTL.
func crcRequireCopy(t *testing.T, r *Rig, c *fanouttest.HeadContext, seq uint64) {
	t.Helper()
	msg := testwait.Until(t, fmt.Sprintf("%s/%s's copy of %d", c.SID, c.Ctx, seq), func() (bus.SubjectMessage, bool) {
		for _, m := range r.Copies(t, c) {
			if natsgo.Header(m.Header).Get(native.HeaderSourceSeq) == fmt.Sprint(seq) {
				return m, true
			}
		}
		return bus.SubjectMessage{}, false
	})
	if got, want := natsgo.Header(msg.Header).Get(native.HeaderNatsTTL), r.Settings.CopyTTL.String(); got != want {
		t.Fatalf("%s/%s's copy of %d carries Nats-TTL %q, want the copies' age %q", c.SID, c.Ctx, seq, got, want)
	}
}

// crcProjectWakes counts each project wake a replica's owners decide, by session.
type crcProjectWakes struct {
	ch   chan string
	seen map[string]bool
}

func newCRCProjectWakes() *crcProjectWakes { return &crcProjectWakes{ch: make(chan string, 1024)} }

func (w *crcProjectWakes) decided(write protocol.Write) {
	select {
	case w.ch <- write.Session:
	default:
	}
}

// await waits until a project wake of sid is decided.
func (w *crcProjectWakes) await(t *testing.T, what, sid string, deadline time.Time) {
	t.Helper()
	if w.seen == nil {
		w.seen = make(map[string]bool)
	}
	testwait.Until(t, what, func() (map[string]bool, bool) {
		for {
			select {
			case got := <-w.ch:
				w.seen[got] = true
			default:
				if !w.seen[sid] && time.Now().After(deadline) {
					t.Fatalf("%s: no decided project wake of %s by %s; observed sessions %v", what, sid, deadline, w.seen)
				}
				return w.seen, w.seen[sid]
			}
		}
	})
}

// crcOwnerKeyGate is partition's owner key's gate, nil where it records none.
func crcOwnerKeyGate(t *testing.T, r *Rig, partition uint32) *listenerwire.FanoutGate {
	t.Helper()
	return fanouttest.OwnerKey(t, r.Ops, partition).Gate
}

// crcContext is sid's context 1 of binding 1, registered once f copies its registration.
func crcContext(t *testing.T, r *Rig, sid string) *fanouttest.HeadContext {
	t.Helper()
	return registered(t, r, sid)
}

// copy rules CR47: plant a wake-key with first_wake_owed set while the setting reads none. Pass:
// fan-out stores no wake.
func TestMarksVCopy15CR47(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	rev := r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, true))
	f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{}))
	crcAwaitPlanted(t, f, "planted_key naming the planted wake-key", native.WakeKeyKey)
	crcAwaitNeverOnSettle(t, r, 0)
	crcRequireKept(t, r, "the planted wake-key under none", map[string]uint64{native.WakeKeyKey: rev})
	msg, ok := r.FanoutAt(t, native.WakeKeyKey)
	if !ok {
		t.Fatalf("the planted wake-key is gone under none")
	}
	if v := decoded(t, "wake-key", msg, native.DecodeWakeKeyValue); !v.FirstWakeOwed {
		t.Fatalf("the planted wake-key reads %+v under none, want its flag still set", v)
	}
	if lane := r.Lane(t, nativeaccounts.RigOwner); len(lane) != 0 {
		t.Fatalf("under none beside a planted wake-key owing its first wake, the owner's lane holds %+v, want no wake", lane)
	}
}

// copy rules CR57: roll the mark work onto a never-on stack while an owner of an older release
// holds a partition. Pass: partition 0 writes the identity records and marks-reconciled without
// waiting for that owner's key, and the partitions that new replicas take are not gated. The older
// release's owner is a replica that runs no mark work (Options.Marks nil), and the new replica runs
// it with ENVOY_FANOUT_MARKS off, as a rollout before the turn-on does; "not gated" is read as the
// gate's acts going on, a session without presence in partition 0 asked to retire for its absence.
func TestMarksVCopy15CR57(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{Partitions: 2})
	oldOpts := r.FanoutOptions("fanout-old")
	oldOpts.Marks, oldOpts.Settings.Marks = nil, false
	old := r.StartFanout(t, 0, oldOpts)
	testwait.Until(t, "the older release's replica to run both partitions", func() ([]uint32, bool) {
		owned := old.Owned()
		return owned, slices.Equal(owned, []uint32{0, 1})
	})
	newOpts := r.FanoutOptions("fanout-new")
	newOpts.Settings.Marks = false
	fresh := r.StartFanout(t, 1, newOpts)
	old.Proxy.Withhold(livenessSubject(0), "")
	testwait.Until(t, "the new replica to take partition 0 while the older release's keeps partition 1", func() (string, bool) {
		return fmt.Sprintf("new %v, old %v", fresh.Owned(), old.Owned()), slices.Equal(fresh.Owned(), []uint32{0}) && slices.Contains(old.Owned(), 1)
	})
	absent := crcContext(t, r, r.SessionIn(t, "ses_cr57_absent", 0))
	crcAwaitNeverOnSettle(t, r, 0)
	if gate := crcOwnerKeyGate(t, r, 1); gate != nil {
		t.Fatalf("the older release's owner key of partition 1 records the gate %+v, want none", gate)
	}
	if !slices.Contains(old.Owned(), 1) {
		t.Fatalf("the older release's replica no longer runs partition 1 (%v): the settle did not run beside its owner key", old.Owned())
	}
	crcAwaitRetirementAsked(t, r, "partition 0's owner to ask the absent context retired, its gate's acts going on during the rollout", absent)
}

// copy rules CR58: before the first rollout, plant a markcopy.<sid> in envoy_fanout, with the
// setting none and both mark buckets and the readers in place. Pass: fan-out creates no wake-key
// and no mark.<sid>, raises planted_key naming the key with its revision, removes nothing, and lets
// the settle run with no gate, writing marks-reconciled.
func TestMarksVCopy15CR58(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const sid = "ses_cr58_planted"
	copyKey := native.MarkCopyKeyPrefix + sid
	rev := r.PutMarkCopy(t, sid, native.MarkCopy{Record: new(crcStanding(sid, 1, 1))})
	opts := crcNoneOptions(t, r, "fanout-a", CopyHooks{})
	logs := crcLogs(&opts)
	f := r.StartFanout(t, 0, opts)
	crcAwaitNeverOnSettle(t, r, 0)
	crcAwaitPlanted(t, f, "planted_key naming the planted copy", copyKey)
	logged := testwait.Until(t, "the planted key's log line naming its revision", func() (uint64, bool) {
		return crcLoggedRevision(logs, crcPlantedLine, copyKey)
	})
	if logged != rev {
		t.Fatalf("partition 0 names the planted %s at revision %d, want %d", copyKey, logged, rev)
	}
	crcRequireKept(t, r, "the planted copy under none", map[string]uint64{copyKey: rev})
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Fatalf("a record of %s, %+v, was written forward from the planted copy", sid, rec)
	}
}

// copy rules CR59: plant a wake-key and a markcopy.<sid>, with the setting none and no mark.*
// record; send a mark; then let INFRA-7052's held purge stand-in remove both keys. Pass: fan-out
// raises planted_key, removes neither key, creates no mark.<sid>, applies no mark, and runs with no
// gate; the mark gets refused: off only in spec Decision 3's cases, and otherwise no answer. After
// the purge fan-out runs as on a never-on stack. "No gate" is read as the settle's marks-reconciled
// and the gate's acts, a session without presence asked to retire for its absence before the purge.
func TestMarksVCopy15CR59(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const copySID = "ses_cr59_copy"
	copyKey := native.MarkCopyKeyPrefix + copySID
	planted := map[string]uint64{
		native.WakeKeyKey: r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, false)),
		copyKey:           r.PutMarkCopy(t, copySID, native.MarkCopy{Record: new(crcStanding(copySID, 1, 1))}),
	}
	f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{}))
	marked, absent := crcContext(t, r, "ses_cr59_marked"), crcContext(t, r, "ses_cr59_absent")
	marksID, fanoutID := r.StreamIdentity(t, "KV_"+native.MarksBucket), r.StreamIdentity(t, "KV_"+native.FanoutBucket)
	testwait.Until(t, "the never-on settle without forwarding the planted copy or raising a generation", func() (native.MarksReconciled, bool) {
		if rec, _, ok := r.RecordAt(t, copySID); ok {
			t.Fatalf("a record of %s, %+v, stands beside the planted keys", copySID, rec)
		}
		if g, ok := r.Generation(t); ok && g.Generation != 0 {
			t.Fatalf("reconcile-gen moved to %+v beside the planted keys under none, want generation 0", g)
		}
		m, ok := r.Reconciled(t)
		if ok && m.Generation != 0 {
			t.Fatalf("marks-reconciled moved to %+v beside the planted keys under none, want generation 0", m)
		}
		return m, ok && m == (native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
	})
	crcAwaitNeverOnSettle(t, r, 0)
	crcAwaitPlanted(t, f, "planted_key naming the planted wake-key and copy", native.WakeKeyKey, copyKey)
	crcAwaitGuard(t, f, 0)
	id, _ := r.Mark(t, marked.SID, 1, 1)
	crcRequireNoAnswer(t, r, "a mark beside a planted wake-key under none, the guard answered and its owner listed", marked.SID, id)
	crcRequireKept(t, r, "the planted keys under none", planted)
	for _, sid := range []string{copySID, marked.SID} {
		if rec, _, ok := r.RecordAt(t, sid); ok {
			t.Fatalf("a record of %s, %+v, stands beside the planted keys", sid, rec)
		}
	}
	crcAwaitRetirementAsked(t, r, "the absent session's context asked retired before the held purge, no gate holding", absent)
	if got := crcPlanted(t, f, 0); !slices.Equal(got, []string{copyKey, native.WakeKeyKey}) {
		t.Fatalf("before the held purge partition 0 holds %v at planted_key, want both planted keys", got)
	}
	fanouttest.HeldPurge(t, r.Ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey, "$KV."+native.FanoutBucket+"."+copyKey)
	crcAwaitPlanted(t, f, "planted_key cleared once the held purge ran")
	crcAwaitNeverOnSettle(t, r, 0)
	if keys := crcMarkFamily(t, r); len(keys) != 0 {
		t.Fatalf("after the held purge envoy_fanout's mark-work keys are %v, want none", keys)
	}
	if answers := r.AnswersTo(t, marked.SID, id); len(answers) != 0 {
		t.Fatalf("after the held purge the mark of %s is answered %+v, want no answer on a never-on stack", marked.SID, answers)
	}
}

// copy rules CR60: with wake-key, copies and mark.* records standing, set the setting to none; then
// again after a held restore that left envoy_session_marks absent. Pass: fan-out purges nothing,
// holds the gate and raises planted_key, in both runs.
func TestMarksVCopy15CR60(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr60_marked"
	crcContext(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	f.Stop(t)
	standing := crcMarkFamily(t, r)
	if _, ok := standing[native.WakeKeyKey]; !ok || len(standing) < 2 {
		t.Fatalf("before the setting reads none envoy_fanout's mark-work keys are %v, want wake-key and the copy", standing)
	}
	_, recordRev, ok := r.RecordAt(t, sid)
	if !ok {
		t.Fatalf("before the setting reads none %s has no record", sid)
	}

	f = r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-b", CopyHooks{}))
	crcAwaitPlanted(t, f, "planted_key naming every standing mark-work key and the record under the stale none", append(slices.Collect(maps.Keys(standing)), native.MarkRecordKeyPrefix+sid)...)
	r.AwaitReconciled(t, "marks-reconciled naming no marks identity under the stale none", func(m native.MarksReconciled) bool { return m.MarksStreamID == "" })
	crcRequireGateHeld(t, f, "under the stale none")
	crcRequireKept(t, r, "the marks' keys under the stale none", standing)
	if _, rev, ok := r.RecordAt(t, sid); !ok || rev != recordRev {
		t.Fatalf("under the stale none %s's record stands at %d (found %t), want it kept at %d", sid, rev, ok, recordRev)
	}

	crcDeleteStream(t, r, "KV_"+native.MarksBucket)
	crcRequireNever(t, crcQuiet, "the gate opened with envoy_session_marks absent while marks-identity stands", func() (string, bool) {
		m, _ := r.Reconciled(t)
		_, on := crcGate(t, f, 0).(scan.On)
		return fmt.Sprintf("marks-reconciled %+v, gate %T", m, crcGate(t, f, 0)), m.MarksStreamID != "" || on
	})
	crcRequireKept(t, r, "the marks' keys with envoy_session_marks absent", standing)
	if got := crcPlanted(t, f, 0); !slices.Contains(got, native.WakeKeyKey) {
		t.Fatalf("with envoy_session_marks absent partition 0 holds %v at planted_key, want wake-key among them", got)
	}
}

// crcRequireGateHeld checks for crcQuiet that f's partition 0 never answers its marks gate On.
func crcRequireGateHeld(t *testing.T, f *Fanout, what string) {
	t.Helper()
	crcRequireNever(t, crcQuiet, "the marks gate opened "+what, func() (string, bool) {
		gate := crcGate(t, f, 0)
		_, on := gate.(scan.On)
		return fmt.Sprintf("gate %#v", gate), on
	})
}

// copy rules CR61: with wake-key, tombstones and answered.* keys standing and no mark.* record, set
// the setting to none; send a late mark of an ended binding. Pass: fan-out purges nothing, applies no
// mark, gives the late mark refused: off only in spec Decision 3's cases and otherwise no answer,
// and stores copies with the 72-hour age, which the checks shorten (CopyTTL).
func TestMarksVCopy15CR61(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const sid = "ses_cr61_ended"
	answered := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + sid
	standing := map[string]uint64{
		native.WakeKeyKey:              r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, false)),
		native.MarkCopyKeyPrefix + sid: r.PutMarkCopy(t, sid, native.MarkCopy{Tombstone: new(crcTombstone(1, 1, native.MarkEndCaseA))}),
		answered: r.PutFanoutValue(t, answered, encoded(t, "an answered key", native.EndAnswered{
			AnsweredAt: time.Now().Add(-time.Minute), EndSeq: 1, EndsStreamID: r.StreamIdentity(t, "KV_"+native.EndsBucket),
		}, native.EncodeEndAnswered)),
	}
	f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{}))
	c := crcContext(t, r, sid)
	crcAwaitGuard(t, f, 0)
	crcRequireCopied(t, r, c, crcMail(t, r, sid, "beside the ended marks under the stale none"))
	id, _ := r.Mark(t, sid, 1, 1)
	crcRequireNoAnswer(t, r, "a late mark of the ended binding under the stale none", sid, id)
	crcRequireKept(t, r, "the ended marks' keys under the stale none", standing)
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Fatalf("the late mark of %s wrote the record %+v under the stale none", sid, rec)
	}
}

// copy rules CR62: plant a wake-key on a stack whose mark buckets are not provisioned and with no
// marks-identity, setting none; separately, plant a wake-key and a markcopy.<sid> where
// envoy_session_marks exists and envoy_session_ends does not. Pass: fan-out raises planted_key,
// removes nothing and runs with no gate; marks get refused: off only in spec Decision 3's cases and
// otherwise no answer; in the second run it takes the mark.* listing from envoy_session_marks'
// stream info, finds no record, and runs with no gate. A wake-key stands in both, so neither is the
// branch before the buckets exist. With no mark bucket the start guard's probe cannot answer, and
// partition 0 created no wake-key, so the first run's mark is refused: off (Decision 3); in the
// second the guard answers and the mark gets no answer.
func TestMarksVCopy15CR62(t *testing.T) {
	t.Parallel()
	t.Run("no mark bucket and no marks-identity", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		crcDeleteStream(t, r, "KV_"+native.MarksBucket)
		crcDeleteStream(t, r, "KV_"+native.EndsBucket)
		planted := map[string]uint64{native.WakeKeyKey: r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, true))}
		f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{}))
		c := crcContext(t, r, "ses_cr62_buckets")
		fanoutID := r.StreamIdentity(t, "KV_"+native.FanoutBucket)
		r.AwaitReconciled(t, "marks-reconciled naming envoy_fanout alone, no gate", func(m native.MarksReconciled) bool {
			return m == native.MarksReconciled{FanoutStreamID: fanoutID}
		})
		crcAwaitPlanted(t, f, "planted_key naming the planted wake-key", native.WakeKeyKey)
		id, _ := r.Mark(t, c.SID, 1, 1)
		if answer := r.AwaitAnswer(t, c.SID, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
			t.Fatalf("with no mark bucket and the start guard unanswered the mark is answered %+v, want refused: off", answer.MarkAnswer)
		}
		crcRequireKept(t, r, "the planted wake-key with no mark bucket", planted)
	})
	t.Run("envoy_session_marks without envoy_session_ends", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		crcDeleteStream(t, r, "KV_"+native.EndsBucket)
		const copySID = "ses_cr62_copy"
		copyKey := native.MarkCopyKeyPrefix + copySID
		planted := map[string]uint64{
			native.WakeKeyKey: r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, false)),
			copyKey:           r.PutMarkCopy(t, copySID, native.MarkCopy{Record: new(crcStanding(copySID, 1, 1))}),
		}
		f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{}))
		c := crcContext(t, r, "ses_cr62_ends")
		marksID, fanoutID := r.StreamIdentity(t, "KV_"+native.MarksBucket), r.StreamIdentity(t, "KV_"+native.FanoutBucket)
		r.AwaitReconciled(t, "marks-reconciled naming both identities, no gate", func(m native.MarksReconciled) bool {
			return m.MarksStreamID == marksID && m.FanoutStreamID == fanoutID
		})
		crcAwaitPlanted(t, f, "planted_key naming the planted wake-key and copy", native.WakeKeyKey, copyKey)
		crcAwaitGuard(t, f, 0)
		id, _ := r.Mark(t, c.SID, 1, 1)
		crcRequireNoAnswer(t, r, "a mark beside a planted wake-key with envoy_session_ends missing", c.SID, id)
		crcRequireKept(t, r, "the planted keys with envoy_session_ends missing", planted)
		if rec, _, ok := r.RecordAt(t, copySID); ok {
			t.Fatalf("a record of %s, %+v, was written forward from the planted copy", copySID, rec)
		}
	})
}

// copy rules CR63: after an empty start, leave a real markcopy.<sid> with no record and no
// wake-key, with the marks-on object present. Pass: fan-out creates wake-key and writes the record
// forward. The copy is the one fan-out wrote for an applied mark; envoy_fanout then starts empty,
// which loses wake-key and marks-identity, the copy is put back as it stood, and the record is
// gone from envoy_session_marks.
func TestMarksVCopy15CR63(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr63_real"
	crcContext(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	f.Stop(t)
	real, _, ok := r.MarkCopyOf(t, sid)
	rec, recordRev, recorded := r.RecordAt(t, sid)
	if !ok || !recorded || real.Record == nil {
		t.Fatalf("after the applied mark %s's copy reads %+v (found %t) and its record %+v (found %t), want both", sid, real, ok, rec, recorded)
	}
	r.DeleteMessage(t, "KV_"+native.MarksBucket, recordRev)
	identity := id.New()
	fanouttest.RecreateBucket(t, r.Ops, native.FanoutBucket, r.partitions, identity, "empty-start-"+identity)
	r.PutMarkCopy(t, sid, real)

	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	testwait.Until(t, "wake-key created beside the real copy", func() (bool, bool) {
		msg, ok := r.FanoutAt(t, native.WakeKeyKey)
		if !ok {
			return false, false
		}
		_, err := native.DecodeWakeKeyValue(msg.Data)
		return err == nil, err == nil
	})
	r.AwaitRecordOf(t, "the record of "+sid+" written forward from its real copy", sid, func(got native.MarkRecord, ok bool) bool {
		return ok && got.N == rec.N && got.PublicationID == rec.PublicationID && got.Ended == nil
	})
}

// copy rules CR64: deploy for the first time a release that declares ENVOY_MARKS_ON_OBJECT,
// rendered none, on a stack with no mark bucket; store copies for marked and unmarked sessions; keep
// a session without presence past fan-out's absence bound. Then start envoy_fanout empty after a held
// restore that left envoy_session_marks absent, with the marks-on object present. Pass: the first
// run takes the before-buckets branch and holds no gate; copies are stored with Nats-TTL: 72h (the
// checks' copy age), checkpoints move, contexts retire for absence and wakes go on. The second run
// does not take the branch: it holds as spec Decision 3 says. The wakes are the project wakes a
// copy to a session absent for protocol.WakeAfter owes. In the second run the replica keeps running
// while envoy_session_marks is deleted and wake-key purged, as the lowest test has it, so its start
// guard answered before the bucket went, and a fresh replica's probe of the missing bucket would not.
func TestMarksVCopy15CR64(t *testing.T) {
	t.Parallel()
	if !t.Run("the first deploy on a stack with no mark bucket", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		crcDeleteStream(t, r, "KV_"+native.MarksBucket)
		crcDeleteStream(t, r, "KV_"+native.EndsBucket)
		wakes := newCRCProjectWakes()
		f := r.StartFanout(t, 0, crcNoneOptions(t, r, "fanout-a", CopyHooks{Marks: scan.MarksHooks{ProjectWakeDecided: wakes.decided}}))
		if value, exported := f.Scrape(t)[service.MarksOnObjectSeries]; !exported || value != 0 {
			t.Fatalf("under the setting none, %s reads %v (exported %t), want an exported 0", service.MarksOnObjectSeries, value, exported)
		}
		marked, unmarked := crcContext(t, r, "ses_cr64_marked"), crcContext(t, r, "ses_cr64_unmarked")
		registeredAt := time.Now()
		deadline := registeredAt.Add(max(protocol.WakeAfter, r.Settings.AbsenceBound) + crcQuiet)
		id, _ := r.Mark(t, marked.SID, 1, 1)
		if answer := r.AwaitAnswer(t, marked.SID, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
			t.Fatalf("in the branch before the buckets exist the mark is answered %+v, want refused: off", answer.MarkAnswer)
		}
		if gate, off := crcGate(t, f, 0).(scan.Off); !off {
			t.Fatalf("in the branch before the buckets exist the gate answers %#v, want Off", gate)
		}
		for _, c := range []*fanouttest.HeadContext{marked, unmarked} {
			crcRequireCopied(t, r, c, crcMail(t, r, c.SID, "before the buckets"))
		}
		testwait.Pause(time.Until(registeredAt.Add(protocol.WakeAfter)))
		for _, c := range []*fanouttest.HeadContext{marked, unmarked} {
			crcRequireCopied(t, r, c, crcMail(t, r, c.SID, "after WakeAfter"))
			wakes.await(t, "the project wake of "+c.SID+", absent past protocol.WakeAfter", c.SID, deadline)
		}
		for _, c := range []*fanouttest.HeadContext{marked, unmarked} {
			testwait.Until(t, c.SID+"'s context asked retired for its absence in the branch", func() (map[string]bool, bool) {
				asked := crcRetirementsAsked(t, r, native.FanoutPartition(c.SID, r.partitions), c.SID)
				if !asked[c.Ctx] && time.Now().After(deadline) {
					t.Fatalf("no absence retirement request for %s/%s by %s; actual requests %v", c.SID, c.Ctx, deadline, asked)
				}
				return asked, asked[c.Ctx]
			})
		}
	}) {
		return
	}
	if !t.Run("an envoy_fanout emptied of wake-key after a held restore left envoy_session_marks absent", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		r.PutFanoutValue(t, native.WakeKeyKey, crcWakeKey(t, false))
		create := newCRCStepHold("wake-key-create")
		create.every = true
		defer create.Release()
		f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: create.hook}}))
		r.AwaitMarksOn(t, f)
		c := crcContext(t, r, "ses_cr64_held")
		crcDeleteStream(t, r, "KV_"+native.MarksBucket)
		fanouttest.HeldPurge(t, r.Ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
		testwait.Until(t, "the gate to hold as Decision 3 says, not the branch's Off", func() (scan.GateAnswer, bool) {
			gate := crcGate(t, f, 0)
			return gate, gate == scan.GateAnswer(scan.Held{})
		})
		id, _ := r.Mark(t, c.SID, 1, 1)
		crcRequireNoAnswer(t, r, "a mark with envoy_session_marks absent and the object present", c.SID, id)
	}) {
		return
	}
}

// copy rules CR65: run a stack where envoy_session_marks exists and envoy_session_ends does not.
// Pass: partition 0 writes marks-reconciled naming both identities and the generation that
// reconcile-gen holds. The object reads absent, before the turn-on, as the branch takes it.
func TestMarksVCopy15CR65(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	crcDeleteStream(t, r, "KV_"+native.EndsBucket)
	r.Object.Set(fanouttest.MarksObjectAbsent)
	r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	marksID, fanoutID := r.StreamIdentity(t, "KV_"+native.MarksBucket), r.StreamIdentity(t, "KV_"+native.FanoutBucket)
	m := r.AwaitReconciled(t, "marks-reconciled naming both identities", func(m native.MarksReconciled) bool {
		return m.MarksStreamID == marksID && m.FanoutStreamID == fanoutID
	})
	g, ok := r.Generation(t)
	if !ok || m.Generation != g.Generation {
		t.Fatalf("marks-reconciled names generation %d, and reconcile-gen holds %+v (found %t): want the generation it holds", m.Generation, g, ok)
	}
}

// crcStepHold holds partition 0's tasks the first time they reach step once armed
// (scan.MarksHooks.AtZeroStep), until Release; every other step, and the step before it is armed,
// goes on. With every set, each reach of step before Release is held, as where both the owner's
// loop and its reconcile reach the create of wake-key.
type crcStepHold struct {
	step     string
	every    bool
	armed    atomic.Bool
	reached  chan struct{}
	released chan struct{}
	reach    sync.Once
	release  sync.Once
}

// newCRCStepHold is a hold of step, armed.
func newCRCStepHold(step string) *crcStepHold {
	h := &crcStepHold{step: step, reached: make(chan struct{}), released: make(chan struct{})}
	h.armed.Store(true)
	return h
}

func (h *crcStepHold) hook(step string) {
	if step != h.step || !h.armed.Load() {
		return
	}
	first := false
	h.reach.Do(func() { close(h.reached); first = true })
	if first || h.every {
		<-h.released
	}
}

// Release lets the held step go on.
func (h *crcStepHold) Release() { h.release.Do(func() { close(h.released) }) }

// crcGateFirstStep holds partition 0's first step of any name until open, so a case can watch a
// replica's publishes from before it stores any partition 0 message.
type crcGateFirstStep struct {
	gate chan struct{}
	once sync.Once
}

func newCRCGateFirstStep() *crcGateFirstStep { return &crcGateFirstStep{gate: make(chan struct{})} }

func (g *crcGateFirstStep) hook(string) { <-g.gate }

func (g *crcGateFirstStep) open() { g.once.Do(func() { close(g.gate) }) }

// crcRecordedFrom starts holder on member with h's seams, records each of its publishes on an owner
// lane from before partition 0's first step, and answers both.
func crcRecordedFrom(t *testing.T, r *Rig, member int, holder string, h CopyHooks) (*Fanout, *testnats.RecordedPublishes) {
	t.Helper()
	g := newCRCGateFirstStep()
	step := h.Marks.AtZeroStep
	h.Marks.AtZeroStep = func(s string) {
		g.hook(s)
		if step != nil {
			step(s)
		}
	}
	f := r.StartFanout(t, member, r.HookedFanoutOptions(holder, h))
	t.Cleanup(g.open)
	rec := f.Proxy.RecordPublishes(native.OwnerWakePrefix)
	g.open()
	return f, rec
}

// crcMsgID is the Nats-Msg-Id a raw header block carries, "" for none.
func crcMsgID(header []byte) string {
	for line := range strings.Lines(string(header)) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.EqualFold(name, natsgo.MsgIdHdr) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// crcPublishedRestoreWakes are the restore wakes among rec's publishes, by Nats-Msg-Id, in the order
// sent.
func crcPublishedRestoreWakes(rec *testnats.RecordedPublishes) []string {
	var out []string
	for _, p := range rec.Publishes() {
		id := crcMsgID(p.Header)
		if kind, _, err := native.ParseLaneMsgID(id); err == nil && kind == native.LaneKindMarksRestored {
			out = append(out, id)
		}
	}
	return out
}

// crcLaneWake is a restore wake on an owner's lane: its Nats-Msg-Id, its wake and its stored time.
type crcLaneWake struct {
	ID   string
	Wake native.MarksRestored
	Time time.Time
}

// crcRestoreWakes are the restore wakes on owner's lane, in the order stored.
func crcRestoreWakes(t *testing.T, r *Rig, owner string) []crcLaneWake {
	t.Helper()
	var out []crcLaneWake
	for _, msg := range r.Messages(t, bus.Stream, native.OwnerWakePrefix+owner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil || m.MarksRestored == nil {
			continue
		}
		out = append(out, crcLaneWake{ID: natsgo.Header(msg.Header).Get(natsgo.MsgIdHdr), Wake: *m.MarksRestored, Time: msg.Time})
	}
	return out
}

// crcWakeIDs are the ids of wakes.
func crcWakeIDs(wakes []crcLaneWake) []string {
	var out []string
	for _, w := range wakes {
		out = append(out, w.ID)
	}
	return out
}

// crcWakeKeyRead is wake-key's value with its stored time, false where it holds none or a value that
// does not decode.
func crcWakeKeyRead(t *testing.T, r *Rig) (native.WakeKeyValue, time.Time, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, native.WakeKeyKey)
	if !ok {
		return native.WakeKeyValue{}, time.Time{}, false
	}
	v, err := native.DecodeWakeKeyValue(msg.Data)
	return v, msg.Time, err == nil
}

// crcAwaitFirstWakePaid waits until wake-key reads with first_wake_owed cleared and each of owners'
// lanes holds want restore wakes, then checks the flag was cleared only once every lane's wakes were
// stored, and answers the key.
func crcAwaitFirstWakePaid(t *testing.T, r *Rig, what string, want int, owners ...string) native.WakeKeyValue {
	t.Helper()
	type paid struct {
		key     native.WakeKeyValue
		cleared time.Time
		wakes   map[string][]crcLaneWake
	}
	got := testwait.Until(t, what, func() (paid, bool) {
		v, at, ok := crcWakeKeyRead(t, r)
		p := paid{key: v, cleared: at, wakes: map[string][]crcLaneWake{}}
		done := ok && !v.FirstWakeOwed
		for _, owner := range owners {
			p.wakes[owner] = crcRestoreWakes(t, r, owner)
			done = done && len(p.wakes[owner]) == want
		}
		return p, done
	})
	for owner, wakes := range got.wakes {
		if last := wakes[len(wakes)-1]; got.cleared.Before(last.Time) {
			t.Fatalf("%s: first_wake_owed was cleared at %v, before %s's restore wake stored at %v", what, got.cleared, owner, last.Time)
		}
	}
	return got.key
}

// crcRequireRestoreWakes checks for crcQuiet that owner's lane holds exactly the restore wakes want.
func crcRequireRestoreWakes(t *testing.T, r *Rig, what, owner string, want []string) {
	t.Helper()
	crcRequireNever(t, crcQuiet, what, func() (string, bool) {
		ids := crcWakeIDs(crcRestoreWakes(t, r, owner))
		return fmt.Sprintf("%s's lane holds the restore wakes %v, want %v", owner, ids, want), !slices.Equal(ids, want)
	})
}

// copy rules CR45: crash partition 0's owner between the first create of wake-key and the restore
// wake; separately, lose the create's answer. Pass: the next owner of partition 0 reads
// first_wake_owed set, stores the restore wake on every lane that ENVOY_FANOUT_OWNER_LANES names, and
// only then clears the flag.
func TestMarksVCopy15CR45(t *testing.T) {
	t.Parallel()
	const other = "cr45-other"
	if !t.Run("a crash between the create and the wake", func(t *testing.T) {
		r := StartRig(t, RigOptions{Owners: []string{other}})
		hold := newCRCStepHold("restore-wake")
		a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}}))
		t.Cleanup(hold.Release)
		testwait.Receive(t, "partition 0's tasks to reach the restore wake after wake-key's first create", hold.reached)
		if v, _, ok := crcWakeKeyRead(t, r); !ok || !v.FirstWakeOwed {
			t.Fatalf("before the restore wake wake-key reads %+v (found %t), want it created with first_wake_owed", v, ok)
		}
		a.Crash(t, hold.Release)
		for _, owner := range []string{nativeaccounts.RigOwner, other} {
			if wakes := crcRestoreWakes(t, r, owner); len(wakes) != 0 {
				t.Fatalf("the crashed owner stored the restore wakes %v on %s's lane, want none", crcWakeIDs(wakes), owner)
			}
		}
		r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
		crcAwaitFirstWakePaid(t, r, "the next owner of partition 0 to store the owed wake on every lane, then clear the flag", 1, nativeaccounts.RigOwner, other)
	}) {
		return
	}
	if !t.Run("the create's answer lost", func(t *testing.T) {
		r := StartRig(t, RigOptions{Owners: []string{other}})
		gate := newCRCStepHold("wake-key-create")
		a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: gate.hook}}))
		t.Cleanup(gate.Release)
		testwait.Receive(t, "partition 0's tasks to reach wake-key's first create", gate.reached)
		lost := a.Proxy.LoseAnswers("$KV."+native.FanoutBucket+"."+native.WakeKeyKey, "", 1, 0)
		gate.Release()
		crcAwaitFirstWakePaid(t, r, "the owner whose create's answer was lost to store the owed wake on every lane, then clear the flag", 1, nativeaccounts.RigOwner, other)
		fanouttest.RequireLost(t, "the create's answer", lost)
	}) {
		return
	}
}

// copy rules CR46: restore envoy_fanout alone from a backup whose wake-key has first_wake_owed clear,
// and from one taken between the key's create and its wake, with the flag set; start envoy_fanout
// empty; purge an unreadable wake-key after its hour. Pass: the restore with the flag clear stores
// no restore wake; the one with the flag set stores it again and clears the flag; the empty start's
// and the purge's re-created keys have the flag set and store exactly one wake each.
func TestMarksVCopy15CR46(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	owner := nativeaccounts.RigOwner
	hold := newCRCStepHold("restore-wake")
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}}))
	t.Cleanup(hold.Release)
	testwait.Receive(t, "partition 0's tasks to reach the restore wake after wake-key's first create", hold.reached)
	created, _, ok := crcWakeKeyRead(t, r)
	if !ok || !created.FirstWakeOwed {
		t.Fatalf("at its first create wake-key reads %+v (found %t), want first_wake_owed set", created, ok)
	}
	owed := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	hold.Release()
	r.AwaitMarksOn(t, f)
	crcAwaitFirstWakePaid(t, r, "the first create's wake", 1, owner)
	cleared := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	f.Stop(t)
	wakes := crcWakeIDs(crcRestoreWakes(t, r, owner))

	r.RestoreFanout(t, cleared)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	crcRequireRestoreWakes(t, r, "a restore of envoy_fanout whose wake-key's flag is clear", owner, wakes)
	f.Stop(t)

	restored := r.RestoreFanout(t, owed)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-c"))
	r.AwaitMarksOn(t, f)
	wakes = append(wakes, marks.RestoreWakeID(created.Key[:], owner, native.FanoutBucket, restored))
	crcAwaitFirstWakePaid(t, r, "the restored flag's wake stored again, then the flag cleared", len(wakes), owner)
	crcRequireRestoreWakes(t, r, "a restore of envoy_fanout whose wake-key's flag is set", owner, wakes)
	f.Stop(t)

	for _, run := range []struct {
		name, holder string
		prepare      func()
	}{
		{"the empty start's", "fanout-d", func() {
			identity := id.New()
			fanouttest.RecreateBucket(t, r.Ops, native.FanoutBucket, r.partitions, identity, "empty-start-"+identity)
		}},
		{"the hour purge's", "fanout-e", func() { r.PutFanoutValue(t, native.WakeKeyKey, []byte("not a wake-key")) }},
	} {
		run.prepare()
		again := newCRCStepHold("restore-wake")
		f = r.StartFanout(t, 0, r.HookedFanoutOptions(run.holder, CopyHooks{Marks: scan.MarksHooks{AtZeroStep: again.hook}}))
		t.Cleanup(again.Release)
		testwait.Receive(t, "partition 0's tasks to reach the restore wake after "+run.name+" re-created wake-key", again.reached)
		if v, _, ok := crcWakeKeyRead(t, r); !ok || !v.FirstWakeOwed {
			t.Fatalf("%s re-created wake-key reads %+v (found %t), want first_wake_owed set", run.name, v, ok)
		}
		again.Release()
		crcAwaitFirstWakePaid(t, r, run.name+" re-created key's one wake", len(wakes)+1, owner)
		wakes = crcWakeIDs(crcRestoreWakes(t, r, owner))
		crcRequireRestoreWakes(t, r, run.name+" re-created key stores exactly one wake", owner, wakes)
		f.Stop(t)
	}
}

// crcReconcileHeldRule is envoy_marks_reconcile_held's rule as the alert rules file states it.
func crcReconcileHeldRule(t *testing.T) alertrules.Rule {
	t.Helper()
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatalf("load the alert rules: %v", err)
	}
	for _, rule := range file.Rules {
		if rule.Name == service.ReconcileHeldSeries {
			return rule
		}
	}
	t.Fatalf("the alert rules hold no rule %s", service.ReconcileHeldSeries)
	return alertrules.Rule{}
}

// crcScrapeHeld appends f's samples of the two series envoy_marks_reconcile_held reads to samples.
func crcScrapeHeld(t *testing.T, f *Fanout, samples *[]Sample) {
	t.Helper()
	now := time.Now()
	for series, value := range f.Scrape(t) {
		name, _, _ := strings.Cut(series, "{")
		if name == service.ReconcileHeldSeries || name == service.HeldSessionsSeries {
			*samples = append(*samples, Sample{Series: series, At: now, Value: value})
		}
	}
}

// crcJudgeHeld scrapes f each half second until hold has passed since the first scrape that found
// envoy_marks_reconcile_held of partition 0 at step naming key, and answers whether the rule,
// rendered at the for hold, fires at the last scrape.
func crcJudgeHeld(t *testing.T, f *Fanout, step, key string, hold time.Duration) bool {
	t.Helper()
	var samples []Sample
	var since time.Time
	end, bounded := testwait.GiveUpAt(t)
	for {
		crcScrapeHeld(t, f, &samples)
		if f.ReconcileHeld(t, 0, step, key) == 1 {
			if since.IsZero() {
				since = time.Now()
			}
		} else if !since.IsZero() {
			t.Fatalf("envoy_marks_reconcile_held{step=%q,key=%q} fell back after %s held, before the alert's for %s", step, key, time.Since(since), hold)
		}
		if !since.IsZero() && time.Since(since) > hold+5*time.Second {
			break
		}
		if bounded && time.Now().After(end) {
			t.Fatalf("gave up waiting for envoy_marks_reconcile_held{step=%q,key=%q} to hold past %s", step, key, hold)
		}
		testwait.Pause(500 * time.Millisecond)
	}
	fired, err := JudgeRule(crcReconcileHeldRule(t), hold, samples)
	if err != nil {
		t.Fatalf("judge %s over %d samples: %v", service.ReconcileHeldSeries, len(samples), err)
	}
	return fired
}

// copy rules CR48: make wake-key listed but unreadable while the setting names the marks-on object;
// then again under none. Pass: row 15's hour alert names it. With the object named, fan-out purges it
// after the hour and partition 0 creates it again with first_wake_owed set. Under none, fan-out
// removes nothing, raises planted_key, and holds as for a listed wake-key under none. The purge's
// hour is stated here at twice the alert's, so the alert, judged by markcheck.JudgeRule at the
// checks' ReconcileHeld, fires before the purge clears its hold.
func TestMarksVCopy15CR48(t *testing.T) {
	t.Parallel()
	if !t.Run("the setting names the marks-on object", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		r.PutFanoutValue(t, native.WakeKeyKey, []byte("not a wake-key"))
		hold := newCRCStepHold("restore-wake")
		opts := r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}})
		opts.Marks.UnreadablePurgeAfter = 2 * r.Settings.ReconcileHeld
		f := r.StartFanout(t, 0, opts)
		t.Cleanup(hold.Release)
		if !crcJudgeHeld(t, f, "reconcile_put", native.WakeKeyKey, r.Settings.ReconcileHeld) {
			t.Fatalf("%s, its series naming the unreadable wake-key past the rule's for %s, does not fire", service.ReconcileHeldSeries, r.Settings.ReconcileHeld)
		}
		testwait.Receive(t, "partition 0 to purge the unreadable wake-key after its hour and create it again", hold.reached)
		if v, _, ok := crcWakeKeyRead(t, r); !ok || !v.FirstWakeOwed {
			t.Fatalf("after the purge wake-key reads %+v (found %t), want it created again with first_wake_owed set", v, ok)
		}
		hold.Release()
		crcAwaitFirstWakePaid(t, r, "the re-created key's wake", 1, nativeaccounts.RigOwner)
	}) {
		return
	}
	if !t.Run("under none", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		rev := r.PutFanoutValue(t, native.WakeKeyKey, []byte("not a wake-key"))
		opts := crcNoneOptions(t, r, "fanout-a", CopyHooks{})
		opts.Marks.UnreadablePurgeAfter = 2 * r.Settings.ReconcileHeld
		f := r.StartFanout(t, 0, opts)
		crcAwaitPlanted(t, f, "planted_key naming the unreadable wake-key under none", native.WakeKeyKey)
		crcAwaitNeverOnSettle(t, r, 0)
		if !crcJudgeHeld(t, f, "planted_key", native.WakeKeyKey, r.Settings.ReconcileHeld) {
			t.Fatalf("%s, its series naming the unreadable wake-key under none past the rule's for %s, does not fire", service.ReconcileHeldSeries, r.Settings.ReconcileHeld)
		}
		testwait.Pause(time.Until(time.Now().Add(r.Settings.ReconcileHeld)))
		crcRequireKept(t, r, "the unreadable wake-key under none past its purge's hour", map[string]uint64{native.WakeKeyKey: rev})
		if got := f.ReconcileHeld(t, 0, "reconcile_put", native.WakeKeyKey); got != 0 {
			t.Fatalf("under none the unreadable wake-key is held at the purge's step (%v), want it held as planted alone", got)
		}
	}) {
		return
	}
}

// copy rules CR49: let two owners of partition 0 race to create wake-key, so one create is refused,
// while partitions meet copies that need wakes before the key reads. Pass: no partition sets a wake
// id before the key reads; the refused creator reads the stored key and uses it; each wake is stored
// once. The copies are a marked session's in partition 1 after an empty start of envoy_fanout, which
// lost wake-key; the first owner's creates, its loop's and its reconcile's (reconcile-gen stands in
// envoy_session_marks), are held, the owner frozen, and released once the second owner's create has
// landed. Each wake of the session after the empty start must carry an id keyed by the
// stored key, its copy wake's or a re-wake's of an interval the case spans, each id once.
func TestMarksVCopy15CR49(t *testing.T) {
	t.Parallel()
	start := time.Now()
	r := StartRig(t, RigOptions{Partitions: 2})
	owner := nativeaccounts.RigOwner
	lane := native.OwnerWakePrefix + owner
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-0"))
	r.AwaitMarksOn(t, f)
	marked := crcContext(t, r, r.SessionIn(t, "ses_cr49_marked", 1))
	markApplied(t, r, marked.SID, 1, 1)
	rec, _, _ := r.RecordAt(t, marked.SID)
	f.Stop(t)
	identity := id.New()
	fanouttest.RecreateBucket(t, r.Ops, native.FanoutBucket, r.partitions, identity, "empty-start-"+identity)
	before := len(crcLaneWakeIDs(t, r, owner, marked.SID))

	hold := newCRCStepHold("wake-key-create")
	hold.every = true
	a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}}))
	t.Cleanup(hold.Release)
	testwait.Receive(t, "the first owner of partition 0 to reach its create of wake-key", hold.reached)
	testwait.Until(t, "the first owner to run partition 1", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, slices.Contains(owned, 1)
	})
	mail := crcMail(t, r, marked.SID, "before wake-key reads")
	crcRequireCopied(t, r, marked, mail)
	crcRequireNever(t, crcQuiet, "a wake stored before wake-key reads", func() (string, bool) {
		ids := crcLaneWakeIDs(t, r, owner, marked.SID)
		return fmt.Sprintf("the wakes %q of %s, %d before the empty start", ids, marked.SID, before), len(ids) != before
	})
	deposed := a.Proxy.RecordPublishes(native.OwnerWakePrefix)
	a.Proxy.Freeze()
	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
	key := crcAwaitFirstWakePaid(t, r, "the second owner's create and its wake", 1, owner)
	r.AwaitRuns(t, b, 1)
	unkeyed := func() (string, bool) {
		ids := crcLaneWakeIDs(t, r, owner, marked.SID)[before:]
		rewake := r.Settings.ReWake
		for i, got := range ids {
			keyed := got == marks.WakeID(key.Key[:], marked.SID, lane, rec.Source.Seq, mail)
			for n := start.UnixNano() / int64(rewake); !keyed && n <= time.Now().Add(rewake).UnixNano()/int64(rewake); n++ {
				keyed = got == marks.RewakeID(key.Key[:], marked.SID, lane, rec.Source.Seq, n)
			}
			if !keyed || slices.Contains(ids[:i], got) {
				return fmt.Sprintf("the wake %s of %s, keyed by the stored key %t, among %q after the empty start (key %x)", got, marked.SID, keyed, ids, key.Key), true
			}
		}
		return "", false
	}
	testwait.Until(t, "a wake of "+marked.SID+" once wake-key reads", func() ([]string, bool) {
		ids := crcLaneWakeIDs(t, r, owner, marked.SID)
		return ids, len(ids) > before
	})
	if what, bad := unkeyed(); bad {
		t.Fatalf("once wake-key reads: %s", what)
	}
	want := crcWakeIDs(crcRestoreWakes(t, r, owner))
	hold.Release()
	a.Proxy.Restore()
	crcRequireNever(t, crcQuiet, "a wake keyed apart from the stored key after the refused create", func() (string, bool) {
		if what, bad := unkeyed(); bad {
			return what, true
		}
		restored, sent := crcWakeIDs(crcRestoreWakes(t, r, owner)), crcPublishedRestoreWakes(deposed)
		bad := !slices.Equal(restored, want)
		for _, id := range sent {
			bad = bad || !slices.Contains(want, id)
		}
		return fmt.Sprintf("restore wakes %v (want %v), the refused creator sent %v (key %x)", restored, want, sent, key.Key), bad
	})
}

// copy rules CR51: crash partition 0's owner after it stores the restore wake and before it writes
// marks-reconciled; separately, after the wake for a new identity of envoy_session_ends and before
// the ends-identity records. Pass: the change stays visible after the restart, and the wake is
// stored again.
func TestMarksVCopy15CR51(t *testing.T) {
	t.Parallel()
	owner := nativeaccounts.RigOwner
	t.Run("after the wake and before marks-reconciled", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		hold := newCRCStepHold("marks-reconciled")
		hold.armed.Store(false)
		a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}}))
		t.Cleanup(hold.Release)
		r.AwaitMarksOn(t, a)
		key, _, _ := crcWakeKeyRead(t, r)
		snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
		hold.armed.Store(true)
		fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.Proxy}}).Lift()
		testwait.Receive(t, "partition 0 to reach marks-reconciled after the restore", hold.reached)
		marksID := r.StreamIdentity(t, "KV_"+native.MarksBucket)
		want := marks.RestoreWakeID(key.Key[:], owner, native.MarksBucket, marksID)
		if ids := crcWakeIDs(crcRestoreWakes(t, r, owner)); !slices.Contains(ids, want) {
			t.Fatalf("at marks-reconciled the owner's lane holds the restore wakes %v, want the new identity's %s stored first", ids, want)
		}
		a.Crash(t, hold.Release)
		if m, _ := r.Reconciled(t); m.MarksStreamID == marksID {
			t.Fatalf("marks-reconciled names the new identity %s after the crash, want the change still visible", marksID)
		}
		_, sent := crcRecordedFrom(t, r, 1, "fanout-b", CopyHooks{})
		testwait.Until(t, "the next owner storing the restore wake "+want+" again", func() ([]string, bool) {
			ids := crcPublishedRestoreWakes(sent)
			return ids, slices.Contains(ids, want)
		})
		r.AwaitReconciled(t, "marks-reconciled naming the new identity", func(m native.MarksReconciled) bool { return m.MarksStreamID == marksID })
	})
	t.Run("after an ends-only wake and before the ends-identity records", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		hold := newCRCStepHold("ends-identity")
		hold.armed.Store(false)
		a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{AtZeroStep: hold.hook}}))
		t.Cleanup(hold.Release)
		r.AwaitMarksOn(t, a)
		key, _, _ := crcWakeKeyRead(t, r)
		hold.armed.Store(true)
		ends := id.New()
		fanouttest.RecreateBucket(t, r.Ops, native.EndsBucket, r.partitions, ends, "recreate-ends-"+ends)
		testwait.Receive(t, "partition 0 to reach the ends-identity records", hold.reached)
		want := marks.RestoreWakeID(key.Key[:], owner, native.EndsBucket, ends)
		if ids := crcWakeIDs(crcRestoreWakes(t, r, owner)); !slices.Contains(ids, want) {
			t.Fatalf("at the ends-identity records the owner's lane holds the restore wakes %v, want the new identity's %s stored first", ids, want)
		}
		a.Crash(t, hold.Release)
		for _, bucket := range []string{native.FanoutBucket, native.MarksBucket} {
			if got := crcIdentity(t, r, bucket, native.EndsIdentityKey); got == ends {
				t.Fatalf("ends-identity of %s names the new identity after the crash, want the change still visible", bucket)
			}
		}
		_, sent := crcRecordedFrom(t, r, 1, "fanout-b", CopyHooks{})
		testwait.Until(t, "the next owner storing the ends wake "+want+" again", func() ([]string, bool) {
			ids := crcPublishedRestoreWakes(sent)
			return ids, slices.Contains(ids, want)
		})
		for _, bucket := range []string{native.FanoutBucket, native.MarksBucket} {
			testwait.Until(t, "ends-identity of "+bucket+" naming the new identity", func() (string, bool) {
				got := crcIdentity(t, r, bucket, native.EndsIdentityKey)
				return got, got == ends
			})
		}
	})
}

// copy rules CR53: put an owner's end key before a repair of envoy_session_marks alone, unapplied,
// so the copy lacks it; repair; let the owner's stand-in republish at the restore wake. Pass:
// partition 0's owner stores the restore wake after the reconcile; fan-out applies the republished
// end, and the mark ends. The case reads the restore wake on the owner's lane and the stand-in's
// republished end key, not the mark's end alone: with no wake the end still applies from its stored
// key.
func TestMarksVCopy15CR53(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr53"
	crcContext(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	f.Stop(t)
	first, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1)
	if err != nil {
		t.Fatalf("the owner's end of %s: %v", sid, err)
	}
	fanouttest.RestoreMarks(t, r.Ops, backup, fanouttest.RestoreMarksOptions{MarksAlone: true}).Lift()
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	marksID := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	awaitRestoreWake(t, r, nativeaccounts.RigOwner, marksID)
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	ends := "KV_" + native.EndsBucket
	testwait.Until(t, "the owner's stand-in to republish its end at the restore wake", func() (uint64, bool) {
		msg, err := r.Ops.Leader(ends).LastBySubject(testnats.Context(t), ends, "$KV."+native.EndsBucket+"."+key)
		if err != nil {
			return 0, false
		}
		return msg.Sequence, msg.Sequence > first.Seq
	})
	awaitRecord(t, r, "the republished end to end the mark", sid, endedBy(native.MarkEndCaseA, 1))
}

// crcEndKey is the rig owner's end key of sid, its .op form where operator.
func crcEndKey(t *testing.T, sid string, operator bool) string {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, operator)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	return key
}

// crcMarkKey is the rig owner's mark subject of sid, a mark answer's echoed key.
func crcMarkKey(t *testing.T, sid string) string {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	return subject
}

// crcAwaitEndAnswer waits for the nth answer on the rig owner's lane whose echo names the end key
// key of sid, counting from 1, and answers it.
func crcAwaitEndAnswer(t *testing.T, r *Rig, what, sid, key string, nth int) native.EndAnswer {
	t.Helper()
	return testwait.Until(t, what, func() (native.EndAnswer, bool) {
		var of []native.EndAnswer
		for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
			if a.Echo.Key == key {
				of = append(of, a.EndAnswer)
			}
		}
		if len(of) < nth {
			return native.EndAnswer{}, false
		}
		return of[nth-1], true
	})
}

// crcOwnerEnd has the rig's owner stand-in put sid's end of kind at n of binding.
func crcOwnerEnd(t *testing.T, r *Rig, sid, kind string, binding, n uint64) fanouttest.EndPut {
	t.Helper()
	put, err := r.Owner.End(testnats.Context(t), sid, kind, binding, n)
	if err != nil {
		t.Fatalf("the owner's end (%s) of %s at N %d of binding %d: %v", kind, sid, n, binding, err)
	}
	return put
}

// crcRequests stands in for the owner's record of the requests it awaits an answer to, cleared by
// each answer's echo alone: an end by its key, binding generation, N and case, and a mark by its key,
// binding generation, N and publication id.
type crcRequests struct {
	pending map[string]bool
	cleared map[string]bool
}

func newCRCRequests() *crcRequests {
	return &crcRequests{pending: map[string]bool{}, cleared: map[string]bool{}}
}

func crcEndRequest(e native.EndEcho) string {
	return fmt.Sprintf("end %s binding %d N %d case %s", e.Key, e.BindingGeneration, e.N, e.Case)
}

func crcMarkRequest(e native.MarkEcho) string {
	return fmt.Sprintf("mark %s binding %d N %d id %s", e.Key, e.BindingGeneration, e.N, e.PublicationID)
}

func (q *crcRequests) sent(request string) { q.pending[request] = true }

// answered clears the one request echo names; it fails the test where echo names no request sent.
func (q *crcRequests) answered(t *testing.T, echo string) {
	t.Helper()
	switch {
	case q.pending[echo]:
		delete(q.pending, echo)
		q.cleared[echo] = true
	case q.cleared[echo]:
	default:
		t.Fatalf("an answer echoes %q, which names no request the owner sent; awaiting %v", echo, slices.Sorted(maps.Keys(q.pending)))
	}
}

// copy rules CR67: stop fan-out; put an operator's (b) of N and then the owner's (a) of N; start
// fan-out. Separately: hold an owner's (a) of N, replace it by (b) of N, and deliver a delayed answer
// to (a); re-mark at N+1 and deliver a late answer to the mark of N. Pass: fan-out applies (b) and
// answers each key with its own echo (key, binding generation, N, case), each reporting "ended
// (b)"; the delayed answer echoes (a); the late mark answer echoes the mark's key, binding
// generation, N and publication id. The owner's stand-in clears only the request each echo names.
// The re-mark is the owner's own, not one a restore wake prompts.
func TestMarksVCopy15CR67(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	ctx := testnats.Context(t)
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const both, held, late = "ses_cr67_both", "ses_cr67_held", "ses_cr67_late"
	for _, sid := range []string{both, held, late} {
		crcContext(t, r, sid)
	}
	for _, sid := range []string{both, held} {
		markApplied(t, r, sid, 1, 1)
	}
	f.Stop(t)

	q := newCRCRequests()
	opKey, bothKey, heldKey := crcEndKey(t, both, true), crcEndKey(t, both, false), crcEndKey(t, held, false)
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, both, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end (b) of %s: %v", both, err)
	}
	q.sent(crcEndRequest(native.EndEcho{Key: opKey, BindingGeneration: 1, N: 2, Case: native.MarkEndCaseB}))
	crcOwnerEnd(t, r, both, native.MarkEndCaseA, 1, 2)
	q.sent(crcEndRequest(native.EndEcho{Key: bothKey, BindingGeneration: 1, N: 2, Case: native.MarkEndCaseA}))
	hooks := fanouttest.NewMarkHooks()
	f = r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-b", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, f)
	for _, row := range []struct {
		key, endCase string
	}{{opKey, native.MarkEndCaseB}, {bothKey, native.MarkEndCaseA}} {
		a := crcAwaitEndAnswer(t, r, "the answer to "+row.key, both, row.key, 1)
		want := native.EndEcho{Key: row.key, BindingGeneration: 1, N: 2, Case: row.endCase}
		if a.Echo != want || a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: native.MarkEndCaseB, N: 2}) {
			t.Errorf("%s is answered %+v, want its own echo %+v reporting ended (b) at 2", row.key, a, want)
		}
		q.answered(t, crcEndRequest(a.Echo))
	}
	awaitRecord(t, r, "the operator's end (b) applied", both, endedBy(native.MarkEndCaseB, 2))

	hold := hooks.HoldRecordWrite(held)
	t.Cleanup(hold.Release)
	crcOwnerEnd(t, r, held, native.MarkEndCaseA, 1, 1)
	echoA := native.EndEcho{Key: heldKey, BindingGeneration: 1, N: 1, Case: native.MarkEndCaseA}
	q.sent(crcEndRequest(echoA))
	testwait.Receive(t, "the end (a)'s record write to be held", hold.Held())
	crcOwnerEnd(t, r, held, native.MarkEndCaseB, 1, 1)
	echoB := native.EndEcho{Key: heldKey, BindingGeneration: 1, N: 1, Case: native.MarkEndCaseB}
	q.sent(crcEndRequest(echoB))
	hold.Release()
	delayed := crcAwaitEndAnswer(t, r, "the delayed answer to the held end (a)", held, heldKey, 1)
	if delayed.Echo != echoA || delayed.Ended == nil || *delayed.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
		t.Errorf("the delayed answer to the held end (a) is %+v, want its own echo %+v, ended (a) at 1", delayed, echoA)
	}
	q.answered(t, crcEndRequest(delayed.Echo))
	if !q.pending[crcEndRequest(echoB)] {
		t.Errorf("the delayed answer to (a) cleared the end (b) that replaced it: awaiting %v", slices.Sorted(maps.Keys(q.pending)))
	}
	replaced := crcAwaitEndAnswer(t, r, "the answer to the end (b) that replaced the held end (a)", held, heldKey, 2)
	if replaced.Echo != echoB || replaced.Ended == nil || *replaced.Ended != (native.MarkEndReport{Case: native.MarkEndCaseB, N: 1}) {
		t.Errorf("the end (b) that replaced the held end (a) is answered %+v, want its own echo %+v, ended (b) at 1", replaced, echoB)
	}
	q.answered(t, crcEndRequest(replaced.Echo))

	for n := uint64(1); n <= 2; n++ {
		id, _ := r.Mark(t, late, 1, n)
		q.sent(crcMarkRequest(native.MarkEcho{Key: crcMarkKey(t, late), BindingGeneration: 1, N: n, PublicationID: id}))
		a := r.AwaitAnswer(t, late, id)
		if a.Applied == nil {
			t.Fatalf("the mark of %s at N %d is answered %+v, want applied", late, n, a.MarkAnswer)
		}
		q.answered(t, crcMarkRequest(a.Echo))
	}
	id, _ := r.Mark(t, late, 1, 1)
	echo := native.MarkEcho{Key: crcMarkKey(t, late), BindingGeneration: 1, N: 1, PublicationID: id}
	q.sent(crcMarkRequest(echo))
	a := r.AwaitAnswer(t, late, id)
	if a.Echo != echo || a.Stale == nil || a.Stale.StandingN != 2 {
		t.Errorf("the late mark of N 1 is answered %+v, want stale at 2 with its own echo %+v", a.MarkAnswer, echo)
	}
	q.answered(t, crcMarkRequest(a.Echo))
	if len(q.pending) != 0 {
		t.Errorf("once every answer came the owner still awaits %v", slices.Sorted(maps.Keys(q.pending)))
	}
}

// crcShortKeeps are holder's options with EndKeyKeep and the tombstone keep stated at endKeep and
// tombstoneKeep, so a record ended in the case is deleted and its tombstone removed within it.
func crcShortKeeps(r *Rig, holder string, h CopyHooks, endKeep, tombstoneKeep time.Duration) service.Options {
	opts := r.HookedFanoutOptions(holder, h)
	opts.Marks.EndKeyKeep, opts.Marks.TombstoneKeep = endKeep, tombstoneKeep
	return opts
}

// crcAwaitTombstone waits until sid's record is deleted and its copy is a tombstone, and answers it.
func crcAwaitTombstone(t *testing.T, r *Rig, what, sid string) native.MarkTombstone {
	t.Helper()
	c := testwait.Until(t, what, func() (native.MarkCopy, bool) {
		c, _, ok := r.MarkCopyOf(t, sid)
		_, _, recorded := r.RecordAt(t, sid)
		return c, ok && c.Tombstone != nil && !recorded
	})
	return *c.Tombstone
}

// copy rules CR68: end a mark by (c) and send an end of N; delete a record and send an end of N
// while its tombstone stands; send an end after the tombstone has gone. Pass: the answers echo each
// end and report "ended (c)", "removed" with the tombstone's binding generation and N, and "absent".
// EndKeyKeep and the tombstone keep are stated here at 30 seconds and two minutes of a record run, so
// the ended record is deleted, and its tombstone removed, within the case.
func TestMarksVCopy15CR68(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, r.AtScale(t, 30*time.Second), r.AtScale(t, 2*time.Minute)))
	r.AwaitMarksOn(t, f)
	const endedC, tombed = "ses_cr68_c", "ses_cr68_tombstone"
	retired := crcContext(t, r, endedC)
	crcContext(t, r, tombed)
	markApplied(t, r, endedC, 1, 1)
	markApplied(t, r, tombed, 1, 1)

	retired.Retire()
	awaitRecord(t, r, "the end (c) of "+endedC, endedC, endedBy(native.MarkEndCaseC, 1))
	key := crcEndKey(t, endedC, false)
	crcOwnerEnd(t, r, endedC, native.MarkEndCaseA, 1, 1)
	a := crcAwaitEndAnswer(t, r, "the answer to an end at a record ended (c)", endedC, key, 1)
	if want := (native.EndEcho{Key: key, BindingGeneration: 1, N: 1, Case: native.MarkEndCaseA}); a.Echo != want || a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: native.MarkEndCaseC, N: 1}) {
		t.Errorf("an end at a record ended (c) is answered %+v, want its own echo %+v reporting ended (c) at 1", a, want)
	}

	key = crcEndKey(t, tombed, false)
	crcOwnerEnd(t, r, tombed, native.MarkEndCaseA, 1, 1)
	crcAwaitEndAnswer(t, r, "the answer to the end that ends "+tombed, tombed, key, 1)
	tomb := crcAwaitTombstone(t, r, tombed+"'s record deleted at its keep, its tombstone standing", tombed)
	testwait.Until(t, "the end key of "+tombed+" deleted at its keep", func() (bool, bool) {
		_, ok := r.lastAt(t, "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+key)
		return ok, !ok
	})
	crcOwnerEnd(t, r, tombed, native.MarkEndCaseA, 1, 1)
	a = crcAwaitEndAnswer(t, r, "the answer to an end at a tombstone", tombed, key, 2)
	if want := (native.EndEcho{Key: key, BindingGeneration: 1, N: 1, Case: native.MarkEndCaseA}); a.Echo != want || a.Removed == nil || *a.Removed != (native.EndRemoved{BindingGeneration: tomb.BindingGeneration, N: tomb.N}) || tomb.N != 1 {
		t.Errorf("an end at the tombstone %+v is answered %+v, want its own echo %+v reporting removed at binding %d, N 1", tomb, a, want, tomb.BindingGeneration)
	}
	testwait.Until(t, "the tombstone of "+tombed+" removed at its keep", func() (bool, bool) {
		_, _, ok := r.MarkCopyOf(t, tombed)
		return ok, !ok
	})
	crcOwnerEnd(t, r, tombed, native.MarkEndCaseA, 1, 1)
	a = crcAwaitEndAnswer(t, r, "the answer to an end with no record and no copy", tombed, key, 3)
	if want := (native.EndEcho{Key: key, BindingGeneration: 1, N: 1, Case: native.MarkEndCaseA}); a.Echo != want || !a.Absent {
		t.Errorf("an end with no record and no copy is answered %+v, want its own echo %+v reporting absent", a, want)
	}
}

// copy rules CR69: send an owner's end (a) of 7 to a standing mark of 8 of its binding; an end whose
// binding matches neither the record nor a context of that binding; a mark of N to a standing mark of
// N+1. Pass: each answer is "stale" and echoes its request: the end (a) of 7 with "standing at 8";
// the other binding; the mark's key, binding, N and publication id with "standing at N+1".
func TestMarksVCopy15CR69(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const eight, unnamed = "ses_cr69_eight", "ses_cr69_unnamed"
	crcContext(t, r, eight)
	crcContext(t, r, unnamed)
	markApplied(t, r, eight, 1, 8)
	markApplied(t, r, unnamed, 1, 1)

	key := crcEndKey(t, eight, false)
	crcOwnerEnd(t, r, eight, native.MarkEndCaseA, 1, 7)
	a := crcAwaitEndAnswer(t, r, "the answer to the end (a) of 7 at a standing 8", eight, key, 1)
	if want := (native.EndEcho{Key: key, BindingGeneration: 1, N: 7, Case: native.MarkEndCaseA}); a.Echo != want || a.Stale == nil || a.Stale.StandingN != 8 {
		t.Errorf("the end (a) of 7 at a standing 8 is answered %+v, want stale at 8 with its own echo %+v", a, want)
	}

	key = crcEndKey(t, unnamed, false)
	crcOwnerEnd(t, r, unnamed, native.MarkEndCaseA, 9, 1)
	a = crcAwaitEndAnswer(t, r, "the answer to an end of a binding nothing names", unnamed, key, 1)
	if want := (native.EndEcho{Key: key, BindingGeneration: 9, N: 1, Case: native.MarkEndCaseA}); a.Echo != want || a.Stale == nil {
		t.Errorf("an end of binding 9, which neither the record nor a context names, is answered %+v, want stale with its own echo %+v", a, want)
	}

	id, _ := r.Mark(t, eight, 1, 7)
	m := r.AwaitAnswer(t, eight, id)
	if want := (native.MarkEcho{Key: crcMarkKey(t, eight), BindingGeneration: 1, N: 7, PublicationID: id}); m.Echo != want || m.Stale == nil || m.Stale.StandingN != 8 {
		t.Errorf("a mark of 7 at a standing 8 is answered %+v, want stale at 8 with its own echo %+v", m.MarkAnswer, want)
	}
	for sid, n := range map[string]uint64{eight: 8, unnamed: 1} {
		if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil || rec.N != n {
			t.Errorf("after the stale requests %s's record reads %+v (found %t), want it standing at %d", sid, rec, ok, n)
		}
	}
}

// copy rules CR73: end a record by end (a) and delete it; then restore envoy_fanout alone from a
// backup whose copy shows that record ended. Separately, end and delete a record, then restore
// envoy_fanout alone from a backup whose copy shows it standing. After each reconcile, send a late
// mark of that binding at the record's N. Pass: each reconcile writes a tombstone. The first holds
// case a and the record's N, and its late mark is answered ended with case a and that N. The second
// holds case b, and its late mark is answered ended with case b and that N. Each tombstone's
// deleted_at is the reconcile's time. One restore serves both runs: its backup holds the first
// record ended and the second standing. EndKeyKeep is stated here at 30 seconds of a record run, so
// both records are deleted within the case.
func TestMarksVCopy15CR73(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, r.AtScale(t, 30*time.Second), r.Settings.TombstoneKeep))
	r.AwaitMarksOn(t, f)
	const ended, standing = "ses_cr73_ended", "ses_cr73_standing"
	for _, sid := range []string{ended, standing} {
		crcContext(t, r, sid)
		markApplied(t, r, sid, 1, 3)
	}
	crcOwnerEnd(t, r, ended, native.MarkEndCaseA, 1, 3)
	awaitRecord(t, r, "the end (a) of "+ended, ended, endedBy(native.MarkEndCaseA, 3))
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	for _, sid := range []string{ended, standing} {
		if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record == nil || (sid == ended) != (c.Record.Ended != nil) {
			t.Fatalf("the backup's copy of %s reads %+v (found %t), want it %s", sid, c, ok, map[bool]string{true: "ended", false: "standing"}[sid == ended])
		}
	}
	crcOwnerEnd(t, r, standing, native.MarkEndCaseA, 1, 3)
	awaitRecord(t, r, "the end (a) of "+standing, standing, endedBy(native.MarkEndCaseA, 3))
	for _, sid := range []string{ended, standing} {
		crcAwaitTombstone(t, r, sid+"'s record deleted at its keep", sid)
	}
	f.Stop(t)

	restored := r.RestoreFanout(t, backup)
	start := time.Now()
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	reconciled := time.Now()
	if got := r.StreamIdentity(t, "KV_"+native.FanoutBucket); got != restored {
		t.Fatalf("envoy_fanout's identity is %s, want the restore's %s", got, restored)
	}
	for sid, endCase := range map[string]string{ended: native.MarkEndCaseA, standing: native.MarkEndCaseB} {
		c, _, ok := r.MarkCopyOf(t, sid)
		if !ok || c.Tombstone == nil || c.Tombstone.Case != endCase || c.Tombstone.N != 3 || c.Tombstone.BindingGeneration != 1 {
			t.Errorf("after the restore %s's copy reads %+v (found %t), want the reconcile's tombstone of case %s at N 3", sid, c, ok, endCase)
			continue
		}
		if at := c.Tombstone.DeletedAt; at.Before(start.Add(-time.Second)) || at.After(reconciled.Add(time.Second)) {
			t.Errorf("the reconcile's tombstone of %s holds deleted_at %v, want the reconcile's time, between %v and %v", sid, at, start, reconciled)
		}
		if rec, _, ok := r.RecordAt(t, sid); ok {
			t.Errorf("after the restore %s's record came back: %+v", sid, rec)
		}
		id, _ := r.Mark(t, sid, 1, 3)
		a := r.AwaitAnswer(t, sid, id)
		if a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: endCase, N: 3}) {
			t.Errorf("the late mark of %s at N 3 is answered %+v, want ended (%s) at 3", sid, a.MarkAnswer, endCase)
		}
	}
}

// crcBound stores sources in partition until fan-out's checkpoint passes p: a mark whose write is
// held there is settled with no answer at INFRA-8633's batch bound, the rig's Batch of decided
// sources above the checkpoint, and the checkpoint then passes it.
func crcBound(t *testing.T, r *Rig, partition uint32, p uint64) {
	t.Helper()
	filler := r.SessionIn(t, "ses_crc_bound", partition)
	for i := range 2 * 16 {
		crcMail(t, r, filler, fmt.Sprintf("toward the batch bound %d", i))
	}
	testwait.Until(t, fmt.Sprintf("partition %d's checkpoint to pass the held mark at %d at the batch bound", partition, p), func() (uint64, bool) {
		got := r.Checkpoint(t, partition)
		return got, got > p
	})
}

// crcHeldMark publishes the rig owner's mark of sid at n of binding with its record write held by
// hooks between the copy and the record, and answers the copy's record, the mark's P and the hold.
func crcHeldMark(t *testing.T, r *Rig, hooks *fanouttest.MarkHooks, sid string, binding, n uint64) (native.MarkRecord, uint64, *fanouttest.Hold) {
	t.Helper()
	hold := hooks.HoldRecordWrite(sid)
	t.Cleanup(hold.Release)
	_, p := r.Mark(t, sid, binding, n)
	testwait.Receive(t, fmt.Sprintf("the record put of %s's mark at N %d held", sid, n), hold.Held())
	c, _, ok := r.MarkCopyOf(t, sid)
	if !ok || c.Record == nil || c.Record.N != n {
		t.Fatalf("with the record put held %s's copy reads %+v (found %t), want its mark of N %d", sid, c, ok, n)
	}
	return *c.Record, p, hold
}

// crcLatePut sends rec as a deposed owner's record put of sid expecting revision last, as the old
// owner's put in flight reaches envoy_session_marks once the owner it served is gone, and answers
// the stream's answer.
func crcLatePut(t *testing.T, r *Rig, sid string, rec native.MarkRecord, last uint64) error {
	t.Helper()
	msg := &natsgo.Msg{
		Subject: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid,
		Data:    encoded(t, "the late record of "+sid, rec, native.EncodeMarkRecord),
		Header:  natsgo.Header{jetstream.ExpectedLastSubjSeqHeader: []string{fmt.Sprint(last)}},
	}
	_, err := r.Ops.JetStream("KV_"+native.MarksBucket).PublishMsg(testnats.Context(t), msg)
	return err
}

// crcAwaitWrittenBack waits until f's view of sid stands pending on a written-back mark of N n.
func crcAwaitWrittenBack(t *testing.T, r *Rig, f *Fanout, sid string, n uint64) marks.PendingWrittenBack {
	t.Helper()
	partition := native.FanoutPartition(sid, r.partitions)
	return testwait.Until(t, fmt.Sprintf("%s's view of %s to stand pending on the written-back mark of N %d", f.Holder, sid, n), func() (marks.PendingWrittenBack, bool) {
		owner := f.Owner(partition)
		if owner == nil {
			return marks.PendingWrittenBack{}, false
		}
		wb, ok := owner.MarkPending(sid).(marks.PendingWrittenBack)
		return wb, ok && wb.Mark.N == n
	})
}

// crcRequirePendingAlone fails the test unless sid's copy is the key holding the written-back mark
// of N n as pending alone and no record of sid stands.
func crcRequirePendingAlone(t *testing.T, r *Rig, what, sid string, n uint64) {
	t.Helper()
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record != nil || c.Tombstone != nil || c.Pending == nil || c.Pending.N != n {
		t.Fatalf("%s: %s's copy reads %+v (found %t), want the key holding the create of N %d as pending alone", what, sid, c, ok, n)
	}
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Fatalf("%s: %s's record reads %+v, want none: a key that holds pending alone is never written forward", what, sid, rec)
	}
}

// crcFillMarks fills envoy_session_marks to its byte limit with filler keys, as the lowest tests'
// fillMarks does, largest first within the stream's message size, leaving no room for a record put,
// and answers the fillers' sequences.
func crcFillMarks(t *testing.T, r *Rig) []uint64 {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	js := r.Ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read %s's state: %v", stream, err)
	}
	if info.Config.MaxBytes <= 0 {
		t.Fatalf("%s has no byte limit to fill", stream)
	}
	chunk := max(int(info.Config.MaxMsgSize)-512, 1<<10)
	var seqs []uint64
	n := 0
	for _, size := range []int{chunk, 1 << 10, 64, 1} {
		for ; ; n++ {
			ack, err := js.Publish(testnats.Context(t), fmt.Sprintf("$KV.%s.filler.%d", native.MarksBucket, n), make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler in %s: %v", stream, err)
				}
				break
			}
			seqs = append(seqs, ack.Sequence)
		}
	}
	return seqs
}

// crcFreeMarks deletes the fillers at seqs from envoy_session_marks, as the operator frees room.
func crcFreeMarks(t *testing.T, r *Rig, seqs []uint64) {
	t.Helper()
	for _, seq := range seqs {
		r.DeleteMessage(t, "KV_"+native.MarksBucket, seq)
	}
}

// crcRetireByRequest commits c's retirement as catch-up does at an owner's request: retired, with
// the request's term and revision as its retirement member.
func crcRetireByRequest(t *testing.T, c *fanouttest.HeadContext, req listenerwire.CatchupOwnerRetirementRequest) {
	t.Helper()
	head := c.Head()
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: req.Term, Revision: req.Revision}
	head.Change = listenerwire.CatchupHeadChange{ID: strings.ReplaceAll(id.New(), "-", "")[:32], Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	c.Write(head)
}

// crcRetired is the move tool's retire of a session, once it answered.
type crcRetired struct {
	replies []native.MoveBackReply
	err     error
}

// crcStartRetire sends the move tool's retire of c's session in the background, and answers the
// channel its outcome comes on.
func crcStartRetire(t *testing.T, r *Rig, c *fanouttest.HeadContext) <-chan crcRetired {
	t.Helper()
	done := make(chan crcRetired, 1)
	tool := r.Rig.MoveTool(t, 0)
	go func() {
		replies, err := tool.Retire(testnats.Context(t), c.SID, "run-"+c.SID)
		done <- crcRetired{replies, err}
	}()
	return done
}

// crcRetire commits c's retirement as catch-up commits one an owner requested, with the owner's term
// and the head key's revision as its retirement member, waits until fan-out's value of c holds it
// retired, the heads view holding the retirement, then sends the move tool's retire of c's session
// in the background and answers the channel its outcome comes on.
func crcRetire(t *testing.T, r *Rig, c *fanouttest.HeadContext) <-chan crcRetired {
	t.Helper()
	crcRetireHead(t, r, c)
	return crcStartRetire(t, r, c)
}

// crcRetireHead commits c's retirement as crcRetire says, and waits until fan-out's value of c reads
// retired.
func crcRetireHead(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	msg, ok := r.lastAt(t, store.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	if !ok {
		t.Fatalf("%s/%s has no head to retire", c.SID, c.Ctx)
	}
	partition := native.FanoutPartition(c.SID, r.partitions)
	crcRetireByRequest(t, c, listenerwire.CatchupOwnerRetirementRequest{SessionID: c.SID, ContextID: c.Ctx, Term: fanouttest.OwnerTerm(t, r.Ops, partition), Revision: msg.Sequence})
	testwait.Until(t, "fan-out's value of "+c.SID+"/"+c.Ctx+" to read retired", func() (listenerwire.FanoutContextState, bool) {
		v, ok := r.ContextValue(t, c)
		return v, ok && v.Status == listenerwire.FanoutContextStatusRetired
	})
}

// crcEndedM checks sid's record reads ended (m) at n, written at a revision above before, and that
// the owner's lane holds the end (m) answer of sid.
func crcEndedM(t *testing.T, r *Rig, what, sid string, n uint64) {
	t.Helper()
	awaitRecord(t, r, what+": "+sid+" ended (m)", sid, endedBy(native.MarkEndCaseM, n))
	testwait.Until(t, what+": the end (m) answer of "+sid, func() (bool, bool) {
		for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
			if a.Ended != nil && a.Ended.Case == native.MarkEndCaseM && a.Ended.N == n {
				return true, true
			}
		}
		return false, false
	})
}

// copy rules CR37: decide a session's mark and hold its write's outcome; keep the session without
// presence past fan-out's absence bound, with copies waiting. Pass: its absence retirements stop
// while the view is pending, and its wakes are still stored and re-stored.
func TestMarksVCopy15CR37(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	hooks := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr37_pending"
	c := crcContext(t, r, sid)
	registeredAt := time.Now()
	crcRequireCopied(t, r, c, crcMail(t, r, sid, "waiting before the mark"))
	_, _, hold := crcHeldMark(t, r, hooks, sid, 1, 1)
	crcRequireCopy(t, r, c, crcMail(t, r, sid, "waiting while the mark is pending"))
	testwait.Until(t, "the copy wake of "+sid+" while its mark is pending", func() (int, bool) {
		n := len(r.WakesOf(t, nativeaccounts.RigOwner, sid))
		return n, n >= 1
	})
	pendingUntil := time.Now().Add(r.Settings.ReWake + r.Settings.ReWake/4)
	if absent := registeredAt.Add(r.Settings.AbsenceBound + r.Settings.AbsenceBound/4); absent.After(pendingUntil) {
		pendingUntil = absent
	}
	testwait.Until(t, "the pending session to stand past the absence bound and a re-wake interval", func() (string, bool) {
		if asked := crcRetirementsAsked(t, r, 0, sid); len(asked) != 0 {
			t.Fatalf("while %s's mark is pending fan-out asked its contexts %v retired for absence, want none", sid, asked)
		}
		if _, ok := f.Owner(0).MarkPending(sid).(marks.NotPending); ok {
			t.Fatalf("%s's view is no longer pending while its write is held", sid)
		}
		left := time.Until(pendingUntil)
		return fmt.Sprintf("%s left", left), left <= 0
	})
	if wakes := r.WakesOf(t, nativeaccounts.RigOwner, sid); len(wakes) < 2 {
		t.Fatalf("over a re-wake interval of %s while its mark is pending, %s's wakes are %v, want the copy wake stored again", r.Settings.ReWake, sid, wakes)
	}
	if value, kept := r.Kept(t, c); !kept {
		t.Fatalf("past the absence bound while its mark is pending %s's context reads %+v, want it kept", sid, value)
	}
	hold.Release()
	awaitRecord(t, r, "the held record put to land", sid, func(rec native.MarkRecord, ok bool) bool { return ok && rec.N == 1 && rec.Ended == nil })
}

// copy rules CR38: as marks-v-mail (2b), with copies for the partition's other sessions stored
// while the marked session's writes below P are held. Pass: the other sessions' copies are stored
// and their checkpoints move throughout; the marked session's mark applies at once.
func TestMarksVCopy15CR38(t *testing.T) {
	t.Parallel()
	const sid, other = "ses_cr38_held", "ses_cr38_other"
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	otherCtx := crcContext(t, r, other)
	held, open := r.Context(sid, 1, 1), r.Context(sid, 2, 1)
	open.Register()
	r.AwaitItems(t, "before the hold", open, native.MarkerRegistration)
	missing := fanouttest.NoMessageForKey(t, f.Proxy, fanouttest.TopicKey(t, sid, held.Ctx, alpha), testnats.UntilReleased)
	t.Cleanup(missing.Release)
	held.Register(alpha)
	d1, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"held 1"}`))
	if err != nil {
		t.Fatalf("store %s's held message: %v", sid, err)
	}
	testwait.Until(t, "the held context's value to record its hold", func() (listenerwire.FanoutContextState, bool) {
		v, ok := r.ContextValue(t, held)
		return v, ok && v.Cut == nil
	})
	crcRequireCopied(t, r, otherCtx, crcMail(t, r, other, "another session's mail during the hold"))
	if got := r.Items(t, held); len(got) != 0 {
		t.Fatalf("while held, %s's held context's mailbox holds %v, want nothing", sid, got)
	}

	id, p := r.Mark(t, sid, 1, 1)
	awaitRecord(t, r, fmt.Sprintf("the mark at %d applied at once while the session's writes below it are held", p), sid, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.N == 1 && rec.Ended == nil
	})
	for i := range 3 {
		crcRequireCopied(t, r, otherCtx, crcMail(t, r, other, fmt.Sprintf("another session's mail after the mark %d", i)))
	}
	if answers := r.AnswersTo(t, sid, id); len(answers) != 0 {
		t.Fatalf("while %s's writes below the mark are held its mark is answered %+v, want the answer to wait for the hold", sid, answers)
	}
	missing.Release()
	if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("once the hold ends the mark is answered %+v, want applied", answer.MarkAnswer)
	}
	r.AwaitItems(t, "once the hold ends", held, native.MarkerRegistration, CopyOf(d1))
}

// copy rules CR39: refuse a create with no prior and no record, crash before the write-back, and
// restart, so the reconcile's write-back leaves a key that holds only pending. Then give
// envoy_session_marks a new identity; then give envoy_fanout alone a new identity. Pass: the first
// reconcile writes nothing forward from the key, the second writes no tombstone over it, and each
// sets the session's view pending again from it. The create is not refused but held between its
// copy and its record and settled at the batch bound, with the owner then crashed, which leaves the
// same copy of a create with no prior and no record for the restart's reconcile to write back.
func TestMarksVCopy15CR39(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	hooks := fanouttest.NewMarkHooks()
	a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, a)
	const sid = "ses_cr39_pending"
	crcContext(t, r, sid)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	_, p, hold := crcHeldMark(t, r, hooks, sid, 1, 1)
	crcBound(t, r, 0, p)
	a.Crash(t, hold.Release)

	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, b)
	crcAwaitWrittenBack(t, r, b, sid, 1)
	crcRequirePendingAlone(t, r, "after the restart's write-back", sid, 1)

	restoreMarks(t, r, b, backup, fanouttest.RestoreMarksOptions{MarksAlone: true})
	crcAwaitWrittenBack(t, r, b, sid, 1)
	crcRequirePendingAlone(t, r, "after a new identity of envoy_session_marks", sid, 1)
	b.Stop(t)

	restored := r.RestoreFanout(t, fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket))
	c := r.StartFanout(t, 2, r.FanoutOptions("fanout-c"))
	r.AwaitMarksOn(t, c)
	if got := r.StreamIdentity(t, "KV_"+native.FanoutBucket); got != restored {
		t.Fatalf("envoy_fanout's identity is %s, want the restore's %s", got, restored)
	}
	crcAwaitWrittenBack(t, r, c, sid, 1)
	crcRequirePendingAlone(t, r, "after a new identity of envoy_fanout alone", sid, 1)
}

// copy rules CR40: leave a key that holds only pending from a reconcile's write-back of a create
// with no prior. Let the deposed create of that N land and the reconcile of a second restart meet
// it first; separately, let that reconcile meet a record of a later N of that owner. Pass: each
// writes the copy from the record, which removes pending; the core decides the mark from the
// record, applied where a live head names the owner and binding and no end of that N stands,
// otherwise ended; the reconcile does not set the view pending again.
func TestMarksVCopy15CR40(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	hooks := fanouttest.NewMarkHooks()
	a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, a)
	const landed, later = "ses_cr40_landed", "ses_cr40_later"
	crcContext(t, r, landed)
	crcContext(t, r, later)
	deposed, _, holdLanded := crcHeldMark(t, r, hooks, landed, 1, 1)
	_, p, holdLater := crcHeldMark(t, r, hooks, later, 1, 1)
	crcBound(t, r, 0, p)
	a.Crash(t, holdLanded.Release, holdLater.Release)

	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, b)
	for _, sid := range []string{landed, later} {
		crcAwaitWrittenBack(t, r, b, sid, 1)
		crcRequirePendingAlone(t, r, "after the takeover's write-back", sid, 1)
	}
	b.Stop(t)
	if err := crcLatePut(t, r, landed, deposed, 0); err != nil {
		t.Fatalf("the deposed create of %s, with no record standing: %v", landed, err)
	}
	laterN := deposed
	laterN.N, laterN.PublicationID, laterN.Version = 2, strings.Repeat("b", 32), deposed.Version+1
	r.PutMarkRecord(t, later, laterN)

	c := r.StartFanout(t, 2, r.FanoutOptions("fanout-c"))
	r.AwaitMarksOn(t, c)
	for sid, want := range map[string]native.MarkRecord{landed: deposed, later: laterN} {
		r.AwaitCopy(t, "the copy of "+sid+" written from its record, pending gone", sid, func(got native.MarkCopy, ok bool) bool {
			return ok && got.Pending == nil && got.Record != nil && got.Record.N == want.N && got.Record.PublicationID == want.PublicationID
		})
		testwait.Until(t, "the view of "+sid+" to stand applied on its record", func() (protocol.MarkView, bool) {
			v := c.Owner(0).MarkView(sid)
			s, ok := v.(protocol.Standing)
			return v, ok && s.Record.N == want.N && s.Record.PublicationID == want.PublicationID
		})
		crcRequireNever(t, crcQuiet, "the view of "+sid+" set pending again beside its record", func() (string, bool) {
			pending := c.Owner(0).MarkPending(sid)
			_, not := pending.(marks.NotPending)
			return fmt.Sprintf("pending %#v", pending), !not
		})
	}
}

// copy rules CR41: restart fan-out twice before a written-back raise is decided; then, for the raise
// and for a create over an older tombstone, send retire after the second restart, once the heads view
// holds the retirement. Pass: the second reconcile finds the raise's copy no newer than its record
// and sets the view pending again from pending until the replay, the owner's retry or the leader
// re-read decides it. retire's hook takes each view set again from pending as of the written-back
// kind and decides it at once with case m, copy first, by compare-and-set at the revision it read,
// ends the view, stores the answer and reports done.
func TestMarksVCopy15CR41(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	hooks := fanouttest.NewMarkHooks()
	a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, a)
	const raised, created = "ses_cr41_raise", "ses_cr41_tombstone"
	raisedCtx, createdCtx := crcContext(t, r, raised), crcContext(t, r, created)
	markApplied(t, r, raised, 1, 1)
	_, raisedRev, _ := r.RecordAt(t, raised)
	r.PutMarkCopy(t, created, native.MarkCopy{Tombstone: new(crcTombstone(1, 1, native.MarkEndCaseA))})
	_, _, holdRaise := crcHeldMark(t, r, hooks, raised, 1, 2)
	_, p, holdCreate := crcHeldMark(t, r, hooks, created, 1, 2)
	crcBound(t, r, 0, p)
	a.Crash(t, holdRaise.Release, holdCreate.Release)

	var f *Fanout
	for i, holder := range []string{"fanout-b", "fanout-c"} {
		if f != nil {
			f.Stop(t)
		}
		f = r.StartFanout(t, i+1, r.FanoutOptions(holder))
		r.AwaitMarksOn(t, f)
		wb := crcAwaitWrittenBack(t, r, f, raised, 2)
		if i > 0 && wb.Revision != raisedRev {
			t.Fatalf("after the second restart the raise's view names revision %d, want the record's %d it read", wb.Revision, raisedRev)
		}
		crcAwaitWrittenBack(t, r, f, created, 2)
		if c, _, ok := r.MarkCopyOf(t, raised); !ok || c.Record == nil || c.Record.N != 1 || c.Pending == nil || c.Pending.N != 2 {
			t.Fatalf("after restart %d the raise's copy reads %+v (found %t), want the record of N 1 holding the raise of N 2 as pending", i+1, c, ok)
		}
		if rec, rev, ok := r.RecordAt(t, raised); !ok || rec.N != 1 || rev != raisedRev {
			t.Fatalf("after restart %d the raise's record reads %+v at %d (found %t), want N 1 left at %d", i+1, rec, rev, ok, raisedRev)
		}
	}

	for _, run := range []struct {
		c    *fanouttest.HeadContext
		rev  uint64
		n    uint64
		what string
	}{
		{raisedCtx, raisedRev, 1, "the standing record of N 1 the written-back raise stood over"},
		{createdCtx, 0, 2, "the written-back create of N 2"},
	} {
		got := testwait.Receive(t, "retire of "+run.c.SID+" to answer done", crcRetire(t, r, run.c))
		if got.err != nil {
			t.Fatalf("retire of %s answered %+v, %v; want done", run.c.SID, got.replies, got.err)
		}
		crcEndedM(t, r, "retire of a view set pending again", run.c.SID, run.n)
		rec, rev, _ := r.RecordAt(t, run.c.SID)
		if rec.N != run.n || rev <= run.rev {
			t.Errorf("retire's end of %s reads %+v at %d, want %s ended (m) over revision %d", run.c.SID, rec, rev, run.what, run.rev)
		}
		if c, _, ok := r.MarkCopyOf(t, run.c.SID); !ok || c.Record == nil || c.Record.Ended == nil || c.Pending != nil {
			t.Errorf("retire's end of %s leaves its copy %+v (found %t), want the ended record's copy without pending", run.c.SID, c, ok)
		}
		if _, ok := f.Owner(0).MarkPending(run.c.SID).(marks.NotPending); !ok {
			t.Errorf("once retire answered done the view of %s is pending on %#v, want it ended", run.c.SID, f.Owner(0).MarkPending(run.c.SID))
		}
	}
}

// copy rules CR42: restart fan-out, with no takeover, while a session's create has a copy and no
// record and the old process's put of that record is in flight. Let the owner's end (a) for that N
// arrive, and in another run a retire for the session once the heads view holds its retirement; each
// once before the reconcile's listing of markcopy.* returns and once after it, before the session is
// settled. Pass: the end waits until the reconcile has written the copy back and set the view
// pending, then lands by the fenced ended write, so the record stands ended (a) at N; retire's hook
// reports not done until then and then decides the written-back view at once with case m; the old
// process's create never stands. The old process's put is the case's late put, sent once the end or
// retire has decided the view.
func TestMarksVCopy15CR42(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		end    bool
		listed bool
	}{
		{"an end before the listing returns", true, false},
		{"an end after the listing, before the session is settled", true, true},
		{"retire before the listing returns", false, false},
		{"retire after the listing, before the session is settled", false, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			hooks := fanouttest.NewMarkHooks()
			a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
			r.AwaitMarksOn(t, a)
			const sid = "ses_cr42"
			c := crcContext(t, r, sid)
			old, p, hold := crcHeldMark(t, r, hooks, sid, 1, 1)
			crcBound(t, r, 0, p)
			a.Crash(t, hold.Release)

			step := newCRCStepHold("")
			var settled atomic.Bool
			h := CopyHooks{Marks: scan.MarksHooks{ReconcileSettled: func(s string) {
				if s == sid {
					settled.Store(true)
				}
			}}}
			if run.listed {
				h.Marks.BeforeReconcileSession = func(s string) {
					if s == sid {
						step.hook("")
					}
				}
			} else {
				h.Marks.BeforeMarkcopyListing = func() { step.hook("") }
			}
			b := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", h))
			t.Cleanup(step.Release)
			testwait.Receive(t, "the restarted reconcile held "+map[bool]string{false: "before its listing returns", true: "after its listing, before the session"}[run.listed], step.reached)
			var done <-chan crcRetired
			if run.end {
				crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
			} else {
				done = crcRetire(t, r, c)
			}
			crcRequireNever(t, crcQuiet, "the end or retire decided before the reconcile settled the session", func() (string, bool) {
				if run.end {
					answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
					msg, answered := r.FanoutAt(t, crcAnsweredKey(t, sid))
					if len(answers) != 0 || answered {
						return fmt.Sprintf("end answers %+v; answered key %s at revision %d (found %t)", answers, crcAnsweredKey(t, sid), msg.Sequence, answered), true
					}
				}
				select {
				case got := <-done:
					return fmt.Sprintf("retire answered %+v, %v", got.replies, got.err), true
				default:
				}
				rec, _, ok := r.RecordAt(t, sid)
				return fmt.Sprintf("the record %+v (found %t)", rec, ok), ok
			})
			if settled.Load() {
				t.Fatalf("the reconcile settled %s while held", sid)
			}
			step.Release()
			if run.end {
				awaitRecord(t, r, "the end (a) written at N by the fenced ended write once the session is settled", sid, endedBy(native.MarkEndCaseA, 1))
			} else {
				if got := testwait.Receive(t, "retire of "+sid+" to answer done", done); got.err != nil {
					t.Fatalf("retire of %s answered %+v, %v; want done", sid, got.replies, got.err)
				}
				crcEndedM(t, r, "retire at a plain start", sid, 1)
			}
			if !settled.Load() {
				t.Fatalf("the end or retire applied to %s before the reconcile reported it settled", sid)
			}
			_, rev, _ := r.RecordAt(t, sid)
			if err := crcLatePut(t, r, sid, old, 0); err == nil {
				t.Fatalf("the old process's create of %s landed, want it refused", sid)
			}
			if rec, now, ok := r.RecordAt(t, sid); !ok || now != rev || rec.Ended == nil {
				t.Fatalf("after the old process's create %s's record reads %+v at %d (found %t), want the ended record at %d", sid, rec, now, ok, rev)
			}
			b.Stop(t)
		})
	}
}

// copy rules CR43: refuse a create with no prior, so its write-back purges the copy key and answers
// refused: full; let the owner retry the same N, so the partition writes the copy again and puts the
// record; take the partition over while that create is in flight and before the replay of the
// retry's source, the deposed owner's checkpoint having passed it at the batch bound; the owner has
// put end (a) for that N; let the deposed create land at revision 0 before the new owner's fenced
// write. In a second run, with no end (a), pause the deposed owner after its record write is refused
// and before its purge of the copy key; take the partition over, free room, let the new owner apply
// the owner's retry of that N, and then let the deposed owner go on. Pass: the takeover's reconcile
// lists the retry's copy key and sets the view pending; the stored end (a) decides it; the new
// owner's fenced write of the record ended by (a), at revision 0, is refused because the deposed
// create landed, and the leader read that follows writes the record ended by (a) at the revision it
// read; the mark is answered ended, never applied first. In the second run the deposed owner's purge
// is refused, and the copy still equals the applied record.
func TestMarksVCopy15CR43(t *testing.T) {
	t.Parallel()
	if !t.Run("the deposed twin and the owner's end (a)", func(t *testing.T) {
		r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
		hooks := fanouttest.NewMarkHooks()
		a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
		r.AwaitMarksOn(t, a)
		const sid = "ses_cr43_twin"
		crcContext(t, r, sid)
		filler := crcFillMarks(t, r)
		id, _ := r.Mark(t, sid, 1, 1)
		if answer := r.AwaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Fatalf("the create over a full bucket is answered %+v, want refused: full", answer.MarkAnswer)
		}
		if c, _, ok := r.MarkCopyOf(t, sid); ok {
			t.Fatalf("after the refusal %s's copy reads %+v, want its key purged", sid, c)
		}
		crcFreeMarks(t, r, filler)
		twin, p, _ := crcHeldMark(t, r, hooks, sid, 1, 1)
		crcBound(t, r, 0, p)
		crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)

		bHooks := fanouttest.NewMarkHooks()
		fenced := bHooks.HoldRecordWrite(sid)
		t.Cleanup(fenced.Release)
		b := r.StartFanout(t, 1, r.HookedFanoutOptions("fanout-b", CopyHooks{Writes: bHooks}))
		r.TakeOver(t, a, b, 0)
		testwait.Receive(t, "the new owner's fenced write of the record ended by (a) to be held", fenced.Held())
		if wb, ok := b.Owner(0).MarkPending(sid).(marks.PendingWrittenBack); !ok || wb.Mark.N != 1 || wb.Revision != 0 {
			t.Fatalf("while the end's write is held the view is pending on %#v, want the retry's create written back at revision 0", b.Owner(0).MarkPending(sid))
		}
		if err := crcLatePut(t, r, sid, twin, 0); err != nil {
			t.Fatalf("the deposed create of %s at revision 0, with no record standing: %v", sid, err)
		}
		_, landed, _ := r.RecordAt(t, sid)
		fenced.Release()
		awaitRecord(t, r, "the deposed create ended by (a) at the revision the leader read", sid, endedBy(native.MarkEndCaseA, 1))
		if rec, rev, _ := r.RecordAt(t, sid); rev <= landed || rec.PublicationID != twin.PublicationID || rec.Version != twin.Version+1 {
			t.Errorf("the ended record reads %+v at %d, want the deposed create landed at %d ended by (a) over it", rec, rev, landed)
		}
		key := crcEndKey(t, sid, false)
		if a := crcAwaitEndAnswer(t, r, "the answer to the end (a)", sid, key, 1); a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
			t.Errorf("the end (a) is answered %+v, want ended (a) at 1", a)
		}
		again, _ := r.Mark(t, sid, 1, 1)
		if answer := r.AwaitAnswer(t, sid, again); answer.Ended == nil || *answer.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
			t.Errorf("the owner's retry of N 1 is answered %+v, want ended (a) at 1", answer.MarkAnswer)
		}
		for _, answer := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
			if answer.Applied != nil {
				t.Errorf("the owner's lane holds %+v, want no mark of %s answered applied", answer.MarkAnswer, sid)
			}
		}
	}) {
		return
	}
	if !t.Run("the deposed owner's purge after the new owner applied the retry", func(t *testing.T) {
		r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
		a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
		r.AwaitMarksOn(t, a)
		const sid = "ses_cr43_purge"
		crcContext(t, r, sid)
		back := a.Proxy.Withhold("$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid, "KV-Operation: PURGE")
		defer back.Release()
		filler := crcFillMarks(t, r)
		r.Mark(t, sid, 1, 1)
		testwait.Receive(t, "the deposed owner held before its purge of the refused create's copy key", back.Held())
		b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
		r.TakeOver(t, a, b, 0)
		crcFreeMarks(t, r, filler)
		markApplied(t, r, sid, 1, 1)
		rec, _, _ := r.RecordAt(t, sid)
		r.AwaitCopy(t, "the copy to hold the applied record", sid, func(c native.MarkCopy, ok bool) bool {
			return ok && c.Record != nil && c.Record.PublicationID == rec.PublicationID && c.Pending == nil
		})
		back.Release()
		crcRequireNever(t, crcQuiet, "the deposed owner's purge of the copy key landed", func() (string, bool) {
			c, _, ok := r.MarkCopyOf(t, sid)
			return fmt.Sprintf("the copy %+v (found %t)", c, ok), !ok || c.Record == nil || c.Record.PublicationID != rec.PublicationID
		})
	}) {
		return
	}
}

// copy rules CR44: take a partition over and write back a refused raise while the deposed owner's
// raise of the same N is in flight; the owner's end (a) for that N is stored. Pass: the new owner
// keeps the session pending, re-reads the record at the leader with a backoff from one second up to
// one minute while wakes are still stored, and writes end (a) by compare-and-set at the revision it
// read; the deposed raise is refused; the record stands ended (a) at N. The raise is held between
// its copy and its record and settled at the batch bound, its put the deposed raise in flight.
func TestMarksVCopy15CR44(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	hooks := fanouttest.NewMarkHooks()
	a := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}))
	r.AwaitMarksOn(t, a)
	const sid = "ses_cr44_raise"
	crcContext(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	_, standingRev, _ := r.RecordAt(t, sid)
	raise, p, _ := crcHeldMark(t, r, hooks, sid, 1, 2)
	crcBound(t, r, 0, p)
	crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 2)

	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
	r.TakeOver(t, a, b, 0)
	awaitRecord(t, r, "the written-back raise ended (a) at N 2", sid, endedBy(native.MarkEndCaseA, 2))
	rec, rev, _ := r.RecordAt(t, sid)
	if rec.N != 2 || rec.PublicationID != raise.PublicationID || rev <= standingRev {
		t.Fatalf("the ended record reads %+v at %d, want the raise of N 2 written ended (a) over the standing record's %d", rec, rev, standingRev)
	}
	if err := crcLatePut(t, r, sid, raise, standingRev); err == nil {
		t.Fatalf("the deposed raise of %s over the standing record's revision %d landed, want it refused", sid, standingRev)
	}
	crcRequireNever(t, crcQuiet, "the deposed raise landed over the ended record", func() (string, bool) {
		got, now, ok := r.RecordAt(t, sid)
		return fmt.Sprintf("the record %+v at %d (found %t)", got, now, ok), !ok || now != rev || got.Ended == nil
	})
}

// crcLaneWakeIDs are the Nats-Msg-Ids of the wakes of sid on owner's lane, in the order stored.
func crcLaneWakeIDs(t *testing.T, r *Rig, owner, sid string) []string {
	t.Helper()
	var out []string
	for _, msg := range r.Messages(t, bus.Stream, native.OwnerWakePrefix+owner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err == nil && m.MarkedMail != nil && m.MarkedMail.Session == sid {
			out = append(out, natsgo.Header(msg.Header).Get(natsgo.MsgIdHdr))
		}
	}
	return out
}

// copy rules CR50: store a copy wake while the session's presence stands, then let the presence
// lapse with the same lowest unhandled record. Pass: the lapse wake is stored under its own id and
// reaches the owner. The rig's presence bucket keeps a key for the checks' PresenceAge; the case
// stops putting presence after the copy wake and lets the lapse come by stream time.
func TestMarksVCopy15CR50(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr50"
	c := crcContext(t, r, sid)
	markApplied(t, r, sid, 1, 1)
	fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
	crcRequireCopied(t, r, c, crcMail(t, r, sid, "while the presence stands"))
	copyWake := testwait.Until(t, "the copy wake of "+sid+" while its presence stands", func() ([]string, bool) {
		ids := crcLaneWakeIDs(t, r, nativeaccounts.RigOwner, sid)
		return ids, len(ids) == 1
	})[0]
	ids := testwait.Until(t, "the lapse wake of "+sid+" once its presence lapses by the stream's age", func() ([]string, bool) {
		ids := crcLaneWakeIDs(t, r, nativeaccounts.RigOwner, sid)
		return ids, len(ids) >= 2
	})
	if lapse := ids[1]; lapse == copyWake {
		t.Fatalf("the lapse wake of %s is stored under the copy wake's id %s, want its own", sid, copyWake)
	}
	r.Owner.AwaitRead(t, r.Lane(t, nativeaccounts.RigOwner)[len(r.Lane(t, nativeaccounts.RigOwner))-1].Seq)
	if got := r.Owner.Wakes(sid); got < 2 {
		t.Fatalf("the owner read %d wakes of %s, want the copy wake and the lapse wake", got, sid)
	}
}

// copy rules CR54: on a stack whose marks setting has never been on and whose marks-on object reads
// absent, put an end key; rehearse a repair of envoy_session_marks whose backup holds an
// undecodable mark.<sid>, and run its reconcile. Pass: fan-out writes only marks-reconciled,
// reconcile-gen, the four identity records and fanout-fence: no answered key for the end key and no
// markheld for the undecodable record; and the turn-on read passes once INFRA-7052's held purge has
// deleted the planted record that the read names. The stack is marks-v-production's turn-on stack
// (two replicas with ENVOY_FANOUT_MARKS off, the object absent from fan-out's start); fan-out's
// writes of every mark-work key are watched from the repair on, envoy_fanout's from before it.
func TestMarksVCopy15CR54(t *testing.T) {
	t.Parallel()
	in := TurnOnInputs(t, turnOnOwner)
	r := StartRig(t, TurnOnRigOptions(RigOptions{Partitions: turnOnPartitions, Owners: []string{turnOnOwner}}, in))
	r.Object.Set(fanouttest.MarksObjectAbsent)
	pulls := newCRCStepHold("")
	pulls.every = true
	defer pulls.Release()
	var opts service.Options
	var fanouts []*Fanout
	var proxies []*testnats.Proxy
	for i, holder := range []string{"fanout-a", "fanout-b"} {
		opts = r.HookedFanoutOptions(holder, CopyHooks{Ends: store.EndReaderHooks{BeforePull: func(uint32) { pulls.hook("") }}})
		opts.Settings.Marks = false
		f := r.StartFanout(t, 2*i, opts)
		fanouts, proxies = append(fanouts, f), append(proxies, f.Proxy)
	}
	s := NewTurnOnStack(t, r, in, opts, fanouts...)
	s.AwaitPassing(t, "the never-on stack before the end and the repair")

	ended := r.SessionIn(t, "ses_cr54_end", 0)
	crcOwnerEnd(t, r, ended, native.MarkEndCaseA, 1, 1)
	const sid = "ses_cr54"
	record := native.MarkRecordKeyPrefix + sid
	if _, err := r.Ops.JetStream("KV_"+native.MarksBucket).Publish(testnats.Context(t), "$KV."+native.MarksBucket+"."+record, []byte("not a mark record")); err != nil {
		t.Fatalf("plant the undecodable %s: %v", record, err)
	}
	snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	w := &crcKeyWatch{}
	w.watch(t, r, native.FanoutBucket, ">")
	restore := fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true, Proxies: proxies})
	w.watch(t, r, native.MarksBucket, ">")
	restore.Lift()
	marksID := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	markWork := func(k crcKeyWrite) bool {
		if k.removes {
			return false
		}
		if k.bucket == native.MarksBucket {
			return strings.HasPrefix(k.key, native.HeldKeyPrefix) || strings.HasPrefix(k.key, native.MarkRecordKeyPrefix)
		}
		return k.key == native.WakeKeyKey || k.key == native.MarksRepairKey || strings.HasPrefix(k.key, native.MarksRepairKeyPrefix) ||
			strings.HasPrefix(k.key, native.MarkCopyKeyPrefix) || strings.HasPrefix(k.key, native.MarkHeldKeyPrefix) || strings.HasPrefix(k.key, native.AnsweredKeyPrefix)
	}
	noMarkWork := func() {
		t.Helper()
		if bad := w.seen(markWork); len(bad) > 0 {
			var keys []string
			for _, k := range bad {
				keys = append(keys, k.bucket+"/"+k.key)
			}
			t.Fatalf("on the never-on stack fan-out wrote the mark-work keys %v, want only marks-reconciled, reconcile-gen, the identity records and fanout-fence", keys)
		}
	}
	testwait.Until(t, "marks-reconciled naming the repaired envoy_session_marks", func() (native.MarksReconciled, bool) {
		noMarkWork()
		m, ok := r.Reconciled(t)
		return m, ok && m.MarksStreamID == marksID
	})
	pulls.Release()
	testwait.Pause(crcQuiet)
	noMarkWork()
	if a, ok := crcAnswered(t, r, ended); ok {
		t.Fatalf("the end key of %s holds the answered key %+v on the never-on stack, want none", ended, a)
	}
	if _, ok := r.FanoutAt(t, native.MarkHeldKeyPrefix+sid); ok {
		t.Fatalf("envoy_fanout holds %s%s for the undecodable record, want none", native.MarkHeldKeyPrefix, sid)
	}
	report := s.Read(t)
	expectFailed(t, report, "planted_keys", native.MarksBucket+" holds "+record)
	fanouttest.HeldPurge(t, r.Ops, "$KV."+native.MarksBucket+"."+record)
	s.AwaitPassing(t, "the stack once the held purge took the planted "+record)
}

// copy rules CR55: during a rolling turn-on, let a partition whose flag is on meet a mark before
// partition 0's owner has created wake-key, with the owner listed in ENVOY_FANOUT_OWNER_LANES and the
// start guard answered; then a repair. Pass: the partition applies nothing and does not stop; the
// mark gets no answer and is settled; the owner's retry decides it once wake-key reads. Partition 0's
// owner is a replica whose flag is still off, so it creates no wake-key; partition 1's has it on.
// The off replica, deposed from partition 1, runs it until a fenced write finds the higher term, and
// meanwhile refuses a mark off by its own flag, so the case waits until it has stopped partition 1.
func TestMarksVCopy15CR55(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{Partitions: 2})
	offOpts := r.FanoutOptions("fanout-off")
	offOpts.Settings.Marks = false
	off := r.StartFanout(t, 0, offOpts)
	testwait.Until(t, "the replica whose flag is off to run both partitions", func() ([]uint32, bool) {
		owned := off.Owned()
		return owned, slices.Equal(owned, []uint32{0, 1})
	})
	on := r.StartFanout(t, 1, r.FanoutOptions("fanout-on"))
	off.Proxy.Withhold(livenessSubject(1), "")
	testwait.Until(t, "the replica whose flag is on to take partition 1", func() ([]uint32, bool) {
		owned := on.Owned()
		return owned, slices.Equal(owned, []uint32{1})
	})
	nudge := crcContext(t, r, r.SessionIn(t, "ses_cr55_nudge", 1))
	crcMail(t, r, nudge.SID, "so the deposed replica's fenced copy write finds the higher term")
	testwait.Until(t, "the deposed replica whose flag is off to stop partition 1", func() ([]uint32, bool) {
		owned := off.Owned()
		return owned, slices.Equal(owned, []uint32{0})
	})
	sid := r.SessionIn(t, "ses_cr55", 1)
	c := crcContext(t, r, sid)
	crcAwaitGuard(t, on, 1)
	if _, ok := r.FanoutAt(t, native.WakeKeyKey); ok {
		t.Fatalf("wake-key stands while partition 0's owner has its flag off")
	}
	id, p := r.Mark(t, sid, 1, 1)
	after := crcMail(t, r, sid, "after the mark, before wake-key reads")
	crcRequireCopied(t, r, c, after)
	if got := r.Checkpoint(t, 1); got <= p {
		t.Fatalf("partition 1's checkpoint is at %d, want it past the mark at %d: the partition must not stop", got, p)
	}
	crcRequireNoAnswer(t, r, "a mark before wake-key reads", sid, id)
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Fatalf("before wake-key reads a record of %s stands: %+v", sid, rec)
	}
	restoreAt := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	fanouttest.RestoreMarks(t, r.Ops, restoreAt, fanouttest.RestoreMarksOptions{MarksAlone: true, Proxies: []*testnats.Proxy{off.Proxy, on.Proxy}}).Lift()
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Fatalf("after the repair a record of %s stands: %+v", sid, rec)
	}
	off.Stop(t)
	r.AwaitMarksOn(t, on)
	if answer := crcMarkRetried(t, r, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("once wake-key reads the owner's retry is answered %+v, want applied", answer.MarkAnswer)
	}
	if answers := r.AnswersTo(t, sid, id); len(answers) != 0 {
		t.Fatalf("the mark met before wake-key read is answered %+v, want none: it was settled unanswered", answers)
	}
}

// copy rules CR66: put an owner's end key, and an .op key that passes the header rule, before the
// turn-on, and keep them unanswered past EndKeyKeep; then let wake-key be created. Pass: neither is
// deleted by age; the end reader is reset when wake-key first reads and answers both. EndKeyKeep is
// stated here at 30 seconds of a record run.
func TestMarksVCopy15CR66(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	r.Object.Set(fanouttest.MarksObjectAbsent)
	keep := r.AtScale(t, 30*time.Second)
	f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
	crcAwaitNeverOnSettle(t, r, 0)
	const own, op = "ses_cr66_own", "ses_cr66_op"
	ownKey, opKey := crcEndKey(t, own, false), crcEndKey(t, op, true)
	ownSeq := crcOwnerEnd(t, r, own, native.MarkEndCaseA, 1, 1).Seq
	opSeq, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(testnats.Context(t), nativeaccounts.RigOwner, op, 2, fanouttest.OwnerActor, 1)
	if err != nil {
		t.Fatalf("the operator's end of %s: %v", op, err)
	}
	testwait.Pause(keep + r.Settings.ReWake + 5*time.Second)
	if _, on := crcGate(t, f, 0).(scan.On); on {
		t.Fatalf("the marks gate answers On before the turn-on")
	}
	ends := "KV_" + native.EndsBucket
	for _, k := range []struct {
		sid, key string
		seq      uint64
	}{{own, ownKey, ownSeq}, {op, opKey, opSeq}} {
		if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, k.sid); len(answers) != 0 {
			t.Fatalf("before the turn-on the end %s is answered %+v, want none", k.key, answers)
		}
		if msg, ok := r.lastAt(t, ends, "$KV."+native.EndsBucket+"."+k.key); !ok || msg.Sequence != k.seq {
			t.Fatalf("past EndKeyKeep before the turn-on the end key %s reads at %d (found %t), want it kept at %d", k.key, msg.Sequence, ok, k.seq)
		}
	}
	r.Object.Set(fanouttest.MarksObjectFound)
	r.AwaitMarksOn(t, f)
	for _, k := range []struct{ sid, key string }{{own, ownKey}, {op, opKey}} {
		crcAwaitEndAnswer(t, r, "the end "+k.key+" answered once wake-key first reads", k.sid, k.key, 1)
	}
}

// copy rules CR70: repair envoy_session_marks alone from a backup that lacks a standing record whose
// live copy stands, and send an end for that session before marks-reconciled. Pass: no answer comes
// before marks-reconciled; after the reconcile writes the record back, the end is answered against
// it. The repair's writer hold stands while the end is sent, so marks-reconciled cannot yet name the
// repair.
func TestMarksVCopy15CR70(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr70"
	crcContext(t, r, sid)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	markApplied(t, r, sid, 1, 1)
	restore := fanouttest.RestoreMarks(t, r.Ops, backup, fanouttest.RestoreMarksOptions{MarksAlone: true, Proxies: []*testnats.Proxy{f.Proxy}})
	t.Cleanup(restore.Lift)
	repaired := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	key := crcEndKey(t, sid, false)
	crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
	crcRequireNever(t, crcQuiet, "an answer to the end before marks-reconciled names the repair", func() (string, bool) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
		m, _ := r.Reconciled(t)
		return fmt.Sprintf("answers %+v with marks-reconciled %+v", answers, m), len(answers) > 0 && m.MarksStreamID != repaired
	})
	restore.Lift()
	r.AwaitMarksOn(t, f)
	a := crcAwaitEndAnswer(t, r, "the end answered once the reconcile wrote the record back", sid, key, 1)
	if a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
		t.Fatalf("the end is answered %+v, want ended (a) at 1 against the record written back", a)
	}
	awaitRecord(t, r, "the record written back and ended by the end", sid, endedBy(native.MarkEndCaseA, 1))
}

// crcDeleteFailsOnce is a marks store whose first delete of an end key fails.
type crcDeleteFailsOnce struct {
	scan.MarkStore
	tries *atomic.Int32
}

func (s crcDeleteFailsOnce) DeleteEndKeyAt(ctx context.Context, d store.EndKeyDelete) error {
	if s.tries.Add(1) == 1 {
		return fmt.Errorf("the case fails the first delete of %s at %d", d.Key, d.Seq)
	}
	return s.MarkStore.DeleteEndKeyAt(ctx, d)
}

// crcAnsweredKey is the answered key of the rig owner's end key of sid.
func crcAnsweredKey(t *testing.T, sid string) string {
	t.Helper()
	return native.AnsweredKeyPrefix + strings.TrimPrefix(crcEndKey(t, sid, false), native.EndKeyPrefix)
}

// crcAnswered is the answered key of the rig owner's end key of sid, decoded, false where it holds
// none.
func crcAnswered(t *testing.T, r *Rig, sid string) (native.EndAnswered, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, crcAnsweredKey(t, sid))
	if !ok {
		return native.EndAnswered{}, false
	}
	return decoded(t, "the answered key of "+sid, msg, native.DecodeEndAnswered), true
}

// crcRawOwnerEnd puts the rig owner's end of sid at n of binding on its end key, on the owner's
// connection as the owner stand-in puts one, but outside the stand-in, which so holds no intent of
// sid to put again at a restore wake, and answers the put's sequence.
func crcRawOwnerEnd(t *testing.T, r *Rig, sid, kind string, binding, n uint64) uint64 {
	t.Helper()
	value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: kind, N: n, Actor: fanouttest.OwnerActor, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode the end of %s: %v", sid, err)
	}
	js, err := jetstream.New(r.Owner.Conn())
	if err != nil {
		t.Fatalf("open JetStream on the owner's connection: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: "$KV." + native.EndsBucket + "." + crcEndKey(t, sid, false), Header: natsgo.Header{jetstream.MsgIDHeader: []string{id.New()}}, Data: value})
	if err != nil {
		t.Fatalf("put the owner's end of %s: %v", sid, err)
	}
	return ack.Sequence
}

// crcEndKeyStands reports whether the end key of sid stands at seq.
func crcEndKeyStands(t *testing.T, r *Rig, sid string, seq uint64) bool {
	t.Helper()
	msg, ok := r.lastAt(t, "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+crcEndKey(t, sid, false))
	return ok && msg.Sequence == seq
}

// crcEndedAndAnswered marks sid applied, has its owner end it by (a) and waits for the answer and
// its answered key, and answers the end key's sequence.
func crcEndedAndAnswered(t *testing.T, r *Rig, sid string) uint64 {
	t.Helper()
	markApplied(t, r, sid, 1, 1)
	seq := crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1).Seq
	crcAwaitEndAnswer(t, r, "the answer to the end of "+sid, sid, crcEndKey(t, sid, false), 1)
	answered := time.Now()
	akey := crcAnsweredKey(t, sid)
	testwait.Until(t, "the answered key of "+sid, func() (bool, bool) {
		_, ok := r.FanoutAt(t, akey)
		if !ok && time.Since(answered) > r.Settings.ReWake {
			t.Fatalf("answered key %s for end sequence %d is absent %s after its answer, past one re-wake interval of %s; end key stands %t", akey, seq, time.Since(answered), r.Settings.ReWake, crcEndKeyStands(t, r, sid, seq))
		}
		return ok, ok
	})
	return seq
}

// copy rules CR71: crash fan-out between an end key's delete and its answered key's purge.
// Separately, restore envoy_fanout from a backup holding answered keys whose end keys were deleted
// afterward; make one delete fail. In a third run, with the re-wake interval at least three minutes,
// answer an end, stop the partition's process before its keep expires, and start it after expiry
// without changing either stream identity, before the next periodic walk; hold the activation walk's
// answered listing while the end reader's answer path runs; release it; repeat with a partition
// takeover. Pass: each partition walks at every start and takeover before answering any end, then
// once per re-wake interval. The walk removes an answer whose end key is gone and retries a failed
// removal at its next walk. In both third-run variants no answer is stored while the activation walk
// is held; after release, the walk removes the expired end and its answer before the end reader can
// answer that key again, within one minute of the release. EndKeyKeep is stated here at 30 seconds of
// a record run; the crash between the delete and the purge is a crash after the answer with the end
// key then deleted as fan-out's delete does.
func TestMarksVCopy15CR71(t *testing.T) {
	t.Parallel()
	t.Run("a crash between the end key's delete and its answered key's purge", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr71_crash"
		crcContext(t, r, sid)
		seq := crcEndedAndAnswered(t, r, sid)
		f.Crash(t)
		r.DeleteMessage(t, "KV_"+native.EndsBucket, seq)
		_, revision, _ := r.RecordAt(t, sid)
		answers := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, sid))
		restarted := time.Now()
		r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
		akey := crcAnsweredKey(t, sid)
		testwait.Until(t, "the restart's walk to purge the orphan answered key", func() (bool, bool) {
			msg, ok := r.FanoutAt(t, akey)
			if ok && time.Since(restarted) > r.Settings.ReWake {
				t.Fatalf("%s still stands at revision %d (%s) %s after the restart, past one re-wake interval of %s", akey, msg.Sequence, string(msg.Data), time.Since(restarted), r.Settings.ReWake)
			}
			return ok, !ok
		})
		crcRequireNever(t, crcQuiet, "the end answered again after the restart", func() (string, bool) {
			n := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, sid))
			_, now, _ := r.RecordAt(t, sid)
			return fmt.Sprintf("%d answers (want %d), record at %d (want %d)", n, answers, now, revision), n != answers || now != revision
		})
	})
	t.Run("answered keys restored after their end keys went, and a failed delete", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.AtScale(t, 30*time.Second)
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		r.AwaitMarksOn(t, f)
		const restored, retried = "ses_cr71_restored", "ses_cr71_retried"
		crcContext(t, r, restored)
		crcContext(t, r, retried)
		gone := crcEndedAndAnswered(t, r, restored)
		backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
		testwait.Until(t, "the end key of "+restored+" deleted at its keep", func() (bool, bool) {
			stands := crcEndKeyStands(t, r, restored, gone)
			return stands, !stands
		})
		f.Stop(t)
		r.RestoreFanout(t, backup)
		if _, ok := r.FanoutAt(t, crcAnsweredKey(t, restored)); !ok {
			t.Fatalf("the restore brought back no answered key of %s", restored)
		}
		f = r.StartFanout(t, 0, crcShortKeeps(r, "fanout-b", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		started := time.Now()
		r.AwaitMarksOn(t, f)
		testwait.Until(t, "the walk to remove the restored answered key whose end key went", func() (bool, bool) {
			msg, ok := r.FanoutAt(t, crcAnsweredKey(t, restored))
			if ok && time.Since(started) > r.Settings.ReWake {
				t.Fatalf("restored answered key %s still stands at revision %d (%s) %s after the start, past one re-wake interval of %s", crcAnsweredKey(t, restored), msg.Sequence, string(msg.Data), time.Since(started), r.Settings.ReWake)
			}
			return ok, !ok
		})
		if took := time.Since(started); took > r.Settings.ReWake {
			t.Fatalf("the restored answered key went %s after the start, want within one re-wake interval of %s", took, r.Settings.ReWake)
		}
		seq := crcEndedAndAnswered(t, r, retried)
		f.Stop(t)
		testwait.Pause(keep + time.Second)
		var tries atomic.Int32
		f = r.StartFanout(t, 0, crcShortKeeps(r, "fanout-c", CopyHooks{Marks: scan.MarksHooks{MarkStore: func(_ uint32, s scan.MarkStore) scan.MarkStore {
			return crcDeleteFailsOnce{MarkStore: s, tries: &tries}
		}}}, keep, r.Settings.TombstoneKeep))
		testwait.Until(t, "the first walk's delete of the expired end key", func() (int32, bool) {
			n := tries.Load()
			return n, n >= 1
		})
		failed := time.Now()
		if tries.Load() == 1 && !crcEndKeyStands(t, r, retried, seq) {
			t.Fatalf("the end key of %s is gone though its delete failed", retried)
		}
		testwait.Until(t, "the next walk's delete of the end key and purge of its answered key", func() (bool, bool) {
			msg, answered := r.FanoutAt(t, crcAnsweredKey(t, retried))
			stands := crcEndKeyStands(t, r, retried, seq)
			if (stands || answered) && time.Since(failed) > r.Settings.ReWake+r.Settings.ReWake/2 {
				end, _ := r.lastAt(t, "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+crcEndKey(t, retried, false))
				t.Fatalf("the failed delete still holds end key %s at sequence %d (stands %t, stored sequence %d, value %s) or answered key %s at revision %d (found %t, value %s) %s after it failed, past the next walk's %s bound", crcEndKey(t, retried, false), seq, stands, end.Sequence, string(end.Data), crcAnsweredKey(t, retried), msg.Sequence, answered, string(msg.Data), time.Since(failed), r.Settings.ReWake+r.Settings.ReWake/2)
			}
			return stands || answered, !stands && !answered
		})
		if took := time.Since(failed); took > r.Settings.ReWake+r.Settings.ReWake/2 {
			t.Fatalf("the failed delete was made %s after it failed, want at the next walk, one re-wake interval of %s on", took, r.Settings.ReWake)
		}
	})
	for _, takeover := range []bool{false, true} {
		name := map[bool]string{false: "activated past the keep by a restart", true: "activated past the keep by a takeover"}[takeover]
		t.Run(name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			keep := r.AtScale(t, 30*time.Second)
			f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
			r.AwaitMarksOn(t, f)
			const sid, other = "ses_cr71_past", "ses_cr71_past_other"
			crcContext(t, r, sid)
			crcContext(t, r, other)
			markApplied(t, r, other, 1, 1)
			seq := crcEndedAndAnswered(t, r, sid)
			f.Crash(t)
			crcOwnerEnd(t, r, other, native.MarkEndCaseA, 1, 1)
			testwait.Pause(keep + time.Second)
			answers := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, sid))
			walk := newCRCStepHold("")
			holder := map[bool]string{false: "fanout-a", true: "fanout-b"}[takeover]
			f = r.StartFanout(t, 1, crcShortKeeps(r, holder, CopyHooks{Marks: scan.MarksHooks{BeforeAnsweredWalk: func(_ uint32, initial bool) {
				if initial {
					walk.hook("")
				}
			}}}, keep, r.Settings.TombstoneKeep))
			t.Cleanup(walk.Release)
			testwait.Receive(t, "the activation walk's answered listing held", walk.reached)
			crcRequireNever(t, crcQuiet, "an answer stored while the activation walk is held", func() (string, bool) {
				n := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, sid))
				fresh := r.EndAnswersOf(t, nativeaccounts.RigOwner, other)
				msg, answered := r.FanoutAt(t, crcAnsweredKey(t, other))
				return fmt.Sprintf("%d answers, want %d; fresh end of %s has answers %+v and answered key at revision %d (found %t)", n, answers, other, fresh, msg.Sequence, answered), n != answers || len(fresh) != 0 || answered
			})
			walk.Release()
			released := time.Now()
			testwait.Until(t, "the walk to delete the expired end key and purge its answer", func() (bool, bool) {
				msg, answered := r.FanoutAt(t, crcAnsweredKey(t, sid))
				stands := crcEndKeyStands(t, r, sid, seq)
				if (stands || answered) && time.Since(released) > time.Minute {
					end, _ := r.lastAt(t, "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+crcEndKey(t, sid, false))
					t.Fatalf("the walk's cleanup still holds end key %s at sequence %d (stands %t, value %s) or answered key %s at revision %d (found %t, value %s) %s after its release, want within a minute", crcEndKey(t, sid, false), seq, stands, string(end.Data), crcAnsweredKey(t, sid), msg.Sequence, answered, string(msg.Data), time.Since(released))
				}
				return stands || answered, !stands && !answered
			})
			if took := time.Since(released); took > time.Minute {
				t.Fatalf("the walk's cleanup ended %s after its release, want within a minute", took)
			}
			if n := len(r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)); n != answers {
				t.Fatalf("the expired end was answered again (%d answers, want %d) before the walk removed it", n, answers)
			}
			crcAwaitEndAnswer(t, r, "the fresh end answered after the activation walk", other, crcEndKey(t, other, false), 1)
		})
	}
}

// copy rules CR72: restore envoy_fanout from a backup that lacks the later answered keys;
// separately, restore envoy_session_ends from a backup that brings back an answered end key of an
// ended record. Pass: fan-out answers each standing end key again and the keep counts from the new
// answer; the restored key's keep then ends after the record's own EndKeyKeep, and the record waits
// for fan-out's delete of that key, then goes. EndKeyKeep is stated here at four minutes of a record
// run, so a restore and restart fall within the keep of the answer before them. An answer again is
// read on the end key's answered key, as the lowest tests read it: on the owner's lane it carries the
// first answer's id, which ENVOY_NOTIFICATIONS' duplicate window merges.
func TestMarksVCopy15CR72(t *testing.T) {
	t.Parallel()
	if !t.Run("envoy_fanout restored without the later answered key", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.AtScale(t, 4*time.Minute)
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr72_fanout"
		crcContext(t, r, sid)
		markApplied(t, r, sid, 1, 1)
		backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
		seq := crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1).Seq
		crcAwaitEndAnswer(t, r, "the first answer to the end", sid, crcEndKey(t, sid, false), 1)
		f.Stop(t)
		r.RestoreFanout(t, backup)
		restarted := time.Now()
		f = r.StartFanout(t, 0, crcShortKeeps(r, "fanout-b", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		again := testwait.Until(t, "the standing end key answered again after the restore", func() (native.EndAnswered, bool) {
			a, ok := crcAnswered(t, r, sid)
			return a, ok && !a.AnsweredAt.Before(restarted) && a.EndSeq == seq
		})
		gone := testwait.Until(t, "the end key's delete at its keep from the new answer", func() (time.Time, bool) {
			return time.Now(), !crcEndKeyStands(t, r, sid, seq)
		})
		if gone.Before(again.AnsweredAt.Add(keep)) {
			t.Fatalf("the end key went at %v, before EndKeyKeep %s after the new answer at %v", gone, keep, again.AnsweredAt)
		}
	}) {
		return
	}
	t.Run("envoy_session_ends restored with the answered end key of an ended record", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.AtScale(t, 4*time.Minute)
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr72_ends"
		crcContext(t, r, sid)
		markApplied(t, r, sid, 1, 1)
		crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		crcAwaitEndAnswer(t, r, "the first answer to the end", sid, crcEndKey(t, sid, false), 1)
		rec, _, _ := r.RecordAt(t, sid)
		if rec.Ended == nil {
			t.Fatalf("after the answered end %s's record reads %+v, want it ended", sid, rec)
		}
		backup := fanouttest.SnapshotBucket(t, r.Ops, native.EndsBucket)
		identity := id.New()
		fanouttest.RestoreBucket(t, r.Ops, native.EndsBucket, backup, r.partitions, identity, "restore-ends-"+identity)
		restored := testwait.Until(t, "the restored end key answered again", func() (native.EndAnswered, bool) {
			a, ok := crcAnswered(t, r, sid)
			return a, ok && a.EndsStreamID == identity
		}).AnsweredAt
		ownClock := rec.Ended.At.Add(keep)
		testwait.Until(t, "the record's own EndKeyKeep to pass", func() (string, bool) {
			if _, _, ok := r.RecordAt(t, sid); !ok && time.Now().Before(restored.Add(keep)) {
				t.Fatalf("%s's record went before the restored end key's keep from its new answer at %v", sid, restored)
			}
			left := time.Until(ownClock)
			return fmt.Sprintf("%s left", left), left <= 0
		})
		key := crcEndKey(t, sid, false)
		testwait.Until(t, "the restored end key's delete, then the record's", func() (string, bool) {
			_, stands := r.lastAt(t, "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+key)
			_, _, recorded := r.RecordAt(t, sid)
			if stands && !recorded {
				t.Fatalf("%s's record went while its restored end key stands", sid)
			}
			return fmt.Sprintf("key stands %t, record stands %t", stands, recorded), !stands && !recorded
		})
	})
}

// crcKeyWrite is one write of a key-value key a case watched: the key, when it reached the watch,
// whether it removes the key, and its value.
type crcKeyWrite struct {
	bucket, key string
	at          time.Time
	removes     bool
	value       []byte
}

// crcKeyWatch records each write of the keys a case watches as it reaches the operator's
// subscription.
type crcKeyWatch struct {
	mu     sync.Mutex
	writes []crcKeyWrite
}

// watch subscribes w to each of keys of bucket, wildcards allowed, as the operator of its account.
func (w *crcKeyWatch) watch(t *testing.T, r *Rig, bucket string, keys ...string) {
	t.Helper()
	conn := r.Ops.Conn("KV_" + bucket)
	prefix := "$KV." + bucket + "."
	for _, key := range keys {
		sub, err := conn.Subscribe(prefix+key, func(msg *natsgo.Msg) {
			op := msg.Header.Get("KV-Operation")
			w.mu.Lock()
			defer w.mu.Unlock()
			w.writes = append(w.writes, crcKeyWrite{bucket: bucket, key: strings.TrimPrefix(msg.Subject, prefix), at: time.Now(), removes: op != "", value: msg.Data})
		})
		if err != nil {
			t.Fatalf("watch %s%s: %v", prefix, key, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of %s: %v", bucket, err)
	}
}

// seen are the writes w recorded that hold, in the order they came.
func (w *crcKeyWatch) seen(holds func(crcKeyWrite) bool) []crcKeyWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []crcKeyWrite
	for _, k := range w.writes {
		if holds(k) {
			out = append(out, k)
		}
	}
	return out
}

// crcEndsIdentityWrites are the times w saw an ends-identity record of either bucket written naming
// ends.
func crcEndsIdentityWrites(t *testing.T, w *crcKeyWatch, ends string) []time.Time {
	t.Helper()
	var out []time.Time
	for _, k := range w.seen(func(k crcKeyWrite) bool { return k.key == native.EndsIdentityKey && !k.removes }) {
		if rec, err := native.DecodeIdentityRecord(k.value); err == nil && rec.StreamID == ends {
			out = append(out, k.at)
		}
	}
	return out
}

// crcEndAnswerTimes are the stored times of the end answers to sid's owner end key on the rig
// owner's lane.
func crcEndAnswerTimes(t *testing.T, r *Rig, sid string) []time.Time {
	t.Helper()
	var out []time.Time
	for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
		if a.Echo.Key == crcEndKey(t, sid, false) {
			out = append(out, a.Time)
		}
	}
	return out
}

// crcWalkSignal reports each answered-key walk a partition starts, its activation walk apart, and
// holds the next one while held is set, until released.
type crcWalkSignal struct {
	walks   chan struct{}
	held    atomic.Bool
	release chan struct{}
	once    sync.Once
}

func newCRCWalkSignal() *crcWalkSignal {
	return &crcWalkSignal{walks: make(chan struct{}, 64), release: make(chan struct{})}
}

func (s *crcWalkSignal) hook(_ uint32, initial bool) {
	if initial {
		return
	}
	select {
	case s.walks <- struct{}{}:
	default:
	}
	if s.held.Load() {
		<-s.release
	}
}

func (s *crcWalkSignal) Release() { s.once.Do(func() { close(s.release) }) }

// copy rules CR52: start envoy_fanout empty while envoy_session_ends was recovered too. In a second
// run, with envoy_fanout current, recover envoy_session_ends alone from a backup while answered keys
// of the earlier identity stand, one of them naming in its end_seq the sequence at which the
// recovered stream then stores an unanswered put of the same end key, with that key's earlier keep
// passed. In a third run, let a walk read an answered key, then, before the next walk and before
// that key's keep ends, recover envoy_session_ends alone so that an unanswered put of the same end
// key lands at that key's end_seq. Fourth run: without changing either store identity, answer an
// owner's end (a) and let a walk schedule its deletion; before that keep ends, replace the same owner
// key with end (b) of the same N and let fan-out answer it; hold the next periodic walk until the
// first answer's scheduled deadline passes; then release the walk and observe the replacement end
// through its own keep. Pass: the missing ends-identity in envoy_fanout, beside a differing record in
// envoy_session_marks, is a change: the restore wake is stored; every answered key of the earlier
// identity is purged before either ends-identity record is written; no end is answered under an
// identity that both records do not name; an earlier-identity key counts as unanswered. In the
// second run every answered key of the earlier identity is purged before either ends-identity record
// is written and before any end is answered, and the unanswered end key at the named sequence is
// answered, never deleted unanswered. In the third run that put is answered and stands until its own
// keep has passed. Fourth run: the old timer changes neither the replacement end nor its newer
// answered tuple; both remain until the keep measured from the new answer expires; the replacement
// end is then deleted and its matching answer removed. EndKeyKeep is stated here at a re-wake
// interval and a half, so a walk falls within each answered key's keep. In the first run a mark
// stands before the empty start, so the never-on test fails: on a stack where it finds nothing,
// partition 0's never-on settle writes the four identity records with no restore wake (copy rules,
// "No gate on a never-on stack"). In the second and third runs the owner's end key is put outside
// the owner stand-in (crcRawOwnerEnd): the stand-in puts its ends again at each restore wake, as an
// owner does, which would supersede the put at end_seq the rule watches.
func TestMarksVCopy15CR52(t *testing.T) {
	t.Parallel()
	if !t.Run("an empty envoy_fanout while envoy_session_ends was recovered too", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr52_empty"
		crcContext(t, r, sid)
		markApplied(t, r, sid, 1, 1)
		f.Stop(t)
		ends, fanoutID := id.New(), id.New()
		fanouttest.RecreateBucket(t, r.Ops, native.EndsBucket, r.partitions, ends, "recover-ends-"+ends)
		fanouttest.RecreateBucket(t, r.Ops, native.FanoutBucket, r.partitions, fanoutID, "empty-start-"+fanoutID)
		crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		w := &crcKeyWatch{}
		w.watch(t, r, native.FanoutBucket, native.EndsIdentityKey, native.AnsweredKeyPrefix+">")
		w.watch(t, r, native.MarksBucket, native.EndsIdentityKey)
		f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
		key := testwait.Until(t, "wake-key created again after the empty start", func() (native.WakeKeyValue, bool) {
			v, _, ok := crcWakeKeyRead(t, r)
			return v, ok
		})
		want := marks.RestoreWakeID(key.Key[:], nativeaccounts.RigOwner, native.EndsBucket, ends)
		testwait.Until(t, "the restore wake of the recovered envoy_session_ends", func() ([]string, bool) {
			ids := crcWakeIDs(crcRestoreWakes(t, r, nativeaccounts.RigOwner))
			return ids, slices.Contains(ids, want)
		})
		answered := testwait.Until(t, "the end answered under the new identity", func() ([]time.Time, bool) {
			got := crcEndAnswerTimes(t, r, sid)
			return got, len(got) == 1
		})[0]
		writes := crcEndsIdentityWrites(t, w, ends)
		if len(writes) < 2 {
			t.Fatalf("the ends-identity records naming %s were written at %v, want both", ends, writes)
		}
		for _, at := range writes {
			if at.After(answered) {
				t.Fatalf("the end was answered at %v, before both ends-identity records named %s (%v)", answered, ends, writes)
			}
		}
	}) {
		return
	}
	if !t.Run("envoy_session_ends recovered alone past an answered key's keep", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.Settings.ReWake + r.Settings.ReWake/2
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr52_recovered"
		crcContext(t, r, sid)
		backup := fanouttest.SnapshotBucket(t, r.Ops, native.EndsBucket)
		first := crcRawOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		crcAwaitEndAnswer(t, r, "the end answered under the earlier identity", sid, crcEndKey(t, sid, false), 1)
		answeredKey := crcAnsweredKey(t, sid)
		testwait.Until(t, "the end's answered key", func() (bool, bool) {
			_, ok := r.FanoutAt(t, answeredKey)
			return ok, ok
		})
		f.Stop(t)
		ends := id.New()
		fanouttest.RestoreBucket(t, r.Ops, native.EndsBucket, backup, r.partitions, ends, "recover-ends-"+ends)
		testwait.Pause(keep + time.Second)
		again := crcRawOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		if again != first {
			t.Fatalf("the recovered stream stored the end key at %d, want %d, the earlier answered key's end_seq", again, first)
		}
		w := &crcKeyWatch{}
		w.watch(t, r, native.FanoutBucket, native.EndsIdentityKey, native.AnsweredKeyPrefix+">")
		w.watch(t, r, native.MarksBucket, native.EndsIdentityKey)
		f = r.StartFanout(t, 0, crcShortKeeps(r, "fanout-b", CopyHooks{}, keep, r.Settings.TombstoneKeep))
		answered := testwait.Until(t, "the unanswered end key at the named sequence answered", func() ([]time.Time, bool) {
			got := crcEndAnswerTimes(t, r, sid)
			if len(got) == 1 && !crcEndKeyStands(t, r, sid, again) {
				got = crcEndAnswerTimes(t, r, sid)
				if len(got) == 1 {
					t.Fatalf("the unanswered end key at sequence %d was deleted before its own answer; current answers %v", again, got)
				}
			}
			return got, len(got) == 2
		})[1]
		if !crcEndKeyStands(t, r, sid, again) {
			t.Fatalf("the end key at %d is gone once answered, want it answered and kept", again)
		}
		purged := w.seen(func(k crcKeyWrite) bool { return k.key == answeredKey && k.removes })
		writes := crcEndsIdentityWrites(t, w, ends)
		if len(purged) == 0 || len(writes) < 2 {
			t.Fatalf("the earlier answered key's purges %v and the ends-identity writes %v, want the purge and both writes", purged, writes)
		}
		for _, at := range append(slices.Clone(writes), answered) {
			if !purged[0].at.Before(at) {
				t.Fatalf("the earlier answered key was purged at %v, not before the write or answer at %v", purged[0].at, at)
			}
		}
	}) {
		return
	}
	if !t.Run("a walk read an answered key, then envoy_session_ends recovered before its keep", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.Settings.ReWake + r.Settings.ReWake/2
		walks := newCRCWalkSignal()
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeAnsweredWalk: walks.hook}}, keep, r.Settings.TombstoneKeep))
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr52_walked"
		crcContext(t, r, sid)
		backup := fanouttest.SnapshotBucket(t, r.Ops, native.EndsBucket)
		first := crcRawOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		crcAwaitEndAnswer(t, r, "the end answered", sid, crcEndKey(t, sid, false), 1)
		for len(walks.walks) > 0 {
			<-walks.walks
		}
		testwait.Receive(t, "a periodic walk after the answer", walks.walks)
		ends := id.New()
		fanouttest.RestoreBucket(t, r.Ops, native.EndsBucket, backup, r.partitions, ends, "recover-ends-"+ends)
		again := crcRawOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		if again != first {
			t.Fatalf("the recovered stream stored the end key at %d, want %d, the answered key's end_seq", again, first)
		}
		answered := testwait.Until(t, "the put at the answered key's end_seq answered", func() ([]time.Time, bool) {
			got := crcEndAnswerTimes(t, r, sid)
			return got, len(got) == 2
		})[1]
		testwait.Until(t, "the answered put to stand until its own keep", func() (string, bool) {
			stands := crcEndKeyStands(t, r, sid, again)
			if !stands && time.Now().Before(answered.Add(keep)) {
				t.Fatalf("the end key at %d went before its own keep from its answer at %v", again, answered)
			}
			return fmt.Sprintf("stands %t", stands), time.Now().After(answered.Add(keep))
		})
	}) {
		return
	}
	if !t.Run("an end replaced before its scheduled delete, the next walk held past that deadline", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		keep := r.Settings.ReWake + r.Settings.ReWake/2
		walks := newCRCWalkSignal()
		f := r.StartFanout(t, 0, crcShortKeeps(r, "fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeAnsweredWalk: walks.hook}}, keep, r.Settings.TombstoneKeep))
		t.Cleanup(walks.Release)
		r.AwaitMarksOn(t, f)
		const sid = "ses_cr52_replaced"
		crcContext(t, r, sid)
		markApplied(t, r, sid, 1, 1)
		crcOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
		firstAnswer := crcAwaitEndAnswer(t, r, "the end (a) answered", sid, crcEndKey(t, sid, false), 1)
		firstAt := crcEndAnswerTimes(t, r, sid)[0]
		for len(walks.walks) > 0 {
			<-walks.walks
		}
		testwait.Receive(t, "a periodic walk that schedules the end (a)'s delete", walks.walks)
		replacement := crcOwnerEnd(t, r, sid, native.MarkEndCaseB, 1, 1).Seq
		testwait.Until(t, "the replacing end (b) answered", func() (int, bool) {
			n := len(crcEndAnswerTimes(t, r, sid))
			return n, n == 2
		})
		secondAt := crcEndAnswerTimes(t, r, sid)[1]
		replaced, _ := r.FanoutAt(t, crcAnsweredKey(t, sid))
		walks.held.Store(true)
		testwait.Receive(t, "the next periodic walk, held", walks.walks)
		testwait.Pause(time.Until(firstAt.Add(keep + 2*time.Second)))
		walks.held.Store(false)
		walks.Release()
		crcRequireNever(t, crcQuiet, "the old timer touched the replacing end or its answered tuple", func() (string, bool) {
			now, ok := r.FanoutAt(t, crcAnsweredKey(t, sid))
			stands := crcEndKeyStands(t, r, sid, replacement)
			return fmt.Sprintf("end key stands %t, answered key %d (found %t), want %d", stands, now.Sequence, ok, replaced.Sequence), !stands || !ok || now.Sequence != replaced.Sequence
		})
		testwait.Until(t, "the replacing end deleted and its answer removed after its own keep", func() (string, bool) {
			_, answered := r.FanoutAt(t, crcAnsweredKey(t, sid))
			stands := crcEndKeyStands(t, r, sid, replacement)
			if (!stands || !answered) && time.Now().Before(secondAt.Add(keep)) {
				t.Fatalf("the replacing end (stands %t) or its answered key (found %t) went before its own keep from %v", stands, answered, secondAt)
			}
			return fmt.Sprintf("stands %t, answered %t", stands, answered), !stands && !answered
		})
		if firstAnswer.Echo.Case != native.MarkEndCaseA {
			t.Fatalf("the first answer echoes %+v, want the end (a)", firstAnswer.Echo)
		}
	}) {
		return
	}
}

// crcRepairCount is partition's marks-repair.<partition>, false where it holds none.
func crcRepairCount(t *testing.T, r *Rig, partition uint32) (native.MarksRepairPartition, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, native.MarksRepairKeyPrefix+listenerwire.PartitionToken(partition))
	if !ok {
		return native.MarksRepairPartition{}, false
	}
	return decoded(t, "marks-repair."+listenerwire.PartitionToken(partition), msg, native.DecodeMarksRepairPartition), true
}

// crcAwaitRepairCount waits until partition's count names identity, with its window closed where
// closed, and answers it.
func crcAwaitRepairCount(t *testing.T, r *Rig, partition uint32, identity string, closed bool) native.MarksRepairPartition {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("marks-repair.%d naming %s, closed %t", partition, identity, closed), func() (native.MarksRepairPartition, bool) {
		v, ok := crcRepairCount(t, r, partition)
		return v, ok && v.MarksStreamID == identity && (v.Untouched != nil) == closed
	})
}

// crcAwaitRepairSum waits until marks-repair names identity and answers it.
func crcAwaitRepairSum(t *testing.T, r *Rig, identity string) native.MarksRepair {
	t.Helper()
	return testwait.Until(t, "marks-repair naming "+identity, func() (native.MarksRepair, bool) {
		msg, ok := r.FanoutAt(t, native.MarksRepairKey)
		if !ok {
			return native.MarksRepair{}, false
		}
		v := decoded(t, native.MarksRepairKey, msg, native.DecodeMarksRepair)
		return v, v.MarksStreamID == identity
	})
}

// crcRepairOptions are holder's options in a repair report case: the marks flag as on, and partition
// 0's poll of the counts stated at a third of the re-wake interval, so that interval is more than
// twice the poll.
func crcRepairOptions(r *Rig, holder string, on bool, h CopyHooks) service.Options {
	opts := r.HookedFanoutOptions(holder, h)
	opts.Settings.Marks = on
	opts.Marks.RepairReportPoll = r.Settings.ReWake / 3
	return opts
}

// crcRequireClosedWithinPoll checks sum closed within one poll of last, the last window's close.
func crcRequireClosedWithinPoll(t *testing.T, r *Rig, what string, sum native.MarksRepair, last time.Time) {
	t.Helper()
	poll := r.Settings.ReWake / 3
	if late := sum.ClosedAt.Sub(last); late < -time.Second || late > poll+5*time.Second {
		t.Fatalf("%s: marks-repair closed at %v, %v after the last window's close at %v, want within one poll of %v", what, sum.ClosedAt, late, last, poll)
	}
}

// copy rules CR56: with wake-key standing, move partition 0 by a takeover onto a replica whose flag
// is off, then repair envoy_session_marks. Repair it again with two restored standing records in
// another partition; take that partition over midway through its window, then let the owner touch
// one record before the original window closes. In a third run, repair an empty marks bucket after
// object creation but before any marks flag turns on, with no wake-key, record or copy. Pass: in the
// first run the new owner reconciles, stores the restore wake and writes the counts; the summed
// report names the repair identity and the partitions' summed counts, its closed_at within one
// RepairReportPoll of the last window's close, the re-wake interval longer than the poll. In the
// second run the new owner preserves window_start; its untouched is 1 and the same close bound
// holds. In the third run each partition stores its settle completion time as window_start and
// closes a zero-count report under the same timing rules; partition 0 sums it within one poll of
// the last close; no wake-key or restore wake is created. In the first run partition 1's read of
// partition 0's owner key, from which it reads the restore wake, is held half a poll, so its window
// closes after partition 0's first count read and less than one poll later. The second run states
// the restored-record window at four minutes of a record run, so the takeover, which waits out the
// deposed owner's liveness key, and the touch both land before the window closes.
func TestMarksVCopy15CR56(t *testing.T) {
	t.Parallel()
	if !t.Run("partition 0 moved onto a replica whose flag is off, then a repair", func(t *testing.T) {
		r := StartRig(t, RigOptions{Partitions: 2})
		on := r.StartFanout(t, 0, crcRepairOptions(r, "fanout-on", true, CopyHooks{}))
		r.AwaitMarksOn(t, on)
		for p := range uint32(2) {
			sid := r.SessionIn(t, "ses_cr56_restored", p)
			crcContext(t, r, sid)
			markApplied(t, r, sid, 1, 1)
		}
		key, _, _ := crcWakeKeyRead(t, r)
		snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
		off := r.StartFanout(t, 1, crcRepairOptions(r, "fanout-off", false, CopyHooks{}))
		on.Proxy.Withhold(livenessSubject(0), "")
		testwait.Until(t, "the replica whose flag is off to take partition 0", func() (string, bool) {
			return fmt.Sprintf("off %v, on %v", off.Owned(), on.Owned()), slices.Equal(off.Owned(), []uint32{0})
		})
		held := on.Proxy.Withhold(fanouttest.MessageGet("KV_"+native.FanoutBucket), fanouttest.LastRead("$KV."+native.FanoutBucket+".owner.0"))
		fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{on.Proxy, off.Proxy}}).Lift()
		identity := r.StreamIdentity(t, "KV_"+native.MarksBucket)
		want := marks.RestoreWakeID(key.Key[:], nativeaccounts.RigOwner, native.MarksBucket, identity)
		testwait.Until(t, "the repair's restore wake from the owner whose flag is off", func() ([]string, bool) {
			ids := crcWakeIDs(crcRestoreWakes(t, r, nativeaccounts.RigOwner))
			return ids, slices.Contains(ids, want)
		})
		first := crcAwaitRepairCount(t, r, 0, identity, false)
		if first.Restored != 1 {
			t.Fatalf("partition 0's count is %+v, want restored 1", first)
		}
		testwait.Pause(r.Settings.ReWake / 6)
		held.Release()
		second := crcAwaitRepairCount(t, r, 1, identity, false)
		if second.Restored != 1 || !second.WindowStart.After(first.WindowStart) {
			t.Fatalf("partition 1's count is %+v beside partition 0's %+v, want restored 1 and a later window", second, first)
		}
		sum := crcAwaitRepairSum(t, r, identity)
		if sum.Restored != 2 || sum.Untouched != 2 {
			t.Fatalf("marks-repair is %+v, want restored 2 and untouched 2", sum)
		}
		crcRequireClosedWithinPoll(t, r, "the first repair", sum, second.WindowStart.Add(r.Settings.RestoredWindow))
	}) {
		return
	}
	if !t.Run("a takeover midway through a window, an owner's touch before it closes", func(t *testing.T) {
		r := StartRig(t, RigOptions{Partitions: 2})
		window := r.AtScale(t, 4*time.Minute)
		options := func(holder string) service.Options {
			opts := crcRepairOptions(r, holder, true, CopyHooks{})
			opts.Marks.RestoredRecordWindow = window
			return opts
		}
		a := r.StartFanout(t, 0, options("fanout-a"))
		r.AwaitMarksOn(t, a)
		touched, kept := r.SessionIn(t, "ses_cr56_touched", 1), r.SessionIn(t, "ses_cr56_kept", 1)
		for _, sid := range []string{touched, kept} {
			crcContext(t, r, sid)
			markApplied(t, r, sid, 1, 1)
		}
		snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
		b := r.StartFanout(t, 1, options("fanout-b"))
		restoreMarks(t, r, a, snap, fanouttest.RestoreMarksOptions{})
		identity := r.StreamIdentity(t, "KV_"+native.MarksBucket)
		before := crcAwaitRepairCount(t, r, 1, identity, false)
		zero := crcAwaitRepairCount(t, r, 0, identity, false)
		closes := before.WindowStart.Add(window)
		testwait.Pause(time.Until(before.WindowStart.Add(window / 2)))
		r.TakeOver(t, a, b, 1)
		markApplied(t, r, touched, 1, 2)
		if !time.Now().Before(closes) {
			t.Fatalf("the takeover and the owner's touch ended at %v, past the window's close at %v", time.Now(), closes)
		}
		crcRequireNever(t, crcQuiet/2, "the new owner closed or restarted the window at the takeover", func() (string, bool) {
			v, _ := crcRepairCount(t, r, 1)
			return fmt.Sprintf("%+v", v), (v.Untouched != nil && time.Now().Before(closes)) || !v.WindowStart.Equal(before.WindowStart)
		})
		after := crcAwaitRepairCount(t, r, 1, identity, true)
		if *after.Untouched != 1 || after.Restored != 2 || !after.WindowStart.Equal(before.WindowStart) {
			t.Fatalf("partition 1's count after the takeover is %+v (untouched %d), want the window of %v kept, restored 2 and untouched 1", after, *after.Untouched, before.WindowStart)
		}
		sum := crcAwaitRepairSum(t, r, identity)
		if sum.Restored != 2 || sum.Untouched != 1 {
			t.Fatalf("marks-repair is %+v, want restored 2 and untouched 1", sum)
		}
		last := before.WindowStart
		if zero.WindowStart.After(last) {
			last = zero.WindowStart
		}
		crcRequireClosedWithinPoll(t, r, "the second repair", sum, last.Add(window))
	}) {
		return
	}
	t.Run("an empty repair before any marks flag turns on", func(t *testing.T) {
		r := StartRig(t, RigOptions{Partitions: 2})
		snap := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
		f := r.StartFanout(t, 0, crcRepairOptions(r, "fanout-a", false, CopyHooks{}))
		crcAwaitNeverOnSettle(t, r, 0)
		fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{f.Proxy}}).Lift()
		identity := r.StreamIdentity(t, "KV_"+native.MarksBucket)
		counts := []native.MarksRepairPartition{crcAwaitRepairCount(t, r, 0, identity, false), crcAwaitRepairCount(t, r, 1, identity, false)}
		last := counts[0].WindowStart
		if counts[1].WindowStart.After(last) {
			last = counts[1].WindowStart
		}
		sum := crcAwaitRepairSum(t, r, identity)
		if sum.Restored != 0 || sum.Untouched != 0 {
			t.Fatalf("the empty repair's marks-repair is %+v, want zero counts", sum)
		}
		crcRequireClosedWithinPoll(t, r, "the empty repair", sum, last.Add(r.Settings.RestoredWindow))
		if _, ok := r.FanoutAt(t, native.WakeKeyKey); ok {
			t.Fatalf("the empty repair created wake-key")
		}
		if wakes := crcRestoreWakes(t, r, nativeaccounts.RigOwner); len(wakes) != 0 {
			t.Fatalf("the empty repair stored the restore wakes %v, want none", crcWakeIDs(wakes))
		}
	})
}
