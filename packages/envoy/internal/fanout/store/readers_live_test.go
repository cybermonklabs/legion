//go:build natslive

// The owner's tail readers of envoy_presence and envoy_session_positions, against the buckets the
// rig makes, written as a session's libraries write them, by the operator here.

package store_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sessionOf is a session of partition of partitions, its id beginning with prefix.
func sessionOf(t *testing.T, prefix string, partition, partitions uint32) string {
	t.Helper()
	for i := range 10_000 {
		if sid := fmt.Sprintf("%s_%d", prefix, i); native.FanoutPartition(sid, partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session %s_<n> of partition %d of %d", prefix, partition, partitions)
	return ""
}

// bucket is the operator's handle on one of the rig's buckets.
func (w *world) bucket(t *testing.T, name string) jetstream.KeyValue {
	t.Helper()
	kv, err := w.ops.JetStream("KV_"+name).KeyValue(testnats.Context(t), name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	return kv
}

// putPresence stores a presence of sid's client instance in envoy_presence, as its library does,
// and returns its revision.
func (w *world) putPresence(t *testing.T, sid, instance string) uint64 {
	t.Helper()
	p := native.Presence{SessionID: sid, ClientInstanceID: instance, Plugin: "envoy-test", PluginVersion: "1.0.0", Host: "host-a", Dir: "/work", Title: "a test session"}
	key, err := p.Key()
	if err != nil {
		t.Fatalf("the presence key of %s: %v", sid, err)
	}
	raw, err := native.EncodePresence(p)
	if err != nil {
		t.Fatalf("encode a presence of %s: %v", sid, err)
	}
	revision, err := w.bucket(t, native.PresenceBucket).Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatalf("store a presence of %s: %v", sid, err)
	}
	return revision
}

// The owner reads envoy_presence to its tail before it checks absence. A context whose absence
// clock its former owner left a minute short of 72 hours has a presence stored before the owner's
// activation, and the owner's reads of the presence bucket are held back. The owner's first two
// checks of absence, two minutes apart, wait for the tail; once the reads go on, the presence is
// applied before the clock counts, so neither check owes the context's retirement. A presence of
// another partition's session is not applied.
func TestTheOwnerReadsThePresenceTailBeforeCheckingAbsence(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sidA := sessionOf(t, "ses_presence", 0, partitions)
	sidB := sessionOf(t, "ses_presence", 1, partitions)
	w.putPresence(t, sidA, "instance-a")
	w.putPresence(t, sidB, "instance-b")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	// Every pull of the owner's connection is held back: the presence reader's own among them.
	pulls := proxy.Withhold("", `"batch"`)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions)
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)

	key := protocol.ContextKey{Session: sidA, Context: ctxN(1)}
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits, Visibility: privateProjects{}}, protocol.State{
		Contexts: map[protocol.ContextKey]protocol.ContextState{key: {
			Status: listenerwire.FanoutContextStatusRegistered, Change: newChangeID(), Cut: 1, Revision: 1, Epoch: 1, Parts: 1,
			Scope: testScope, Absence: protocol.AbsenceLimit - time.Minute,
		}},
	})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	type checked struct {
		writes []protocol.Write
		err    error
	}
	checks := make(chan checked, 2)
	now := time.Now()
	go func() {
		for _, at := range []time.Time{now, now.Add(2 * time.Minute)} {
			writes, err := reader.CheckAbsence(testnats.Context(t), core, at)
			checks <- checked{writes, err}
			if err != nil {
				return
			}
		}
	}()
	testwait.Receive(t, "the presence reader's pull, held back", pulls.Held())
	pulls.Release()
	for i := range 2 {
		got := testwait.Receive(t, fmt.Sprintf("absence check %d", i+1), checks)
		if got.err != nil {
			t.Fatalf("absence check %d: %v", i+1, got.err)
		}
		for _, write := range got.writes {
			t.Errorf("absence check %d owes a %s of %s/%s naming revision %d: the clock counted before the presence tail was read", i+1, write.Kind, write.Session, write.Context, write.Revision)
		}
	}
	state := core.State()
	if _, ok := state.Presence[sidA]; !ok {
		t.Errorf("the core holds no presence of %s, whose presence the bucket held", sidA)
	}
	if at, ok := state.Presence[sidB]; ok {
		t.Errorf("the core holds a presence of %s at %s, a session of another partition", sidB, at)
	}
}

// positionWriter stores a native context's positions in envoy_session_positions as a session's
// library does, each write from the one before it, under the key n.<pkey> of its session and
// context.
type positionWriter struct {
	w        *world
	kv       jetstream.KeyValue
	key      string
	position native.NativePosition
}

// positionWriter is a writer of sid's context ctx's positions, registered at sequence 1 of
// ENVOY_NOTIFICATIONS as the rig identifies it now.
func (w *world) positionWriter(t *testing.T, sid, ctx string) *positionWriter {
	t.Helper()
	key, err := native.NativePositionKey(sid, ctx)
	if err != nil {
		t.Fatalf("the position key of %s/%s: %v", sid, ctx, err)
	}
	registrationStream := sha256.Sum256([]byte(w.streamID(t, bus.Stream)))
	return &positionWriter{w: w, kv: w.bucket(t, native.PositionsBucket), key: key, position: native.NativePosition{
		MailboxStreamID:    w.streamID(t, native.MailboxStream),
		MailboxSubject:     mailboxOf(t, sid, ctx),
		RegistrationSeq:    1,
		RegistrationStream: hex.EncodeToString(registrationStream[:]),
		Outcome:            native.OutcomeRegistered,
	}}
}

// write stores the position change makes of the last one.
func (p *positionWriter) write(t *testing.T, change func(*native.NativePosition)) {
	t.Helper()
	change(&p.position)
	raw, err := native.EncodeNativePosition(p.position)
	if err != nil {
		t.Fatalf("encode the position %+v: %v", p.position, err)
	}
	if _, err := p.kv.Put(testnats.Context(t), p.key, raw); err != nil {
		t.Fatalf("store the position of %s: %v", p.key, err)
	}
}

// The receipt series counts a receipt for each write whose outcome is handled and that raises
// read_seq, mailbox_seq or both, a handled copy from another mailbox, which raises only read_seq and
// source_seq, included; none for a handled write that raises neither, nor for a repeat-only write,
// whose rise of repeats counts as delivered again; a refused receipt for a refused write; and
// nothing of either for an accounted write, which handles nothing, whether it advances read_seq past
// copies the merged view excludes or moves only the watermark, nor for a registered write, which
// sets read_seq to 0, nor for a write of another partition's session, whose mailbox subject names
// it, nor for a position stored under another context's key. A position the bucket held before the
// reader started counts nothing. Each row's write is followed by a repeat-only write of
// a fence context of the partition, one more delivery again, so the row reads the counts once the
// reader has read past its write.
func TestTheReceiptSeriesCountsEachHandledWriteThatRaisesAPosition(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sidA := sessionOf(t, "ses_receipts", 0, partitions)
	sidB := sessionOf(t, "ses_receipts", 1, partitions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	notifications := w.streamID(t, bus.Stream)
	context := w.positionWriter(t, sidA, ctxN(1))
	context.write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 5, 5, notifications, 5
	})
	reader, err := owner.ReadPositions(testnats.Context(t), partitions)
	if err != nil {
		t.Fatalf("the owner's position reader: %v", err)
	}
	t.Cleanup(reader.Stop)

	fence := w.positionWriter(t, sidA, ctxN(9))
	// misfiled stores context 4's position under context 3's key.
	misfiled := w.positionWriter(t, sidA, ctxN(3))
	misfiled.position.MailboxSubject = mailboxOf(t, sidA, ctxN(4))
	var receipts, refused, again uint64
	for _, row := range []struct {
		name             string
		writer           *positionWriter
		change           func(*native.NativePosition)
		receipt, refusal bool
		deliveredAgain   uint64
	}{
		{
			name: "a handled write that raises read_seq and mailbox_seq counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceSeq = native.OutcomeHandled, 6, 6, 6
			},
		},
		{
			name: "a handled write that raises mailbox_seq alone counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.MailboxSeq, p.SourceSeq = native.OutcomeHandled, 7, 7 },
		},
		{
			name: "a handled copy from another mailbox, raising only read_seq and source_seq, counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.SourceSeq = native.OutcomeHandled, 8, 8 },
		},
		{
			name: "a handled write that raises neither counts none", writer: context,
			change: func(p *native.NativePosition) { p.Outcome = native.OutcomeHandled },
		},
		{
			name: "a repeat-only write counts no receipt, and the rise of repeats counts as delivered again", writer: context, deliveredAgain: 2,
			change: func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+2 },
		},
		{
			name: "a refused write counts a refused receipt and no receipt", writer: context, refusal: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.MailboxSeq = native.OutcomeRefused, 9, 9 },
		},
		{
			name: "an accounted write that advances read_seq past copies the merged view excludes counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeAccounted, 12 },
		},
		{
			name: "an accounted write that moves only accounted_seq and accounted_at counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) {
				p.Outcome, p.AccountedSeq, p.AccountedAt = native.OutcomeAccounted, 10, time.Date(2026, 12, 11, 21, 58, 3, 500000000, time.UTC)
			},
		},
		{
			name: "a registered write, read_seq 0 with mailbox_seq and the source kept, counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) {
				p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeRegistered, 20, 0
			},
		},
		{
			name: "a handled write after the registered one, raising read_seq from 0, counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 1 },
		},
		{
			name: "a write of another partition's session counts nothing", writer: w.positionWriter(t, sidB, ctxN(1)),
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq, p.Repeats = native.OutcomeHandled, 3, 3, notifications, 3, 4
			},
		},
		{
			name: "a position stored under another context's key counts nothing", writer: misfiled,
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq, p.Repeats = native.OutcomeHandled, 3, 3, notifications, 3, 4
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.writer.write(t, row.change)
			if row.receipt {
				receipts++
			}
			if row.refusal {
				refused++
			}
			again += row.deliveredAgain
			fence.write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+1 })
			again++
			testwait.Until(t, "the reader's read of the fence context's write after the row's", func() (uint64, bool) {
				got := reader.DeliveredAgain()
				return got, got >= again
			})
			if got := reader.Receipts(); got != receipts {
				t.Errorf("receipts = %d, want %d", got, receipts)
			}
			if got := reader.RefusedReceipts(); got != refused {
				t.Errorf("refused receipts = %d, want %d", got, refused)
			}
			if got := reader.DeliveredAgain(); got != again {
				t.Errorf("delivered again = %d, want %d", got, again)
			}
			receipts, refused, again = reader.Receipts(), reader.RefusedReceipts(), reader.DeliveredAgain()
		})
	}
}

// The session whose partition's owner reads a value of a tail reader's bucket: a presence's is the
// session its key names, and a native position's the session its mailbox subject names, since its
// key, n.<pkey>, is a digest that names none. A legacy position, a predecessor's progress, a value
// that is no native position, a position stored under another context's key and a position's
// removal name no session.
func TestTailSessionIsTheSessionWhosePartitionReadsAValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sid = "ses_tail"
		keyOf := func(ctx string) string {
			key, err := native.NativePositionKey(sid, ctx)
			if err != nil {
				t.Fatalf("the position key of %s/%s: %v", sid, ctx, err)
			}
			return key
		}
		position, err := native.EncodeNativePosition(native.NativePosition{
			MailboxStreamID: "mailboxes-1", MailboxSubject: mailboxOf(t, sid, ctxN(1)),
			RegistrationSeq: 1, RegistrationStream: strings.Repeat("a", 64), Outcome: native.OutcomeRegistered,
		})
		if err != nil {
			t.Fatalf("encode a native position: %v", err)
		}
		legacyKey, err := native.LegacyPositionKey(sid)
		if err != nil {
			t.Fatalf("the legacy position key of %s: %v", sid, err)
		}
		legacy, err := native.EncodeLegacyPosition(native.LegacyPosition{SourceStreamID: "notifications-1", SourceSeq: 3})
		if err != nil {
			t.Fatalf("encode a legacy position: %v", err)
		}
		progressKey, err := native.PredecessorProgressKey(sid, ctxN(1), "ses_predecessor")
		if err != nil {
			t.Fatalf("the predecessor-progress key of %s: %v", sid, err)
		}
		for _, row := range []struct {
			name   string
			bucket string
			value  store.TailValue
			want   string
		}{
			{"a presence", native.PresenceBucket, store.TailValue{Key: sid + "._"}, sid},
			{"a native position", native.PositionsBucket, store.TailValue{Key: keyOf(ctxN(1)), Data: position}, sid},
			{"a legacy position", native.PositionsBucket, store.TailValue{Key: legacyKey, Data: legacy}, ""},
			{"a predecessor's progress", native.PositionsBucket, store.TailValue{Key: progressKey, Data: position}, ""},
			{"a value that is no native position", native.PositionsBucket, store.TailValue{Key: keyOf(ctxN(1)), Data: legacy}, ""},
			{"a position stored under another context's key", native.PositionsBucket, store.TailValue{Key: keyOf(ctxN(2)), Data: position}, ""},
			{"a position's removal", native.PositionsBucket, store.TailValue{Key: keyOf(ctxN(1)), Removes: true}, ""},
		} {
			if got, ok := store.TailSession(row.bucket, row.value); got != row.want || ok != (row.want != "") {
				t.Errorf("TailSession of %s = %q, %t; want %q", row.name, got, ok, row.want)
			}
		}
	})
}
