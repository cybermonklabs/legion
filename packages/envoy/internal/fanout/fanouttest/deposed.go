//go:build unix

package fanouttest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The reads a test answers as a deposed stream leader or a failed load answers them
// (testnats.Proxy.StaleAnswers, testnats.Proxy.NoMessageAnswers): fan-out's leader reads are
// stream message gets, each a request on MessageGet(stream) whose body bus.Client writes with
// encoding/json, so a filter's > is \u003e in it, and a body below names one request exactly.

// StateStream is envoy_fanout's stream.
const StateStream = "KV_" + topology.FanoutStateBucket

// StateSubject is key's subject in envoy_fanout.
func StateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// AddUnknownCheckpointField rewrites slot's checkpoint as the operator of envoy_fanout's account,
// with the field name holding value, compact JSON, as a checkpoint written by a later release
// that declares a field this one does not know holds it.
func AddUnknownCheckpointField(t testing.TB, ops Operators, slot uint32, name, value string) {
	t.Helper()
	state, err := ops.JetStream(StateStream).KeyValue(testnats.Context(t), topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	key := listenerwire.CheckpointKey(slot)
	entry, err := state.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the checkpoint %s: %v", key, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](entry.Value())
	if err != nil {
		t.Fatalf("decode the checkpoint %s: %v", key, err)
	}
	checkpoint.Unknown = listenerwire.FanoutUnknown{name: value}
	data, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatalf("encode the checkpoint %s with %s: %v", key, name, err)
	}
	if _, err := state.Update(testnats.Context(t), key, data, entry.Revision()); err != nil {
		t.Fatalf("rewrite the checkpoint %s with %s: %v", key, name, err)
	}
}

// LeaderCheckpoint is slot's checkpoint as envoy_fanout's leader holds it now.
func LeaderCheckpoint(t testing.TB, ops Operators, slot uint32) listenerwire.FanoutCheckpoint {
	t.Helper()
	key := listenerwire.CheckpointKey(slot)
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](LastOn(t, ops.Leader(StateStream), StateStream, StateSubject(key)).Data)
	if err != nil {
		t.Fatalf("decode the checkpoint %s: %v", key, err)
	}
	return checkpoint
}

// MessageGet is the subject of a stream message get of stream.
func MessageGet(stream string) string { return "$JS.API.STREAM.MSG.GET." + stream }

// NextRead is the body of fan-out's read of the first message at or after seq on filter
// (bus.Client.NextBySubject).
func NextRead(seq uint64, filter string) string {
	return body(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
}

// LastRead is the body of fan-out's read of the newest message on subject
// (bus.Client.LastBySubject).
func LastRead(subject string) string {
	return body(struct {
		LastFor string `json:"last_by_subj"`
	}{subject})
}

// SeqRead is the body of fan-out's read of the message at seq (bus.Client.MessageAt).
func SeqRead(seq uint64) string {
	return body(struct {
		Seq uint64 `json:"seq"`
	}{seq})
}

func body(request any) string {
	out, err := json.Marshal(request)
	if err != nil {
		panic(err)
	}
	return string(out)
}

// RequireReplaced fails t unless replaced has put its answer in place of the server's by the time
// the test's wait ends (testnats.ReplacedAnswers.Replaced), which names.
func RequireReplaced(t testing.TB, which string, replaced *testnats.ReplacedAnswers) {
	t.Helper()
	testwait.Receive(t, "the proxy to answer "+which+" as the test chose", replaced.Replaced())
}

// AwaitRereads waits until reads, the answers a test replaces of a read an owner makes again while
// the read decides nothing, has matched three requests, or until ended reports that the wait is
// over, as where the owner stopped or took a source the read holds back, and reports whether reads
// matched them. It fails t where they matched more than one each every, the owner's retry interval,
// from when the wait began: an owner that reads again at once, rather than a retry interval later,
// spins on the read. what names the reads.
func AwaitRereads(t testing.TB, what string, reads *testnats.ReplacedAnswers, every time.Duration, ended func() bool) bool {
	t.Helper()
	return awaitRereads(t, what, reads, every, 1, ended)
}

// AwaitNextRereads is AwaitRereads for a next read (bus.Client.NextBySubject) whose filter the
// stream's leader shows a message on: the client sends each such read twice before it answers
// bus.ErrUnreadableSubject, so reads match two requests for each read.
func AwaitNextRereads(t testing.TB, what string, reads *testnats.ReplacedAnswers, every time.Duration, ended func() bool) bool {
	t.Helper()
	return awaitRereads(t, what, reads, every, 2, ended)
}

func awaitRereads(t testing.TB, what string, reads *testnats.ReplacedAnswers, every time.Duration, sends int, ended func() bool) bool {
	t.Helper()
	began := time.Now()
	n := testwait.Until(t, what+" to be made three times", func() (int, bool) {
		n := reads.Requests()
		return n, n >= 3*sends || ended()
	})
	if took := time.Since(began); n > sends*(int(took/every)+2) {
		t.Fatalf("%s were sent %d times in %v, more than %d each %v: the owner reads again at once", what, n, took, sends, every)
	}
	return n >= 3*sends
}

// LoggedError is the first error a record of records carries that is target (errors.Is), or nil:
// an arm logs the error its owner or router stopped with.
func LoggedError(records []slog.Record, target error) error {
	var found error
	for _, record := range records {
		record.Attrs(func(attr slog.Attr) bool {
			if err, ok := attr.Value.Any().(error); ok && errors.Is(err, target) {
				found = err
			}
			return found == nil
		})
		if found != nil {
			return found
		}
	}
	return nil
}

// heldFor is how long the helpers below watch a slot whose holder keeps it in the phase damaged:
// many contention rounds and retry intervals of a test arm, in which an owner that ran the slot
// would copy a source stored as the watch begins.
const heldFor = 3 * time.Second

// OwnerKey is the value of slot's owner key, the partition's or the router's, read at
// envoy_fanout's leader as the operators ops.
func OwnerKey(t testing.TB, ops Operators, slot uint32) listenerwire.FanoutOwner {
	t.Helper()
	data := LastOn(t, ops.Leader(StateStream), StateStream, StateSubject(store.OwnerKey(slot))).Data
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
	if err != nil {
		t.Fatalf("slot %d's owner key holds %s: %v", slot, data, err)
	}
	return owner
}

// RequireDamagedOwnerKey fails t unless the owner key of slot, the partition or the router slot,
// read at envoy_fanout's leader as the operators ops, holds the phase damaged with the damaged
// record of kind and stream at seq, under stream's identity at its leader now, and answers the
// key's value.
func RequireDamagedOwnerKey(t testing.TB, ops Operators, slot uint32, kind listenerwire.FanoutDamageKind, stream listenerwire.FanoutDamageStream, seq uint64) listenerwire.FanoutOwner {
	t.Helper()
	ctx := testnats.Context(t)
	status, err := ops.Leader(string(stream)).StreamStatus(ctx, string(stream), "")
	if err != nil {
		t.Fatalf("read %s's identity at its leader: %v", stream, err)
	}
	data := LastOn(t, ops.Leader(StateStream), StateStream, StateSubject(store.OwnerKey(slot))).Data
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
	want := listenerwire.FanoutDamage{Kind: kind, Stream: stream, StreamID: status.ID, Seq: seq}
	if err != nil || owner.Phase != listenerwire.FanoutPhaseDamaged || owner.Damaged == nil || owner.Damaged.Kind != want.Kind ||
		owner.Damaged.Stream != want.Stream || owner.Damaged.StreamID != want.StreamID || owner.Damaged.Seq != want.Seq {
		t.Fatalf("slot %d's owner key holds %s (%v), want the phase damaged with the record %+v", slot, data, err, want)
	}
	return owner
}

// AwaitTakeover waits until holder has taken slot, the partition or the router slot, at a term
// above above, and answers the owner key's value then: the key, read at envoy_fanout's leader as
// the operators ops, names holder at such a term with its copy fence installed, which only the
// takeover's last write records (store.Contender.Activate). It fails t where that takes longer
// than ReplicaLossBound from since.
func AwaitTakeover(t testing.TB, ops Operators, slot uint32, holder string, above uint64, since time.Time) listenerwire.FanoutOwner {
	t.Helper()
	for until := since.Add(ReplicaLossBound); ; testwait.Pause(100 * time.Millisecond) {
		data := LastOn(t, ops.Leader(StateStream), StateStream, StateSubject(store.OwnerKey(slot))).Data
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err == nil && owner.Holder == holder && owner.Term > above && owner.CopyFenceSeq != 0 {
			return owner
		}
		if time.Now().After(until) {
			t.Fatalf("%s has not taken slot %d at a term above %d within %v: its owner key holds %s (%v)", holder, slot, above, ReplicaLossBound, data, err)
		}
	}
}

// RequireStoresNothing fails t where ENVOY_MAILBOXES stores anything, or slot's owner key, the
// partition's or the router's, is written, from before arrive stores sources a running slot would
// copy until heldFor after it, each read at its stream's leader as the operators ops: the holder
// of a slot in the phase damaged stores no copy and no marker, and keeps the key as its takeover
// wrote it.
func RequireStoresNothing(t testing.TB, ops Operators, slot uint32, arrive func()) {
	t.Helper()
	ownerKey := StateSubject(store.OwnerKey(slot))
	mailboxes := func() uint64 {
		t.Helper()
		status, err := ops.Leader(native.MailboxStream).StreamStatus(testnats.Context(t), native.MailboxStream, "")
		if err != nil {
			t.Fatalf("read %s at its leader: %v", native.MailboxStream, err)
		}
		return status.LastSequence
	}
	stored, key := mailboxes(), LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence
	arrive()
	testwait.Pause(heldFor)
	if now := mailboxes(); now != stored {
		t.Fatalf("%s stored through %d, past %d before sources arrived, while slot %d's holder is to keep it in the phase damaged: the holder copies", native.MailboxStream, now, stored, slot)
	}
	if again := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence; again != key {
		t.Fatalf("slot %d's owner key is written again at %d, past its holder's write at %d in the phase damaged", slot, again, key)
	}
}

// RequireDamageRelease fails t unless the replica that holds slot, the partition or the router
// slot, in the phase damaged on a clock advance moves, reads the damage again, on the reads that
// reads replaces, once and only once store.DamageRelease has passed since the hold began, within
// ReplicaLossBound of that, and alerts at that read as records shows (DamageAlerts), while the
// slot's owner key, read at envoy_fanout's leader as the operators ops, keeps the holder's write;
// and unless, once end has ended the damage and store.DamageRelease more has passed, the key leaves
// the phase damaged within ReplicaLossBound.
func RequireDamageRelease(t testing.TB, ops Operators, slot uint32, advance func(time.Duration), reads *testnats.ReplacedAnswers, records func() []slog.Record, end func()) {
	t.Helper()
	ownerKey := StateSubject(store.OwnerKey(slot))
	last := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence
	requireHeld := func(what string) {
		t.Helper()
		if again := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence; again != last {
			t.Fatalf("%s: slot %d's owner key is written again at %d, past its holder's write at %d in the phase damaged", what, slot, again, last)
		}
	}
	before, alerts := reads.Requests(), DamageAlerts(records())
	advance(store.DamageRelease - time.Minute)
	testwait.Pause(heldFor)
	if n := reads.Requests(); n != before {
		t.Fatalf("the holder read the damage %d times before store.DamageRelease had passed since its takeover", n-before)
	}
	requireHeld("before store.DamageRelease")
	advance(time.Minute)
	for until := time.Now().Add(ReplicaLossBound); reads.Requests() == before || DamageAlerts(records()) == alerts; testwait.Pause(100 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("the holder read the damage %d times and alerted %d times within %v of store.DamageRelease passing since its takeover, want a read and an alert", reads.Requests()-before, DamageAlerts(records())-alerts, ReplicaLossBound)
		}
	}
	testwait.Pause(heldFor)
	if n := reads.Requests(); n != before+1 {
		t.Fatalf("the holder read the damage %d times once store.DamageRelease had passed, want once", n-before)
	}
	requireHeld("while the damage holds")
	end()
	advance(store.DamageRelease)
	for until := time.Now().Add(ReplicaLossBound); ; testwait.Pause(100 * time.Millisecond) {
		data := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Data
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err == nil && owner.Phase != listenerwire.FanoutPhaseDamaged {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("slot %d's owner key holds %s (%v) %v after a read store.DamageRelease after its damage ended, want it out of the phase damaged", slot, data, err, ReplicaLossBound)
		}
	}
}

// AheadClock is the clock of a replica whose holder a test moves past store.DamageRecheck or
// store.DamageRelease while its liveness renewals and other ticks go on in real time: its Now reads
// the wall clock plus what Advance has added, and its waits run on the wall clock. A moment it is
// handed (NewTimerAt, ResetAt, WithDeadline) is one as its Now reads it, and its wait ends when the
// wall clock reaches that moment less what was added. clocktest.WithNow(clock.Real(),
// clocktest.Held().Now) places such a wait on the wall clock's own reading, so each wait a ticker
// arms there runs long by what was added, and a holder's liveness key ages out once the test moves
// its clock. Advance fires nothing: a wait armed before it ends when the wall clock reaches it.
type AheadClock struct {
	clock.Clock
	added atomic.Int64
}

// Ahead is an AheadClock with nothing added.
func Ahead() *AheadClock { return &AheadClock{Clock: clock.Real()} }

// Advance adds d to what the clock's Now reads.
func (c *AheadClock) Advance(d time.Duration) { c.added.Add(int64(d)) }

func (c *AheadClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.added.Load())) }

// wall is at, a moment as Now reads it, on the wall clock.
func (c *AheadClock) wall(at time.Time) time.Time { return at.Add(-time.Duration(c.added.Load())) }

func (c *AheadClock) NewTimer(d time.Duration) clock.Timer {
	return aheadTimer{Timer: c.Clock.NewTimer(d), ahead: c}
}

func (c *AheadClock) NewTimerAt(at time.Time) clock.Timer {
	return aheadTimer{Timer: c.Clock.NewTimerAt(c.wall(at)), ahead: c}
}

func (c *AheadClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return aheadTimer{Timer: c.Clock.AfterFunc(d, f), ahead: c}
}

func (c *AheadClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadline(ctx, c.wall(at))
}

// aheadTimer is a wall-clock timer of an AheadClock, armed again for a moment as its Now reads it.
type aheadTimer struct {
	clock.Timer
	ahead *AheadClock
}

func (t aheadTimer) ResetAt(at time.Time) bool { return t.Timer.ResetAt(t.ahead.wall(at)) }

// DamageAlert is the stream and the sequence of the first damage alert of records (damageAlert),
// the alert of an owner that a record it cannot load stops (store.DamagedError), and false where
// none is there.
func DamageAlert(records []slog.Record) (stream string, seq uint64, ok bool) {
	for _, record := range records {
		if stream, seq, ok := damageAlert(record); ok {
			return stream, seq, true
		}
	}
	return "", 0, false
}

// DamageAlerts is how many damage alerts records holds (damageAlert): the alert of an owner that
// damage stopped (DamageAlert), and of a holder whose read of the damage finds it holding
// (store.Owner.HoldDamaged).
func DamageAlerts(records []slog.Record) int {
	n := 0
	for _, record := range records {
		if _, _, ok := damageAlert(record); ok {
			n++
		}
	}
	return n
}

// damageAlert is the stream and the sequence record names where it is a damage alert: an Error
// that names the damaged record as store.DamagedError holds it, its stream, the stream's identity
// and its sequence. Other alerts name a stream too, such as a key the stream's index lists and a
// read cannot load (store.ErrKeyUnavailable), and are no damage alert.
func damageAlert(record slog.Record) (stream string, seq uint64, ok bool) {
	if record.Level != slog.LevelError {
		return "", 0, false
	}
	var identity, sequence bool
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "stream":
			stream = attr.Value.String()
		case "stream_id":
			identity = true
		case "seq":
			seq, sequence = attr.Value.Uint64(), true
		}
		return true
	})
	if stream == "" || !identity || !sequence {
		return "", 0, false
	}
	return stream, seq, true
}
