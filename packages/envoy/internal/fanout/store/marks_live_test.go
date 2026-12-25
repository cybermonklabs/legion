//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The streams of the mark stores.
const (
	marksStream = "KV_" + native.MarksBucket
	endsStream  = "KV_" + native.EndsBucket
)

func marksSubject(key string) string { return "$KV." + native.MarksBucket + "." + key }

func endsSubject(key string) string { return "$KV." + native.EndsBucket + "." + key }

// marksRig is a world with the mark stores, partition 0's owner A on a connection of its own
// through ownerProxy, the replica's pinned connection through proxy, and partition 0's marks store
// adapter on it with hooks set.
type marksRig struct {
	w          *world
	owner      *store.Owner
	ownerProxy *testnats.Proxy
	pinned     *store.PinnedClient
	proxy      *testnats.Proxy
	hooks      *fanouttest.MarkHooks
	marks      *store.Marks
}

// startMarks starts a marksRig.
func startMarks(t *testing.T) *marksRig {
	t.Helper()
	w := startWorldOf(t, fanouttest.Options{Marks: true})
	owner, _, ownerProxy := w.acquire(t, 0, config(0, holderA))
	proxy := testnats.StartProxy(t, w.rig.Servers[0].URL())
	r := &marksRig{w: w, owner: owner, ownerProxy: ownerProxy, pinned: w.rig.KeepPinned(t, proxy.URL()), proxy: proxy, hooks: fanouttest.NewMarkHooks()}
	r.marks = r.open(t)
	return r
}

// open is a new adapter of partition 0 on the rig's pinned connection, as a restart opens one.
func (r *marksRig) open(t *testing.T) *store.Marks {
	t.Helper()
	marks, err := store.OpenMarks(testnats.Context(t), r.pinned, store.MarksConfig{Partition: 0, Partitions: readerPartitions, Hooks: r.hooks.Hooks()})
	if err != nil {
		t.Fatalf("open partition 0's marks store adapter: %v", err)
	}
	return marks
}

// record is mark.<sid> read at envoy_session_marks' leader, and whether it holds a value.
func (r *marksRig) record(t *testing.T, sid string) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := r.w.ops.Leader(marksStream).LastBySubject(testnats.Context(t), marksStream, marksSubject(native.MarkRecordKeyPrefix+sid))
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatalf("read mark.%s at the leader: %v", sid, err)
	}
	return msg, true
}

// recordVersion is the version value, a mark record, holds.
func recordVersion(t *testing.T, value []byte) uint64 {
	t.Helper()
	rec, err := native.DecodeMarkRecord(value)
	if err != nil {
		t.Fatalf("decode the mark record: %v", err)
	}
	return rec.Version
}

// create is the write of sid's first mark at version, a create of both its copy and its record.
func (r *marksRig) create(t *testing.T, sid string, version uint64) store.MarkWrite {
	t.Helper()
	rec := markAt(sid, version, r.w.termOf(t, r.owner))
	return store.MarkWrite{Session: sid, Copy: copyOf(t, rec), Record: encodedMark(t, rec)}
}

// write is Write of w, which must answer a WriteResult.
func (r *marksRig) write(t *testing.T, ctx context.Context, w store.MarkWrite) store.WriteResult {
	t.Helper()
	result, err := r.marks.Write(ctx, r.owner, w)
	if err != nil {
		t.Fatalf("the write of %s's mark: %v", w.Session, err)
	}
	return result
}

// described is result as a failure names it: an Unknown with its error, and any other result as
// it is.
func described(result store.WriteResult) string {
	if unknown, ok := result.(store.Unknown); ok {
		return fmt.Sprintf("Unknown (%v)", unknown.Err)
	}
	return fmt.Sprintf("%#v", result)
}

// stored is the revision result names, failing the test unless it is Stored.
func stored(t *testing.T, what string, result store.WriteResult) uint64 {
	t.Helper()
	s, ok := result.(store.Stored)
	if !ok {
		t.Fatalf("%s answered %#v, want it stored", what, result)
	}
	return s.Revision
}

// copyRevision is markcopy.<sid>'s revision, which must hold a value.
func (r *marksRig) copyRevision(t *testing.T, sid string) uint64 {
	t.Helper()
	msg, ok := r.w.fanoutKey(t, native.MarkCopyKeyPrefix+sid)
	if !ok {
		t.Fatalf("markcopy.%s holds no value", sid)
	}
	return msg.Sequence
}

// put stores value on key of stream's bucket as its operator, another writer than fan-out, and
// answers its sequence.
func (r *marksRig) put(t *testing.T, stream, subject string, value []byte) uint64 {
	t.Helper()
	ack, err := r.w.ops.JetStream(stream).Publish(testnats.Context(t), subject, value)
	if err != nil {
		t.Fatalf("store %s as the operator: %v", subject, err)
	}
	return ack.Sequence
}

// Each step of a mark's write in the copy rules' order replays to one copy and one record at one
// version. A create held before its record put has written its copy, at the new version, and no
// record (CR1). A copy write whose answer is lost sends no record put, and the replay, which reads
// the copy written, writes the copy again at its revision and the record: one copy and one record,
// at the mark's version. A record put whose answer is lost is answered Unknown, and its resend
// through the guard finds the record that landed, the put's own bytes. A crash between the copy's
// tombstone and the record's STREAM.MSG.DELETE leaves both, and the restart's adapter deletes the
// record by sequence once; a delete whose answer is lost has deleted it, and the restart deletes
// nothing more: one tombstone and no record.
func TestACrashAfterEachMarkWriteStepReplaysToOneRecord(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)

	t.Run("a create held before its record put has written its copy alone", func(t *testing.T) {
		const sid = "ses_mark_cr1"
		w := r.create(t, sid, 1)
		hold := r.hooks.HoldRecordWrite(sid)
		written := make(chan store.WriteResult, 1)
		go func() {
			result, err := r.marks.Write(ctx, r.owner, w)
			if err != nil {
				t.Errorf("the create of %s's mark: %v", sid, err)
			}
			written <- result
		}()
		testwait.Receive(t, "the create's record put to reach its hold", hold.Held())
		msg, ok := r.w.fanoutKey(t, native.MarkCopyKeyPrefix+sid)
		if !ok || copyVersion(t, msg.Data) != 1 {
			t.Fatalf("while the record put is held, markcopy.%s holds %q (a value %t), want the copy at version 1", sid, msg.Data, ok)
		}
		if msg, ok := r.record(t, sid); ok {
			t.Fatalf("while the record put is held, mark.%s holds %q at %d, want none", sid, msg.Data, msg.Sequence)
		}
		hold.Release()
		stored(t, "the create once released", testwait.Receive(t, "the create once released", written))
	})

	t.Run("a copy whose answer is lost replays to one copy and one record", func(t *testing.T) {
		const sid = "ses_mark_copy_lost"
		w := r.create(t, sid, 1)
		lost := r.ownerProxy.LoseAnswers(stateSubject(native.MarkCopyKeyPrefix+sid), "Nats-Batch-Commit", 1, 0)
		if result, err := r.marks.Write(ctx, r.owner, w); !errors.Is(err, store.ErrWriteUnavailable) {
			t.Fatalf("the write whose copy answer was lost answered %#v, %v; want the copy's outcome unknown", result, err)
		}
		testwait.Receive(t, "the copy's lost answer", lost.Lost())
		if msg, ok := r.record(t, sid); ok {
			t.Fatalf("the write whose copy answer was lost put mark.%s at %d", sid, msg.Sequence)
		}
		copied, err := r.marks.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+sid)
		if err != nil || !copied.Found || !bytes.Equal(copied.Value, w.Copy) {
			t.Fatalf("the replay's read of markcopy.%s answered %+v, %v; want the copy written", sid, copied, err)
		}
		w.CopyLast = copied.Revision
		revision := stored(t, "the replay", r.write(t, ctx, w))
		msg, ok := r.record(t, sid)
		copyMsg, _ := r.w.fanoutKey(t, native.MarkCopyKeyPrefix+sid)
		if !ok || msg.Sequence != revision || recordVersion(t, msg.Data) != 1 || copyVersion(t, copyMsg.Data) != 1 {
			t.Fatalf("after the replay mark.%s holds %q at %d and its copy %q, want both at version 1, the record at %d", sid, msg.Data, msg.Sequence, copyMsg.Data, revision)
		}
		if n := len(r.w.messagesOn(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid))); n != 1 {
			t.Fatalf("envoy_session_marks holds %d messages of mark.%s, want one", n, sid)
		}
	})

	t.Run("a record whose answer is lost is sent again and lands once", func(t *testing.T) {
		const sid = "ses_mark_record_lost"
		w := r.create(t, sid, 1)
		lost := r.proxy.LoseAnswers(marksSubject(native.MarkRecordKeyPrefix+sid), "", 1, 0)
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		result := r.write(t, bounded, w)
		cancel()
		testwait.Receive(t, "the record put's lost answer", lost.Lost())
		if _, ok := result.(store.Unknown); !ok {
			t.Fatalf("the record put whose answer was lost answered %#v, want Unknown", result)
		}
		again, err := r.marks.PutRecordAgain(ctx, r.owner, w, 0)
		if refused, ok := again.(store.Refused); err != nil || !ok || !refused.WrongLastSequence() {
			t.Fatalf("the create's resend answered %#v, %v; want refused as a 10071 by the guard's read", again, err)
		}
		read, err := r.marks.Record(ctx, sid)
		if err != nil || !read.Found || !bytes.Equal(read.Value, w.Record) {
			t.Fatalf("the leader read of mark.%s answered %+v, %v; want the first put's bytes", sid, read, err)
		}
		if n := len(r.w.messagesOn(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid))); n != 1 {
			t.Fatalf("envoy_session_marks holds %d messages of mark.%s, want one", n, sid)
		}
	})

	deleteOf := func(t *testing.T, sid string) (store.MarkDelete, uint64) {
		t.Helper()
		w := r.create(t, sid, 1)
		revision := stored(t, "the create of "+sid, r.write(t, ctx, w))
		rec := markAt(sid, 1, r.w.termOf(t, r.owner))
		return store.MarkDelete{Session: sid, Seq: revision, Tombstone: tombstoneOf(t, rec), CopyLast: r.copyRevision(t, sid)}, revision
	}
	restart := func(t *testing.T, sid string, d store.MarkDelete) {
		t.Helper()
		marks := r.open(t)
		read, err := marks.Record(ctx, sid)
		if err != nil {
			t.Fatalf("the restart's read of mark.%s: %v", sid, err)
		}
		copied, err := marks.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+sid)
		if err != nil || !bytes.Equal(copied.Value, d.Tombstone) {
			t.Fatalf("the restart's read of markcopy.%s answered %+v, %v; want the tombstone", sid, copied, err)
		}
		if !read.Found {
			return
		}
		d.Seq, d.CopyLast = read.Revision, copied.Revision
		if err := marks.Delete(ctx, r.owner, d); err != nil {
			t.Fatalf("the restart's delete of mark.%s at %d: %v", sid, read.Revision, err)
		}
	}
	requireDeleted := func(t *testing.T, sid string, d store.MarkDelete) {
		t.Helper()
		if msg, ok := r.record(t, sid); ok {
			t.Fatalf("mark.%s holds %q at %d after the restart, want no record", sid, msg.Data, msg.Sequence)
		}
		if msg, ok := r.w.fanoutKey(t, native.MarkCopyKeyPrefix+sid); !ok || !bytes.Equal(msg.Data, d.Tombstone) {
			t.Fatalf("markcopy.%s holds %q after the restart, want the tombstone", sid, msg.Data)
		}
	}

	t.Run("a crash between the tombstone and the record's delete: the restart deletes it once", func(t *testing.T) {
		const sid = "ses_mark_crash_delete"
		d, _ := deleteOf(t, sid)
		if _, err := r.owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+sid, d.Tombstone, d.CopyLast); err != nil {
			t.Fatalf("the tombstone before the crash: %v", err)
		}
		deletes := r.proxy.LoseAnswers("$JS.API.STREAM.MSG.DELETE."+marksStream, "", 0, 0)
		restart(t, sid, d)
		if n := deletes.Requests(); n != 1 {
			t.Fatalf("the restart sent %d deletes of envoy_session_marks, want one", n)
		}
		requireDeleted(t, sid, d)
	})

	t.Run("a lost answer of the record's delete: the restart deletes nothing more", func(t *testing.T) {
		const sid = "ses_mark_lost_delete"
		d, _ := deleteOf(t, sid)
		lost := r.proxy.LoseAnswers("$JS.API.STREAM.MSG.DELETE."+marksStream, "", 1, 0)
		if err := r.marks.Delete(ctx, r.owner, d); err == nil {
			t.Fatalf("the delete whose answer was lost answered no error")
		}
		testwait.Receive(t, "the delete's lost answer", lost.Lost())
		restart(t, sid, d)
		if n := lost.Requests(); n != 1 {
			t.Fatalf("%d deletes of envoy_session_marks were sent, want one", n)
		}
		requireDeleted(t, sid, d)
	})
}

// A record put is a compare-and-set on the record's revision, so a raise sent at a revision the
// record has moved past is refused (Refused.WrongLastSequence) and the record keeps its higher
// version.
func TestARecordWriteNeverLowersTheVersion(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	const sid = "ses_mark_version"
	term := r.w.termOf(t, r.owner)
	first := stored(t, "the create", r.write(t, ctx, r.create(t, sid, 1)))
	raise := markAt(sid, 2, term)
	stored(t, "the raise", r.write(t, ctx, store.MarkWrite{Session: sid, Copy: copyOf(t, raise), CopyLast: r.copyRevision(t, sid), Record: encodedMark(t, raise), RecordLast: first}))
	older := markAt(sid, 1, term)
	older.Title = new("an older write")
	result, err := r.marks.PutRecordAgain(ctx, r.owner, store.MarkWrite{Session: sid, Record: encodedMark(t, older), RecordLast: first}, first)
	if refused, ok := result.(store.Refused); err != nil || !ok || !refused.WrongLastSequence() {
		t.Fatalf("a put at revision %d, which the record moved past, answered %#v, %v; want it refused for its last sequence", first, result, err)
	}
	if msg, ok := r.record(t, sid); !ok || recordVersion(t, msg.Data) != 2 {
		t.Fatalf("mark.%s holds %q, want the record at version 2", sid, msg.Data)
	}
}

// inFlight reports whether result is Unknown for JetStream's 10164: another write of the subject
// was still in flight at the stream's leader.
func inFlight(result store.WriteResult) bool {
	unknown, ok := result.(store.Unknown)
	var refusal *jetstream.APIError
	return ok && errors.As(unknown.Err, &refusal) && refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

// A record put sent again at the same revision lands once. With the first put held past its
// timeout (fanouttest.MarkHooks.HoldRecordWritePastTheTimeout), the write answers Unknown and the
// put lands ahead of its resend, at the resend for a raise and right after the next leader read of
// the record for a create: the raise's resend is refused for its last sequence, once it is past
// the in-flight answer (10164, Unknown) that the held put, sent just ahead of it, can give it, and
// sent again while it has that answer, as the resend rule says; the create's resend is answered by
// the guard's read of a value, the leader read showing the first put's bytes in each. With another
// writer's record landed first and the first two answers dropped
// (DropRecordAnswers), the write and its first resend answer Unknown and the second resend is
// refused for its last sequence, or, for a create, by the guard's read of a value, and the record
// stays the other writer's.
func TestAPutSentAgainAtTheSameRevisionLandsOnce(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	term := r.w.termOf(t, r.owner)
	raiseOf := func(t *testing.T, sid string) (store.MarkWrite, uint64) {
		t.Helper()
		first := stored(t, "the create of "+sid, r.write(t, ctx, r.create(t, sid, 1)))
		raise := markAt(sid, 2, term)
		return store.MarkWrite{Session: sid, Copy: copyOf(t, raise), CopyLast: r.copyRevision(t, sid), Record: encodedMark(t, raise), RecordLast: first}, first
	}
	requireRefused := func(t *testing.T, what string, result store.WriteResult, err error, guard bool) {
		t.Helper()
		refused, ok := result.(store.Refused)
		if err != nil || !ok || !refused.WrongLastSequence() || guard != (refused.Reason.Description == bus.ErrSubjectExists.Error()) {
			t.Fatalf("%s answered %s, %v; want it refused as a 10071, by the guard's read %t", what, described(result), err, guard)
		}
	}
	requireUnknown := func(t *testing.T, what string, result store.WriteResult, err error) {
		t.Helper()
		if _, ok := result.(store.Unknown); err != nil || !ok {
			t.Fatalf("%s answered %s, %v; want Unknown", what, described(result), err)
		}
	}
	requireRecord := func(t *testing.T, sid string, value []byte) {
		t.Helper()
		read, err := r.marks.Record(ctx, sid)
		if err != nil || !read.Found || !bytes.Equal(read.Value, value) {
			t.Fatalf("the leader read of mark.%s answered %+v, %v; want %q", sid, read, err, value)
		}
	}

	t.Run("a raise held past its timeout lands ahead of its resend", func(t *testing.T) {
		const sid = "ses_again_raise"
		w, first := raiseOf(t, sid)
		held := r.hooks.HoldRecordWritePastTheTimeout(sid)
		result, err := r.marks.Write(ctx, r.owner, w)
		requireUnknown(t, "the raise held past its timeout", result, err)
		testwait.Receive(t, "the raise's put to be kept", held.Held())
		if msg, _ := r.record(t, sid); msg.Sequence != first {
			t.Fatalf("mark.%s moved to %d while its put was kept unsent", sid, msg.Sequence)
		}
		again := testwait.Until(t, "the raise's resend to be answered once the held put is no longer in flight", func() (store.WriteResult, bool) {
			result, err := r.marks.PutRecordAgain(ctx, r.owner, w, first)
			if err != nil {
				t.Fatalf("the raise's resend: %v", err)
			}
			return result, !inFlight(result)
		})
		requireRefused(t, "the raise's resend", again, nil, false)
		requireRecord(t, sid, w.Record)
	})

	t.Run("a create held past its timeout lands right after the next read", func(t *testing.T) {
		const sid = "ses_again_create"
		w := r.create(t, sid, 1)
		held := r.hooks.HoldRecordWritePastTheTimeout(sid)
		result, err := r.marks.Write(ctx, r.owner, w)
		requireUnknown(t, "the create held past its timeout", result, err)
		testwait.Receive(t, "the create's put to be kept", held.Held())
		if read, err := r.marks.Record(ctx, sid); err != nil || read.Found {
			t.Fatalf("the read before the kept put is sent answered %+v, %v; want no record", read, err)
		}
		testwait.Receive(t, "the read after the put was kept", held.Read())
		testwait.Until(t, "the kept put to land", func() (bool, bool) {
			_, ok := r.record(t, sid)
			return ok, ok
		})
		again, err := r.marks.PutRecordAgain(ctx, r.owner, w, 0)
		requireRefused(t, "the create's resend", again, err, true)
		requireRecord(t, sid, w.Record)
	})

	t.Run("a raise whose answers are dropped behind another writer's record", func(t *testing.T) {
		const sid = "ses_again_dropped_raise"
		w, _ := raiseOf(t, sid)
		other := encodedMark(t, markAt(sid, 7, term))
		r.put(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid), other)
		r.hooks.DropRecordAnswers(sid, 2)
		result, err := r.marks.Write(ctx, r.owner, w)
		requireUnknown(t, "the raise's first put", result, err)
		again, err := r.marks.PutRecordAgain(ctx, r.owner, w, w.RecordLast)
		requireUnknown(t, "the raise's first resend", again, err)
		again, err = r.marks.PutRecordAgain(ctx, r.owner, w, w.RecordLast)
		requireRefused(t, "the raise's second resend", again, err, false)
		requireRecord(t, sid, other)
	})

	t.Run("a create whose answers are dropped behind another writer's record", func(t *testing.T) {
		const sid = "ses_again_dropped_create"
		w := r.create(t, sid, 1)
		other := encodedMark(t, markAt(sid, 7, term))
		r.put(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid), other)
		r.hooks.DropRecordAnswers(sid, 2)
		result, err := r.marks.Write(ctx, r.owner, w)
		requireUnknown(t, "the create's first put", result, err)
		again, err := r.marks.PutRecordAgain(ctx, r.owner, w, 0)
		requireUnknown(t, "the create's first resend", again, err)
		again, err = r.marks.PutRecordAgain(ctx, r.owner, w, 0)
		requireRefused(t, "the create's second resend", again, err, true)
		requireRecord(t, sid, other)
	})
}

// A key of envoy_session_marks goes only by STREAM.MSG.DELETE of its one message by sequence,
// after a leader read of the stream's identity and of the key at that sequence. DeleteHeld removes
// held.<sid>'s one message and leaves no marker, as the guard's read shows, so a later CreateHeld at
// expectation 0 lands (CR24). A record's delete after envoy_session_marks was made again under
// another identity deletes nothing, though the key's message stands at that sequence again.
func TestADeleteChecksTheStreamIdentity(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	const sid = "ses_mark_delete"
	held, err := r.marks.CreateHeld(ctx, sid)
	if err != nil {
		t.Fatalf("create held.%s: %v", sid, err)
	}
	if err := r.marks.DeleteHeld(ctx, sid, held); err != nil {
		t.Fatalf("delete held.%s at %d: %v", sid, held, err)
	}
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: r.w.ops.Conn(marksStream)}, marksStream, marksSubject(native.HeldKeyPrefix+sid), "test")
	if err != nil || read.Listed {
		t.Fatalf("after DeleteHeld the guard's read of held.%s answered %+v, %v; want nothing listed, no marker", sid, read, err)
	}
	again, err := r.marks.CreateHeld(ctx, sid)
	if err != nil || again <= held {
		t.Fatalf("the later CreateHeld of %s answered %d, %v; want it stored past %d", sid, again, err, held)
	}

	stored(t, "the create of "+sid, r.write(t, ctx, r.create(t, sid, 1)))
	r.w.recreateAs(t, marksStream, "marks-made-again")
	value := encodedMark(t, markAt(sid, 1, r.w.termOf(t, r.owner)))
	var seq uint64
	for seq < 1 {
		seq = r.put(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid), value)
	}
	rec := markAt(sid, 1, r.w.termOf(t, r.owner))
	err = r.marks.Delete(ctx, r.owner, store.MarkDelete{Session: sid, Seq: seq, Tombstone: tombstoneOf(t, rec), CopyLast: r.copyRevision(t, sid)})
	if !errors.Is(err, store.ErrMarksIdentityChanged) {
		t.Fatalf("the delete after envoy_session_marks was made again answered %v, want it refused for the stream's new identity", err)
	}
	if msg, ok := r.record(t, sid); !ok || msg.Sequence != seq {
		t.Fatalf("mark.%s holds %q at %d (a value %t) after the refused delete, want its message at %d", sid, msg.Data, msg.Sequence, ok, seq)
	}
}

// held.<sid> is the empty marker: CreateHeld stores a put of zero bytes, which DecodeHeld takes and
// the guard's read finds as a value, not a delete or purge marker.
func TestCreateHeldStoresTheEmptyMarker(t *testing.T) {
	t.Parallel()
	r := startMarks(t)
	ctx := testnats.Context(t)
	const sid = "ses_mark_held_empty"
	seq, err := r.marks.CreateHeld(ctx, sid)
	if err != nil {
		t.Fatalf("create held.%s: %v", sid, err)
	}
	msg, err := r.w.ops.Leader(marksStream).LastBySubject(ctx, marksStream, marksSubject(native.HeldKeyPrefix+sid))
	if err != nil || msg.Sequence != seq {
		t.Fatalf("held.%s at the leader reads %+v, %v; want the create at %d", sid, msg, err, seq)
	}
	if _, err := native.DecodeHeld(msg.Data); err != nil {
		t.Errorf("held.%s holds %q, which DecodeHeld refuses: %v", sid, msg.Data, err)
	}
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: r.w.ops.Conn(marksStream)}, marksStream, marksSubject(native.HeldKeyPrefix+sid), "test")
	if err != nil || !read.Listed || read.Marker || read.Seq != seq {
		t.Errorf("the guard's read of held.%s answered %+v, %v; want a value at %d", sid, read, err, seq)
	}
}

// Any message on held.<sid> is the marker, a key-value delete marker among them, whose body is the
// empty marker's zero bytes: a create at expectation 0 is refused while it stands, the leader read
// finds it, and its delete by sequence clears the subject, so the next create lands at expectation 0.
func TestAHeldDeleteMarkerStandsUntilDeletedBySequence(t *testing.T) {
	t.Parallel()
	r := startMarks(t)
	ctx := testnats.Context(t)
	const sid = "ses_held_marker"
	subject := marksSubject(native.HeldKeyPrefix + sid)
	ack, err := r.w.ops.JetStream(marksStream).PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: natsgo.Header{"KV-Operation": []string{"DEL"}}})
	if err != nil {
		t.Fatalf("store a delete marker on held.%s: %v", sid, err)
	}
	if seq, err := r.marks.CreateHeld(ctx, sid); !errors.Is(err, bus.ErrSubjectExists) {
		t.Fatalf("a create of held.%s over its delete marker answered %d, %v; want it refused, the marker standing", sid, seq, err)
	}
	held, err := r.marks.ReadHeld(ctx, sid)
	if err != nil || !held.Found || held.Revision != ack.Sequence {
		t.Fatalf("the leader read of held.%s answered %+v, %v; want the delete marker at %d", sid, held, err, ack.Sequence)
	}
	if err := r.marks.DeleteHeld(ctx, sid, held.Revision); err != nil {
		t.Fatalf("delete held.%s's marker at %d: %v", sid, held.Revision, err)
	}
	created, err := r.marks.CreateHeld(ctx, sid)
	if err != nil || created <= ack.Sequence {
		t.Fatalf("the create of held.%s after its marker's delete answered %d, %v; want it stored past %d", sid, created, err, ack.Sequence)
	}
	msg, err := r.w.ops.Leader(marksStream).LastBySubject(ctx, marksStream, subject)
	header := natsgo.Header(msg.Header)
	if err != nil || msg.Sequence != created || len(msg.Data) != 0 || header.Get("KV-Operation") != "" || header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" {
		t.Errorf("held.%s holds %+v, %v; want the empty marker at %d, put at expectation 0", sid, msg, err, created)
	}
}

// Every write and read of the mark stores goes on the replica's pinned connection: the owner's
// shared connection, through which its own keys of envoy_fanout go, refuses every subject of
// envoy_session_marks and envoy_session_ends, its writes dropped and its API requests refused, and
// each of the adapter's writes and reads still answers, while the shared connection sends none of
// those subjects.
func TestEveryMarksWriteUsesThePinnedConnection(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	shared := r.ownerProxy
	shared.TakeSubjects(t)
	for _, prefix := range []string{"$KV." + native.MarksBucket + ".", "$KV." + native.EndsBucket + "."} {
		shared.DropPublishes(prefix)
	}
	for _, stream := range []string{marksStream, endsStream} {
		for _, api := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.MSG.DELETE.", "DIRECT.GET."} {
			shared.RefuseRequests("$JS.API."+api+stream, "")
		}
	}
	const sid = "ses_mark_pinned"
	first := stored(t, "the create", r.write(t, ctx, r.create(t, sid, 1)))
	raise := markAt(sid, 2, r.w.termOf(t, r.owner))
	w := store.MarkWrite{Session: sid, Copy: copyOf(t, raise), CopyLast: r.copyRevision(t, sid), Record: encodedMark(t, raise), RecordLast: first}
	second := stored(t, "the raise", r.write(t, ctx, w))
	if again, err := r.marks.PutRecordAgain(ctx, r.owner, w, first); err != nil {
		t.Fatalf("the raise's resend: %v", err)
	} else if refused, ok := again.(store.Refused); !ok || !refused.WrongLastSequence() {
		t.Fatalf("the raise's resend answered %#v, want refused for its last sequence", again)
	}
	if read, err := r.marks.Record(ctx, sid); err != nil || read.Revision != second {
		t.Fatalf("the record's read answered %+v, %v; want it at %d", read, err, second)
	}
	fence, err := r.marks.PutFence(ctx)
	if err != nil {
		t.Fatalf("the fence: %v", err)
	}
	if records, err := r.marks.ReadRecordsUpTo(ctx, []string{sid, "ses_mark_none"}, fence); err != nil || records[sid].Revision != second || records["ses_mark_none"].Found {
		t.Fatalf("the records read up to the fence answered %+v, %v; want %s at %d and none of ses_mark_none", records, err, sid, second)
	}
	held, err := r.marks.CreateHeld(ctx, sid)
	if err != nil {
		t.Fatalf("create held.%s: %v", sid, err)
	}
	if err := r.marks.DeleteHeld(ctx, sid, held); err != nil {
		t.Fatalf("delete held.%s: %v", sid, err)
	}
	gen, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 1})
	if err != nil {
		t.Fatalf("encode reconcile-gen: %v", err)
	}
	if _, err := r.marks.PutMarksKey(ctx, native.ReconcileGenKey, gen, 0); err != nil {
		t.Fatalf("put %s: %v", native.ReconcileGenKey, err)
	}
	if listing, err := r.marks.ListMarks(ctx, native.MarksBucket, native.MarkRecordKeyPrefix); err != nil || len(listing.Subjects) != 1 {
		t.Fatalf("the listing of mark.* answered %+v, %v; want one record", listing, err)
	}
	if read, err := r.marks.EndKey(ctx, nativeaccounts.RigOwner, sid); err != nil || read != (store.NoEndKey{}) {
		t.Fatalf("the end key's read answered %#v, %v; want no end key", read, err)
	}
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
	if err != nil {
		t.Fatalf("the end key: %v", err)
	}
	end := r.put(t, endsStream, endsSubject(key), []byte("{}"))
	if err := r.marks.DeleteEndKey(ctx, key, end); err != nil {
		t.Fatalf("delete %s at %d: %v", key, end, err)
	}
	rec := markAt(sid, 2, r.w.termOf(t, r.owner))
	if err := r.marks.Delete(ctx, r.owner, store.MarkDelete{Session: sid, Seq: second, Tombstone: tombstoneOf(t, rec), CopyLast: r.copyRevision(t, sid)}); err != nil {
		t.Fatalf("delete mark.%s at %d: %v", sid, second, err)
	}
	for _, subject := range shared.TakeSubjects(t) {
		for _, refused := range []string{native.MarksBucket, native.EndsBucket} {
			if bytes.Contains([]byte(subject), []byte(refused)) {
				t.Errorf("the owner's shared connection sent %s", subject)
			}
		}
	}
}

// splitPages has proxy split each STREAM.INFO answer of stream that lists more than two subjects
// at offset 0 into pages, keeping the first two subjects with the total untouched, as a server
// splits 100,000, and answers how many answers it split so far.
func splitPages(t *testing.T, proxy *testnats.Proxy, stream string) *atomic.Int64 {
	t.Helper()
	var split atomic.Int64
	proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", func(answer testnats.Answer) testnats.Answer {
		var page map[string]json.RawMessage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return answer
		}
		var state map[string]json.RawMessage
		var offset int
		if json.Unmarshal(page["state"], &state) != nil || json.Unmarshal(page["offset"], &offset) != nil || offset != 0 {
			return answer
		}
		var subjects map[string]json.RawMessage
		if json.Unmarshal(state["subjects"], &subjects) != nil || len(subjects) <= 2 {
			return answer
		}
		kept := map[string]json.RawMessage{}
		for _, subject := range slices.Sorted(maps.Keys(subjects))[:2] {
			kept[subject] = subjects[subject]
		}
		var err error
		if state["subjects"], err = json.Marshal(kept); err != nil {
			return answer
		}
		if page["state"], err = json.Marshal(state); err != nil {
			return answer
		}
		data, err := json.Marshal(page)
		if err != nil {
			return answer
		}
		split.Add(1)
		answer.Data = data
		return answer
	})
	return &split
}

// sessionsOf are n sessions of partition of readerPartitions, by native.FanoutPartition.
func sessionsOf(t *testing.T, partition uint32, n int) []string {
	t.Helper()
	var sids []string
	for i := 0; len(sids) < n; i++ {
		sid := "ses_listing_" + strconv.Itoa(i)
		if native.FanoutPartition(sid, readerPartitions) == partition {
			sids = append(sids, sid)
		}
	}
	return sids
}

// Every listing the mark stores' code makes pages, each against a proxy that splits its answer
// into two pages, and sees every key: the reconcile's mark.* and held.* of envoy_session_marks and
// end.* of envoy_session_ends through ListMarks; the partition's own markcopy.* and markheld.* of
// envoy_fanout through ListOwn, which keeps only the partition's own sessions' keys beside other
// partitions' (CR34); partition 0's markcopy.* across every partition through AnyFanoutKey; and the
// partition's own answered.* of envoy_fanout, an owner's and an operator's, through ListOwnAnswered.
func TestEveryMarkListingPages(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	own, other := sessionsOf(t, 0, 3), sessionsOf(t, 1, 2)
	var want []string
	var minSeq uint64
	for _, sid := range own {
		want = append(want, sid)
		r.put(t, marksStream, marksSubject(native.MarkRecordKeyPrefix+sid), []byte("{}"))
		r.put(t, marksStream, marksSubject(native.HeldKeyPrefix+sid), []byte("{}"))
		key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
		if err != nil {
			t.Fatalf("the end key: %v", err)
		}
		r.put(t, endsStream, endsSubject(key), []byte("{}"))
	}
	for _, sid := range slices.Concat(own, other) {
		r.put(t, stateStream, stateSubject(native.MarkCopyKeyPrefix+sid), []byte("{}"))
		minSeq = r.put(t, stateStream, stateSubject(native.MarkHeldKeyPrefix+sid), []byte("{}"))
	}
	splits := map[string]*atomic.Int64{}
	for _, stream := range []string{marksStream, endsStream, stateStream} {
		splits[stream] = splitPages(t, r.proxy, stream)
	}
	subjectsOf := func(listing bus.SubjectListing, subject func(sid string) string) bool {
		got := slices.Sorted(maps.Keys(listing.Subjects))
		var expect []string
		for _, sid := range want {
			expect = append(expect, subject(sid))
		}
		slices.Sort(expect)
		return slices.Equal(got, expect)
	}
	endSubject := func(sid string) string {
		key, _ := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
		return endsSubject(key)
	}
	for _, row := range []struct {
		name, stream string
		list         func() (bus.SubjectListing, error)
		subject      func(sid string) string
	}{
		{"mark.* through ListMarks", marksStream, func() (bus.SubjectListing, error) {
			return r.marks.ListMarks(ctx, native.MarksBucket, native.MarkRecordKeyPrefix)
		}, func(sid string) string { return marksSubject(native.MarkRecordKeyPrefix + sid) }},
		{"held.* through ListMarks", marksStream, func() (bus.SubjectListing, error) {
			return r.marks.ListMarks(ctx, native.MarksBucket, native.HeldKeyPrefix)
		}, func(sid string) string { return marksSubject(native.HeldKeyPrefix + sid) }},
		{"end.* through ListMarks", endsStream, func() (bus.SubjectListing, error) {
			return r.marks.ListMarks(ctx, native.EndsBucket, native.EndKeyPrefix)
		}, endSubject},
		{"the partition's own markcopy.* through ListOwn", stateStream, func() (bus.SubjectListing, error) {
			return r.marks.ListOwn(ctx, native.MarkCopyKeyPrefix, minSeq)
		}, func(sid string) string { return stateSubject(native.MarkCopyKeyPrefix + sid) }},
		{"the partition's own markheld.* through ListOwn", stateStream, func() (bus.SubjectListing, error) {
			return r.marks.ListOwn(ctx, native.MarkHeldKeyPrefix, minSeq)
		}, func(sid string) string { return stateSubject(native.MarkHeldKeyPrefix + sid) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := splits[row.stream].Load()
			listing, err := row.list()
			if err != nil {
				t.Fatalf("the listing: %v", err)
			}
			if splits[row.stream].Load() == before {
				t.Fatalf("the listing read no page the proxy split")
			}
			if !subjectsOf(listing, row.subject) {
				t.Fatalf("the listing holds %v, want the subjects of %v alone", slices.Sorted(maps.Keys(listing.Subjects)), want)
			}
		})
	}
	t.Run("markcopy.* across every partition through AnyFanoutKey", func(t *testing.T) {
		before := splits[stateStream].Load()
		if any, err := r.marks.AnyFanoutKey(ctx, native.MarkCopyKeyPrefix); err != nil || !any {
			t.Fatalf("AnyFanoutKey of markcopy. answered %t, %v; want a key found", any, err)
		}
		if splits[stateStream].Load() == before {
			t.Fatalf("the read of markcopy. read no page the proxy split")
		}
		if any, err := r.marks.AnyFanoutKey(ctx, native.AnsweredKeyPrefix); err != nil || any {
			t.Fatalf("AnyFanoutKey of answered. answered %t, %v; want no key", any, err)
		}
	})
	t.Run("the partition's own answered.* through ListOwnAnswered", func(t *testing.T) {
		var answeredSeq uint64
		var expect []string
		for _, sid := range slices.Concat(own, other) {
			for _, key := range []string{native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + sid, native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + sid + native.EndOperatorSuffix} {
				answeredSeq = r.put(t, stateStream, stateSubject(key), []byte("{}"))
				if slices.Contains(own, sid) {
					expect = append(expect, stateSubject(key))
				}
			}
		}
		slices.Sort(expect)
		before := splits[stateStream].Load()
		listing, err := r.marks.ListOwnAnswered(ctx, answeredSeq)
		if err != nil {
			t.Fatalf("the listing: %v", err)
		}
		if splits[stateStream].Load() == before {
			t.Fatalf("the listing read no page the proxy split")
		}
		if got := slices.Sorted(maps.Keys(listing.Subjects)); !slices.Equal(got, expect) {
			t.Fatalf("the listing holds %v, want the partition's own answered keys %v alone", got, expect)
		}
	})
	t.Run("the turn-on read's planted-key listings through turnon.BusStores", func(t *testing.T) {
		stores := turnon.BusStores(r.pinned.Client())
		for _, sid := range slices.Concat(own, other) {
			for _, suffix := range []string{"", native.EndOperatorSuffix} {
				r.put(t, stateStream, stateSubject(native.AnsweredKeyPrefix+nativeaccounts.RigOwner+"."+sid+suffix), []byte("{}"))
			}
		}
		every := func(prefix string, suffixes ...string) []string {
			var subjects []string
			for _, sid := range slices.Concat(own, other) {
				for _, suffix := range suffixes {
					subjects = append(subjects, stateSubject(prefix+sid+suffix))
				}
			}
			slices.Sort(subjects)
			return subjects
		}
		var marks []string
		for _, sid := range own {
			marks = append(marks, marksSubject(native.MarkRecordKeyPrefix+sid))
		}
		slices.Sort(marks)
		for _, row := range []struct {
			name, stream, filter string
			list                 func(ctx context.Context, stream, filter string) ([]string, error)
			want                 []string
		}{
			{"mark.* through ListRecords", marksStream, marksSubject(native.MarkRecordKeyPrefix + ">"), stores.ListRecords, marks},
			{"markcopy.* through ListKeys", stateStream, stateSubject(native.MarkCopyKeyPrefix + ">"), stores.ListKeys, every(native.MarkCopyKeyPrefix, "")},
			{"markheld.* through ListKeys", stateStream, stateSubject(native.MarkHeldKeyPrefix + ">"), stores.ListKeys, every(native.MarkHeldKeyPrefix, "")},
			{"answered.* through ListKeys", stateStream, stateSubject(native.AnsweredKeyPrefix + ">"), stores.ListKeys, every(native.AnsweredKeyPrefix+nativeaccounts.RigOwner+".", "", native.EndOperatorSuffix)},
		} {
			before := splits[row.stream].Load()
			got, err := row.list(ctx, row.stream, row.filter)
			if err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			if splits[row.stream].Load() == before {
				t.Errorf("%s read no page the proxy split", row.name)
			}
			slices.Sort(got)
			if !slices.Equal(got, row.want) {
				t.Errorf("%s holds %v, want %v", row.name, got, row.want)
			}
		}
	})
}

// An owner's end key ends a mark only where it holds a value whose stored header block passes the
// end reader's rule (listenerwire.CheckOwnerEndKey): the owner stand-in's put, with its Nats-Msg-Id,
// reads as an EndKey with its value; a direct get's answer stored at end.<owner>.<sid>, and a block
// whose Nats-Msg-Id is not 32 lower-case hexadecimal characters, each read as NoEndKey, as does a key
// that holds nothing; and a read of the stored block that fails reads as EndKeyUnknown.
func TestEndKeyReadsOnlyAHeaderCheckedKey(t *testing.T) {
	r := startMarks(t)
	ctx := testnats.Context(t)
	owner := fanouttest.NewOwner(t, r.w.rig, 1, fanouttest.OwnerOptions{})
	value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: native.MarkEndCaseA, N: 3, Actor: fanouttest.OwnerActor, BindingGeneration: 1})
	if err != nil {
		t.Fatalf("encode an end: %v", err)
	}
	keyOf := func(t *testing.T, sid string) string {
		t.Helper()
		key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
		if err != nil {
			t.Fatalf("the end key of %s: %v", sid, err)
		}
		return key
	}
	raw := func(t *testing.T, sid, block string) {
		t.Helper()
		testnats.PublishHeaderBlock(t, r.w.rig.Servers[0].URL(), r.w.rig.OperatorSeed(endsStream), endsSubject(keyOf(t, sid)), []byte(block), value)
	}
	read := func(t *testing.T, sid string) store.EndKeyRead {
		t.Helper()
		got, err := r.marks.EndKey(ctx, nativeaccounts.RigOwner, sid)
		if err != nil {
			t.Fatalf("the read of %s's end key: %v", sid, err)
		}
		return got
	}

	put, err := owner.End(ctx, "ses_end_owner", native.MarkEndCaseA, 1, 3)
	if err != nil {
		t.Fatalf("the owner's end of ses_end_owner: %v", err)
	}
	if got := read(t, "ses_end_owner"); got != (store.EndKey{Seq: put.Seq, End: native.MarkEnd{Kind: native.MarkEndCaseA, N: 3, Actor: fanouttest.OwnerActor, BindingGeneration: 1}}) {
		t.Fatalf("the owner's put reads as %#v, want its end at %d", got, put.Seq)
	}
	raw(t, "ses_end_direct", "NATS/1.0\r\nNats-Stream: "+endsStream+"\r\nNats-Subject: "+endsSubject(keyOf(t, "ses_end_direct"))+"\r\nNats-Sequence: 3\r\nNats-Time-Stamp: 2026-12-24T10:00:00Z\r\nNats-Msg-Id: 0123456789abcdef0123456789abcdef\r\n\r\n")
	if got := read(t, "ses_end_direct"); got != (store.NoEndKey{}) {
		t.Fatalf("a direct get's answer stored at the end key reads as %#v, want no end key", got)
	}
	raw(t, "ses_end_badid", "NATS/1.0\r\nNats-Msg-Id: envoy-forged-end\r\n\r\n")
	if got := read(t, "ses_end_badid"); got != (store.NoEndKey{}) {
		t.Fatalf("a block whose Nats-Msg-Id is not 32 hexadecimal characters reads as %#v, want no end key", got)
	}
	if got := read(t, "ses_end_none"); got != (store.NoEndKey{}) {
		t.Fatalf("an end key that holds nothing reads as %#v, want no end key", got)
	}
	unread, err := owner.End(ctx, "ses_end_unread", native.MarkEndCaseA, 1, 3)
	if err != nil {
		t.Fatalf("the owner's end of ses_end_unread: %v", err)
	}
	failed := r.proxy.NoMessageAnswers(t, fanouttest.MessageGet(endsStream), fanouttest.SeqRead(unread.Seq), 1)
	if got, ok := read(t, "ses_end_unread").(store.EndKeyUnknown); !ok || got.Err == nil {
		t.Fatalf("an end key whose block read failed reads as %#v, want EndKeyUnknown", got)
	}
	fanouttest.RequireReplaced(t, "the read of the end key's stored block", failed)
}
