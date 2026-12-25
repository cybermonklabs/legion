//go:build natslive

package store_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// markOwner is the owner token of the marks these tests write.
const markOwner = "legion"

// markAt is a standing mark of session sid at version, written under term.
func markAt(sid string, version uint64, term native.MarkTerm) native.MarkRecord {
	return native.MarkRecord{
		Owner: markOwner, Actor: "actor-legion", BindingGeneration: 1, N: version, PublicationID: "0123456789abcdef0123456789abcdef",
		Lane: native.OwnerWakePrefix + markOwner, Source: native.MarkPosition{StreamID: "NOTIFY1", Seq: 100 + version},
		MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), Host: new("host-a"), Title: new("a title " + sid),
		StoredVisibility: &native.Visibility{Known: true, Projects: []string{project}}, Version: version, Term: term,
	}
}

// encodedMark is rec as mark.<sid> holds it.
func encodedMark(t *testing.T, rec native.MarkRecord) []byte {
	t.Helper()
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the mark record: %v", err)
	}
	return value
}

// copyOf is rec's copy as markcopy.<sid> holds it.
func copyOf(t *testing.T, rec native.MarkRecord) []byte {
	t.Helper()
	value, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	if err != nil {
		t.Fatalf("encode the mark copy: %v", err)
	}
	return value
}

// tombstoneOf is the tombstone of rec, ended by its owner's end (b) and deleted, as markcopy.<sid>
// holds it.
func tombstoneOf(t *testing.T, rec native.MarkRecord) []byte {
	t.Helper()
	value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &native.MarkTombstone{
		Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, Case: native.MarkEndCaseB, N: rec.N,
		DeletedAt: rec.MarkedAt.Add(time.Hour), Version: rec.Version + 1, Term: rec.Term,
	}})
	if err != nil {
		t.Fatalf("encode the tombstone: %v", err)
	}
	return value
}

// copyVersion is the version the copy value holds.
func copyVersion(t *testing.T, value []byte) uint64 {
	t.Helper()
	c, err := native.DecodeMarkCopy(value)
	if err != nil {
		t.Fatalf("decode the mark copy: %v", err)
	}
	switch {
	case c.Record != nil:
		return c.Record.Version
	case c.Tombstone != nil:
		return c.Tombstone.Version
	}
	return c.Version
}

// termOf is owner's term as a mark's writer names it, under envoy_fanout's identity.
func (w *world) termOf(t *testing.T, owner *store.Owner) native.MarkTerm {
	t.Helper()
	return native.MarkTerm{Counter: owner.Term(), StreamID: w.streamID(t, stateStream)}
}

// fanoutKey is key's newest message in envoy_fanout, read at the leader, and whether the key holds
// a value: false where the stream holds no message of it or its newest is a purge marker.
func (w *world) fanoutKey(t *testing.T, key string) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, stateSubject(key))
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatalf("read %s at envoy_fanout's leader: %v", key, err)
	}
	return msg, natsgo.Header(msg.Header).Get("KV-Operation") == ""
}

// requireFanoutKey fails the test unless key holds value at seq.
func (w *world) requireFanoutKey(t *testing.T, what, key string, value []byte, seq uint64) {
	t.Helper()
	msg, ok := w.fanoutKey(t, key)
	if !ok || msg.Sequence != seq || !slices.Equal(msg.Data, value) {
		t.Fatalf("%s: %s holds %q at %d (a value %t), want %q at %d", what, key, msg.Data, msg.Sequence, ok, value, seq)
	}
}

// requireRunning fails the test unless owner has not stopped.
func requireRunning(t *testing.T, what string, owner *store.Owner) {
	t.Helper()
	if err := owner.Err(); err != nil {
		t.Fatalf("%s: the owner stopped: %v", what, err)
	}
}

// requireRefusedAndStopped fails the test unless err is a deposed owner's refusal: the owner's stop
// for ErrStateWriteRefused, a higher term holding the partition.
func requireRefusedAndStopped(t *testing.T, what string, err error, owner *store.Owner) {
	t.Helper()
	requireStop(t, what, err, store.ErrStateWriteRefused)
	if !errors.Is(err, store.ErrSuperseded) {
		t.Fatalf("%s: %v, want it superseded", what, err)
	}
	if owner.Err() == nil {
		t.Fatalf("%s: the deposed owner is still running", what)
	}
}

// noSubjectsInfo is a STREAM.INFO answer, of a leader, that lists no subject under its filter: a
// stale index's answer, which the expect-empty guard reads as the subject holding nothing.
var noSubjectsInfo = testnats.Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"offset":0,"limit":100000,` +
	`"state":{"messages":0,"bytes":0,"first_seq":0,"last_seq":0,"consumer_count":0},"cluster":{"name":"envoy","leader":"n1"}}`)}

// An owner's own mark keys of envoy_fanout (Owner.WriteOwnKey, PurgeOwnKey, PurgeUnreadableKey) are
// fenced on the owner key. A write is one atomic batch of the key conditioned on its own last
// sequence and the key again conditioned on the owner key's revision: a create goes through the
// expect-empty guard and a raise at the key's revision lands, each answering the batch's sequence,
// and the owner's next state batch still lands; a write whose key's own last sequence moved, a copy
// write that expects a revision below the copy's current one among them, is refused with the copy's
// version unchanged (CR2 (iii)); a create whose guard reads a standing tombstone as absent is refused
// at expectation 0, reads the key again and never writes over it (CR8). A purge (PurgeOwnKey) is a
// marker conditioned on the key's revision in a batch that writes the owner's record again at its
// revision: one whose key moved since its read is refused, the newer value kept; one whose answer is
// lost takes the revision its owner key then holds, so the owner's next state batch lands. A deposed
// owner's write, its create of markheld.<sid> (CR23), its purge and its purge of an unreadable key
// are each refused, and each stops it superseded.
func TestWriteOwnKeyIsFencedByTheOwnerKey(t *testing.T) {
	w := startWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	term := w.termOf(t, a)
	session := sid(p)
	copyKey := native.MarkCopyKeyPrefix + session

	v1 := copyOf(t, markAt(session, 1, term))
	first, err := a.WriteOwnKey(ctx, copyKey, v1, 0)
	if err != nil {
		t.Fatalf("A's create of %s: %v", copyKey, err)
	}
	w.requireFanoutKey(t, "after A's create", copyKey, v1, first)
	v2 := copyOf(t, markAt(session, 2, term))
	second, err := a.WriteOwnKey(ctx, copyKey, v2, first)
	if err != nil {
		t.Fatalf("A's raise of %s at %d: %v", copyKey, first, err)
	}
	w.requireFanoutKey(t, "after A's raise", copyKey, v2, second)
	if _, err := a.WriteOwnKey(ctx, copyKey, copyOf(t, markAt(session, 1, term)), first); !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Fatalf("A's copy write at %d, below the copy's revision %d: %v, want it refused for its last sequence", first, second, err)
	}
	requireRunning(t, "after the refused copy write", a)
	w.requireFanoutKey(t, "after the copy write below its revision", copyKey, v2, second)
	if got, _ := w.fanoutKey(t, copyKey); copyVersion(t, got.Data) != 2 {
		t.Fatalf("the copy's version is %d after the refused write, want 2", copyVersion(t, got.Data))
	}
	w.advanceTo(t, a, 1)

	t.Run("a purge whose key moved since its read is refused, the newer value kept", func(t *testing.T) {
		v3 := copyOf(t, markAt(session, 3, term))
		third, err := a.WriteOwnKey(ctx, copyKey, v3, second)
		if err != nil {
			t.Fatalf("A's write of %s at %d: %v", copyKey, second, err)
		}
		if _, err := a.PurgeOwnKey(ctx, copyKey, second); !errors.Is(err, bus.ErrWrongLastSequence) {
			t.Fatalf("A's purge of %s at %d, below its revision %d: %v, want it refused for its last sequence", copyKey, second, third, err)
		}
		requireRunning(t, "after the refused purge", a)
		w.requireFanoutKey(t, "after the refused purge", copyKey, v3, third)
		before := a.Revision()
		purged, err := a.PurgeOwnKey(ctx, copyKey, third)
		if err != nil {
			t.Fatalf("A's purge of %s at %d: %v", copyKey, third, err)
		}
		if _, ok := w.fanoutKey(t, copyKey); ok {
			t.Fatalf("%s holds a value after its purge", copyKey)
		}
		if owner, _ := w.fanoutKey(t, store.OwnerKey(p)); purged <= before || a.Revision() != purged || owner.Sequence != purged {
			t.Fatalf("A's purge answered %d; A's revision is %d and its owner key at %d, want all three the purge's commit, past %d", purged, a.Revision(), owner.Sequence, before)
		}
		w.advanceTo(t, a, 2)
	})

	t.Run("a create whose guard reads a tombstone as absent is refused and reads again", func(t *testing.T) {
		key := native.MarkCopyKeyPrefix + "ses_store_cr8"
		tombstone := tombstoneOf(t, markAt("ses_store_cr8", 4, term))
		at, err := a.WriteOwnKey(ctx, key, tombstone, 0)
		if err != nil {
			t.Fatalf("A's write of the tombstone: %v", err)
		}
		batches := aProxy.RecordAnswers(stateSubject(key), "Nats-Batch-Commit")
		stale := aProxy.StaleAnswers("$JS.API.STREAM.INFO."+stateStream, `"subjects_filter":"`+stateSubject(key)+`"`, 1, noSubjectsInfo)
		_, err = a.WriteOwnKey(ctx, key, copyOf(t, markAt("ses_store_cr8", 5, term)), 0)
		if !errors.Is(err, bus.ErrSubjectExists) {
			t.Fatalf("A's create over a tombstone its guard read as absent: %v, want the guard's read again to find the tombstone", err)
		}
		requireRunning(t, "after the refused create", a)
		answers := batches.Answers()
		if stale.Requests() < 2 || len(answers) != 1 || !slices.ContainsFunc(answers, func(a testnats.Answer) bool { return slices.Contains([]string{"10071", "10164"}, errCode(a)) }) {
			t.Fatalf("the guard read %s's index %d times and the batches answered %q, want the index read again after one batch refused for its last sequence", key, stale.Requests(), answers)
		}
		w.requireFanoutKey(t, "after the create its guard read as absent", key, tombstone, at)
	})

	t.Run("a purge whose answer is lost takes its owner key's revision", func(t *testing.T) {
		key := native.MarkCopyKeyPrefix + "ses_store_lost"
		at, err := a.WriteOwnKey(ctx, key, copyOf(t, markAt("ses_store_lost", 1, term)), 0)
		if err != nil {
			t.Fatalf("A's write of %s: %v", key, err)
		}
		lost := aProxy.LoseAnswers(stateSubject(store.OwnerKey(p)), "Nats-Batch-Commit", 1, 0)
		before := a.Revision()
		purged, err := a.PurgeOwnKey(ctx, key, at)
		testwait.Receive(t, "the purge's lost answer", lost.Lost())
		if err != nil {
			t.Fatalf("A's purge whose answer was lost: %v", err)
		}
		if owner, _ := w.fanoutKey(t, store.OwnerKey(p)); purged <= before || a.Revision() != owner.Sequence {
			t.Fatalf("A's purge whose answer was lost answered %d; A's revision is %d and its owner key at %d, want A's revision the owner key's, past %d", purged, a.Revision(), owner.Sequence, before)
		}
		w.advanceTo(t, a, 3)
		requireRunning(t, "after the state batch past the lost purge", a)
	})

	t.Run("a deposed owner's write is refused", func(t *testing.T) {
		v, err := a.WriteOwnKey(ctx, copyKey, copyOf(t, markAt(session, 9, term)), 0)
		if err != nil {
			t.Fatalf("A's write of %s: %v", copyKey, err)
		}
		b, _, _ := w.acquire(t, 1, config(p, holderB))
		_, err = a.WriteOwnKey(ctx, copyKey, copyOf(t, markAt(session, 10, term)), v)
		requireRefusedAndStopped(t, "the deposed A's write", err, a)
		w.requireFanoutKey(t, "after the deposed write", copyKey, copyOf(t, markAt(session, 9, term)), v)

		heldKey := native.MarkHeldKeyPrefix + session
		held, err := native.EncodeMarkHeld(native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: native.MarkIdentities{Marks: "marks-1", Fanout: "fanout-1"}, After: native.MarkIdentities{Marks: "marks-2", Fanout: "fanout-1"}})
		if err != nil {
			t.Fatalf("encode a markheld value: %v", err)
		}
		c, _, _ := w.acquire(t, 2, config(p, holderC))
		_, err = b.WriteOwnKey(ctx, heldKey, held, 0)
		requireRefusedAndStopped(t, "the deposed B's create of "+heldKey, err, b)
		if msg, ok := w.fanoutKey(t, heldKey); ok {
			t.Fatalf("the deposed B's create of %s left %q at %d", heldKey, msg.Data, msg.Sequence)
		}

		purgeable, err := c.WriteOwnKey(ctx, heldKey, held, 0)
		if err != nil {
			t.Fatalf("C's create of %s: %v", heldKey, err)
		}
		d, _, _ := w.acquire(t, 0, config(p, holderA))
		_, err = c.PurgeOwnKey(ctx, heldKey, purgeable)
		requireRefusedAndStopped(t, "the deposed C's purge of "+heldKey, err, c)
		w.requireFanoutKey(t, "after the deposed purge", heldKey, held, purgeable)

		wakeKey, err := native.EncodeWakeKeyValue(native.WakeKeyValue{FirstWakeOwed: true})
		if err != nil {
			t.Fatalf("encode a wake-key value: %v", err)
		}
		if _, err := d.WriteOwnKey(ctx, native.WakeKeyKey, wakeKey, 0); err != nil {
			t.Fatalf("D's write of %s: %v", native.WakeKeyKey, err)
		}
		if _, err := d.PurgeUnreadableKey(ctx, native.WakeKeyKey); err != nil {
			t.Fatalf("D's purge of %s, as one whose revision cannot be read: %v", native.WakeKeyKey, err)
		}
		identity, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: "marks-1"})
		if err != nil {
			t.Fatalf("encode an identity record: %v", err)
		}
		if _, ok := w.fanoutKey(t, native.WakeKeyKey); ok {
			t.Fatalf("%s holds a value after D's purge", native.WakeKeyKey)
		}
		marksIdentity, err := d.WriteOwnKey(ctx, native.MarksIdentityKey, identity, 0)
		if err != nil {
			t.Fatalf("D's write of %s: %v", native.MarksIdentityKey, err)
		}
		w.acquire(t, 1, config(p, holderB))
		_, err = d.PurgeUnreadableKey(ctx, native.MarksIdentityKey)
		requireRefusedAndStopped(t, "the deposed D's purge of "+native.MarksIdentityKey, err, d)
		w.requireFanoutKey(t, "after the deposed purge of an unreadable key", native.MarksIdentityKey, identity, marksIdentity)
	})
}

// errCode is the JetStream error code a stream's answer names, "" for none.
func errCode(a testnats.Answer) string {
	var answer struct {
		Error *struct {
			Code int `json:"err_code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(a.Data, &answer); err != nil || answer.Error == nil {
		return ""
	}
	return strconv.Itoa(answer.Error.Code)
}

// A takeover drops the gate (copy rules, "The gate"): once A records a gate in its owner key
// (Owner.RecordGate), the owner key B's takeover writes holds none, and none once B activates.
func TestATakeoverDropsTheGate(t *testing.T) {
	w := startWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	gate := listenerwire.FanoutGate{MarksStreamID: "marks-1", FanoutStreamID: w.streamID(t, stateStream), ReconcileGen: 3, HeldSessions: 1}
	if err := a.RecordGate(ctx, gate); err != nil {
		t.Fatalf("A records its gate: %v", err)
	}
	if got, _ := w.ownerKey(t, p); got.Gate == nil || got.Gate.Term != a.Term() {
		t.Fatalf("A's owner key holds the gate %+v, want A's under its term %d", got.Gate, a.Term())
	}
	b, _, _ := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	if got, _ := w.ownerKey(t, p); got.Holder != holderB || got.Gate != nil {
		t.Fatalf("B's takeover wrote the owner key %+v with the gate %+v, want B's with none", got, got.Gate)
	}
	installBoth(t, b)
	if _, err := b.Activate(ctx); err != nil {
		t.Fatalf("B's activation: %v", err)
	}
	if got, _ := w.ownerKey(t, p); got.Gate != nil {
		t.Fatalf("B's activation wrote the owner key with the gate %+v, want none", got.Gate)
	}
}
