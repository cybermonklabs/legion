//go:build natslive

// The owner's readers of envoy_presence and envoy_session_positions, each through its partition's
// reader durable, against the buckets the rig makes, written as a session's libraries write them, by
// the operator here.

package store_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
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

// presenceRecord is the key and value of a presence of sid's client instance in envoy_presence, as
// its library writes them.
func presenceRecord(t *testing.T, sid, instance string) (string, []byte) {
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
	return key, raw
}

// putPresence stores a presence of sid's client instance in envoy_presence, as its library does,
// and returns its revision.
func (w *world) putPresence(t *testing.T, sid, instance string) uint64 {
	t.Helper()
	key, raw := presenceRecord(t, sid, instance)
	revision, err := w.bucket(t, native.PresenceBucket).Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatalf("store a presence of %s: %v", sid, err)
	}
	return revision
}

// checked is one absence check's answer.
type checked struct {
	writes []protocol.Write
	err    error
}

// nearLimit is a core of partition 0 of partitions in which sid's context has been absent for a
// minute short of protocol.AbsenceLimit, as its former owner left the clock.
func nearLimit(t *testing.T, sid string, partitions uint32) *protocol.Partition {
	t.Helper()
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits, Visibility: privateProjects{}}, protocol.State{
		Contexts: map[protocol.ContextKey]protocol.ContextState{{Session: sid, Context: ctxN(1)}: {
			Status: listenerwire.FanoutContextStatusRegistered, Change: newChangeID(), Cut: 1, Revision: 1, Epoch: 1, Parts: 1,
			Scope: testScope, Absence: protocol.AbsenceLimit - time.Minute,
		}},
	})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return core
}

// checkTwice runs reader's first two checks of absence on core, two minutes apart on the owner's
// clock, in a goroutine of their own, and answers each on the channel it returns.
func checkTwice(t *testing.T, reader *store.PresenceReader, core *protocol.Partition) <-chan checked {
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
	return checks
}

// requireNoRetirement fails the test unless both checks answer and owe nothing.
func requireNoRetirement(t *testing.T, checks <-chan checked) {
	t.Helper()
	for i := range 2 {
		got := testwait.Receive(t, fmt.Sprintf("absence check %d", i+1), checks)
		if got.err != nil {
			t.Fatalf("absence check %d: %v", i+1, got.err)
		}
		for _, write := range got.writes {
			t.Errorf("absence check %d owes a %s of %s/%s naming revision %d: the clock counted before the session's newest presence was read", i+1, write.Kind, write.Session, write.Context, write.Revision)
		}
	}
}

// A partition's first start resets its presence reader to envoy_presence's first sequence: with
// age removal having raised the stream's first sequence above 1, the reader reads from the first
// stored message, the presence of a session whose context its former owner left a minute short of
// the absence limit, which a first start on a shortened clock must not retire. The owner's first two
// checks of absence, two minutes apart, owe no retirement, and the core holds the presence, of the
// stream's first stored message.
func TestAFirstStartReadsThePresenceBucketFromItsFirstStoredMessage(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_first", 0, partitions)
	w.putPresence(t, sessionOf(t, "ses_filler", 1, partitions), "instance-filler")
	fanouttest.AgeOutPresence(t, w.ops)
	first := w.putPresence(t, sid, "instance-a")
	if first <= 1 {
		t.Fatalf("the presence is stored at %d, want a first sequence above 1", first)
	}
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	requireNoRetirement(t, checkTwice(t, reader, core))
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, which the stream's first stored message holds", sid)
	}
	if got := reader.Applied(); got.Seq != first || got.StreamID != w.streamID(t, "KV_"+native.PresenceBucket) {
		t.Errorf("the reader's applied position is %+v, want %d under the bucket's identity", got, first)
	}
}

// presencePulls counts the pulls of partition 0's presence reader durable that proxy has relayed.
func presencePulls(proxy *testnats.Proxy) func() int {
	next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.PresenceBucket + "." + scan.ReaderDurable(native.PresenceBucket, 0)
	return func() int {
		n := 0
		for _, pull := range proxy.Traffic().PullRequests {
			if pull.Subject == next {
				n++
			}
		}
		return n
	}
}

// The owner's first check of absence reads envoy_presence's last sequence at the stream's leader
// and waits until a delivery reaches it, whatever the durable's own server reports. A returned
// session's newest presence is stored at the leader after another session's, before the owner's
// activation. The presence durable delivers both while the server's answers to the owner's
// connection are held back, until each pull that took them has given up, so both deliveries are
// lost on their way: the durable's server holds nothing pending while the reader has read neither,
// as a durable whose server lags the leader answers. The owner's first two checks, two minutes
// apart on a clock its former owner left a minute short of the absence limit, wait; a later write
// shows the reader the skipped deliveries, it reads the newest presence again, and neither check
// owes the session's retirement.
func TestTheFirstAbsenceCheckWaitsForTheLeadersLastPresence(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	other := sessionOf(t, "ses_other", 1, partitions)
	w.putPresence(t, other, "instance-b")
	newest := w.putPresence(t, sid, "instance-a")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.PresenceBucket + "." + durable
	pulls := presencePulls(proxy)
	// The reader's pulls of one delivery are held back until the server's answers are.
	held := proxy.Withhold(next, `"batch":1`)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	testwait.Receive(t, "the reader's first pull, held back", held.Held())
	proxy.FreezeServerReplies()
	held.Release()
	testwait.Until(t, "the presence durable to deliver the newest presence", func() (uint64, bool) {
		got := fanouttest.ReaderDelivered(t, w.ops, native.PresenceBucket, 0)
		return got, got >= newest
	})
	delivered := pulls()
	testwait.Until(t, "a pull of the reader after the one that took the newest presence gave up", func() (int, bool) {
		n := pulls()
		return n, n > delivered
	})
	proxy.Restore()

	core := nearLimit(t, sid, partitions)
	before := pulls()
	checks := checkTwice(t, reader, core)
	testwait.Until(t, "two more pulls of the presence reader, or an absence check's answer", func() (int, bool) {
		n := pulls()
		return n, len(checks) > 0 || n >= before+2
	})
	w.putPresence(t, other, "instance-b")
	requireNoRetirement(t, checks)
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// Each check of absence reads envoy_presence's last sequence at the stream's leader again, not
// only the owner's first. The owner's first check ends on a core whose session's context its
// former owner left a minute short of the absence limit. Then the session returns: its newest
// presence is stored at the leader while every pull of the presence durable is held back. The
// owner's second check, two minutes later on its clock, waits for that presence; once the pulls go
// on and a later write shows the reader the delivery its held pull lost, it reads the presence, and
// the check owes no retirement.
func TestEachAbsenceCheckWaitsForThePresenceTheLeaderHeldWhenItBegan(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	other := sessionOf(t, "ses_other", 1, partitions)
	w.putPresence(t, other, "instance-b")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	now := time.Now()
	writes, err := reader.CheckAbsence(testnats.Context(t), core, now)
	if err != nil {
		t.Fatalf("the first absence check: %v", err)
	}
	if len(writes) > 0 {
		t.Fatalf("the first absence check owes %d writes, want none before the clock has counted", len(writes))
	}

	pulls := presencePulls(proxy)
	held := proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT.KV_"+native.PresenceBucket+"."+durable, "")
	testwait.Receive(t, "a pull of the reader, held back", held.Held())
	w.putPresence(t, sid, "instance-a")
	checks := make(chan checked, 1)
	go func() {
		writes, err := reader.CheckAbsence(testnats.Context(t), core, now.Add(2*time.Minute))
		checks <- checked{writes, err}
	}()
	before := pulls()
	testwait.Until(t, "two more pulls of the presence reader, held back, or the second check's answer", func() (int, bool) {
		n := pulls()
		return n, len(checks) > 0 || n >= before+2
	})
	held.Release()
	// Each pull held back takes a delivery the reader never hears of once released; the reader
	// reads them again once a later delivery shows it the skipped ones.
	testwait.Until(t, "the second absence check, while another session writes its presence", func() (int, bool) {
		if len(checks) > 0 {
			return len(checks), true
		}
		w.putPresence(t, other, "instance-b")
		return 0, false
	})
	got := <-checks
	if got.err != nil {
		t.Fatalf("the second absence check: %v", got.err)
	}
	for _, write := range got.writes {
		t.Errorf("the second absence check owes a %s of %s/%s naming revision %d: it weighed absence before the session's newest presence, which the leader held when the check began", write.Kind, write.Session, write.Context, write.Revision)
	}
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// steadyWrites is how many presence writes, one each 20 ms, an absence check must end within.
const steadyWrites = 1000

// Under steady presence writes each check of absence still ends: it reads envoy_presence's last
// sequence once, and the reader reaches that sequence while later writes keep the stream's tail
// ahead of every delivery. Every chunk crossing the owner's connection takes 300 ms each way, so
// the reader's deliveries trail the leader's tail while another session writes its presence each
// 20 ms; the owner's check ends before steadyWrites such writes have been stored.
func TestAnAbsenceCheckEndsUnderSteadyPresenceWrites(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	steady := sessionOf(t, "ses_steady", 1, partitions)
	w.putPresence(t, steady, "instance-a")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	proxy.SetLatency(600 * time.Millisecond)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits, Visibility: privateProjects{}}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}

	key, raw := presenceRecord(t, steady, "instance-a")
	kv := w.bucket(t, native.PresenceBucket)
	var stored atomic.Int64
	stop, written := make(chan struct{}), make(chan error, 1)
	go func() {
		for stored.Load() < steadyWrites {
			select {
			case <-stop:
				written <- nil
				return
			case <-time.After(20 * time.Millisecond):
			}
			if _, err := kv.Put(testnats.Context(t), key, raw); err != nil {
				written <- err
				return
			}
			stored.Add(1)
		}
		written <- nil
	}()
	testwait.Until(t, "the steady presence writes to begin", func() (int64, bool) {
		n := stored.Load()
		return n, n >= 25
	})
	_, err = reader.CheckAbsence(testnats.Context(t), core, time.Now())
	ended := stored.Load()
	close(stop)
	if err := testwait.Receive(t, "the steady presence writes to stop", written); err != nil {
		t.Fatalf("a steady presence write: %v", err)
	}
	if err != nil {
		t.Fatalf("the absence check: %v", err)
	}
	if ended >= steadyWrites {
		t.Fatalf("the absence check ended only once the %d steady presence writes had stopped", ended)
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
// it, nor for a position stored under another context's key. A handled position the bucket held
// before the reader's first start counts nothing: the reader starts past the bucket's last
// sequence. Each row's write is followed by a repeat-only write of a fence context of the
// partition, one more delivery again, so the row reads the counts once the reader has read past its
// write.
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
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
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

// setIdentity sets stream's identity in its metadata to identity, or takes it out where identity is
// "", as the operator: a stand-in for a bucket provisioning made with no identity, or for the new
// identity a restore writes.
func (w *world) setIdentity(t *testing.T, stream, identity string) {
	t.Helper()
	js := w.ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		if key != bus.StreamIDMetadataKey {
			metadata[key] = value
		}
	}
	if identity != "" {
		metadata[bus.StreamIDMetadataKey] = identity
	}
	cfg.Metadata = metadata
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("set %s's identity to %q: %v", stream, identity, err)
	}
}

// An owner reads a bucket only under its stream's identity: with envoy_presence's or
// envoy_session_positions' identity taken out of its stream's metadata, the owner's reader of it
// refuses to start, naming the bucket.
func TestAReaderRefusesABucketWithNoIdentity(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	w.setIdentity(t, "KV_"+native.PresenceBucket, "")
	w.setIdentity(t, "KV_"+native.PositionsBucket, "")
	if r, err := owner.ReadPresence(testnats.Context(t), readerPartitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{}); err == nil {
		r.Stop()
		t.Errorf("the presence reader started on a bucket with no identity")
	} else if !strings.Contains(err.Error(), native.PresenceBucket) {
		t.Errorf("the presence reader refused with %q, which names no %s", err, native.PresenceBucket)
	}
	if r, err := owner.ReadPositions(testnats.Context(t), readerPartitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{}); err == nil {
		r.Stop()
		t.Errorf("the positions reader started on a bucket with no identity")
	} else if !strings.Contains(err.Error(), native.PositionsBucket) {
		t.Errorf("the positions reader refused with %q, which names no %s", err, native.PositionsBucket)
	}
}

// A reader compares the position its checkpoint recorded only under its own identity, and only at
// or below its bucket's last sequence: a handled position stored before the reader starts counts no
// receipt when the recorded position names another identity of envoy_session_positions, or names
// its identity past the bucket's last sequence, as a restore leaves it, since the reader then starts
// past the bucket's last sequence as with no checkpoint; and counts one when the recorded position
// names the bucket's own identity at a sequence before it.
func TestAReaderComparesItsRecordedPositionOnlyUnderItsIdentity(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_identity", 0, partitions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	context := w.positionWriter(t, sid, ctxN(1))
	notifications := w.streamID(t, bus.Stream)
	context.write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 5, 5, notifications, 5
	})
	identity := w.streamID(t, "KV_"+native.PositionsBucket)
	durable := scan.ReaderDurable(native.PositionsBucket, 0)
	stored, err := w.bucket(t, native.PositionsBucket).Get(testnats.Context(t), context.key)
	if err != nil {
		t.Fatalf("read the stored position: %v", err)
	}

	other, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{StreamID: "positions-before-a-restore", Seq: 0})
	if err != nil {
		t.Fatalf("the positions reader under another recorded identity: %v", err)
	}
	if got := other.Position(); got != (store.ReaderPosition{StreamID: identity, Seq: stored.Revision()}) {
		t.Errorf("under another recorded identity the reader starts at %+v, want past the bucket's last sequence %d under %s", got, stored.Revision(), identity)
	}
	other.Stop()
	if got := other.Receipts(); got != 0 {
		t.Errorf("under another recorded identity the reader counted %d receipts of a position stored before it, want none", got)
	}

	restored, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{StreamID: identity, Seq: stored.Revision() + 5})
	if err != nil {
		t.Fatalf("the positions reader past the bucket's last sequence: %v", err)
	}
	if got := restored.Position(); got != (store.ReaderPosition{StreamID: identity, Seq: stored.Revision()}) {
		t.Errorf("with its recorded position past the bucket's last sequence %d the reader starts at %+v, want at that last sequence", stored.Revision(), got)
	}
	restored.Stop()

	// A durable no reader has pulled, so no pull of the stopped reader takes its deliveries.
	own, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 1), store.ReaderPosition{StreamID: identity, Seq: stored.Revision() - 1})
	if err != nil {
		t.Fatalf("the positions reader under its own recorded identity: %v", err)
	}
	t.Cleanup(own.Stop)
	testwait.Until(t, "the receipt of the position after the recorded one", func() (uint64, bool) {
		got := own.Receipts()
		return got, got == 1
	})
}
