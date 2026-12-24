//go:build natslive

package store_test

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// roomLimit is ENVOY_NOTIFICATIONS' byte limit in a test that fills it up.
const roomLimit = 1 << 20

// startFullWorld is startWorld's world with ENVOY_NOTIFICATIONS holding at most roomLimit bytes.
func startFullWorld(t *testing.T) *world {
	t.Helper()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: readerPartitions})
	ops := rig.ConnectOperators(t, 0)
	return &world{
		rig:    rig,
		stores: fanouttest.Stores(t, ops, fanouttest.Options{Partitions: readerPartitions, NotificationsMaxBytes: roomLimit}),
		ops:    ops,
		writer: jetStream(t, rig.Connect(t, 2, rig.Writer)),
	}
}

// fillNotifications stores filler in ENVOY_NOTIFICATIONS as the test writer, on a session subject
// no test reads, until the stream refuses one byte more of it: messages of 1 KiB, then of 64 B,
// then of 1 B, each until the stream's byte limit refuses one, so no fence version fits.
func (w *world) fillNotifications(t *testing.T) {
	t.Helper()
	subject := contracts.AgentSubject(project, "ses_filler")
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			ack, err := w.writer.Publish(testnats.Context(t), subject, make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, bus.Stream)
				}
				break
			}
			if ack.Stream != bus.Stream {
				t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, bus.Stream)
			}
		}
	}
}

// makeRoom doubles ENVOY_NOTIFICATIONS' byte limit, as the operator: the stream has room again.
func (w *world) makeRoom(t *testing.T) {
	t.Helper()
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.MaxBytes *= 2
	if _, err := w.ops.JetStream(bus.Stream).UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("raise %s's byte limit to %d: %v", bus.Stream, cfg.MaxBytes, err)
	}
}

// refusedForRoom counts the answers of answers that refuse a store for room: JetStream's code 10077.
func refusedForRoom(answers []testnats.Answer) int {
	n := 0
	for _, answer := range answers {
		if bytes.Contains(answer.Data, []byte(`"err_code":10077`)) {
			n++
		}
	}
	return n
}

// A contender whose copy-fence install ENVOY_NOTIFICATIONS refuses for room stores it again each
// retry interval and stops nothing, and activates only once both fences hold its versions. With the
// stream full, B's acquisition takes the owner key and its copy-fence store is refused for room
// again and again, while the owner key stays phase acquiring; once the stream has room again, the
// store lands, the mailbox fence's after it, and B activates at its term.
func TestAContenderWhoseInstallIsRefusedForRoomActivatesOnceBothFencesInstall(t *testing.T) {
	w := startFullWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	w.acquire(t, 0, config(p, holderA))
	w.fillNotifications(t)
	conn, _, proxy := w.fanout(t, 1)
	stores := proxy.RecordAnswers(native.CopyFenceSubject(p), "")
	type acquired struct {
		owner *store.Owner
		err   error
	}
	done := make(chan acquired, 1)
	go func() {
		owner, err := store.Acquire(ctx, conn, config(p, holderB))
		done <- acquired{owner, err}
	}()
	testwait.Until(t, "B's copy-fence store to be refused for room twice", func() (int, bool) {
		n := refusedForRoom(stores.Answers())
		return n, n >= 2
	})
	select {
	case got := <-done:
		t.Fatalf("B's acquisition ended (%v) with ENVOY_NOTIFICATIONS full", got.err)
	default:
	}
	key, ok := w.ownerKey(t, p)
	if !ok || key.Holder != holderB || key.Phase != listenerwire.FanoutPhaseAcquiring {
		t.Fatalf("the owner key holds %+v (stored %t) while B's install is refused for room, want B's, acquiring", key, ok)
	}

	w.makeRoom(t)
	got := testwait.Receive(t, "B's acquisition once the stream has room", done)
	if got.err != nil {
		t.Fatalf("B's acquisition once the stream has room: %v", got.err)
	}
	w.requireOwner(t, p, got.owner.Term(), holderB, listenerwire.FanoutPhaseActive, got.owner)
	versions := w.versions(t, bus.Stream, native.CopyFenceSubject(p))
	if newest := versions[len(versions)-1].seq; newest != got.owner.CopyFence().Seq {
		t.Fatalf("the copy fence's newest version is at %d, want B's at %d", newest, got.owner.CopyFence().Seq)
	}
}

// An owner's refresh whose copy-fence store ENVOY_NOTIFICATIONS refuses for room stores it again
// each retry interval of the owner's clock and stops nothing; once it has been refused for a day it
// logs an alert, as an error naming the fence; once the stream has room again, the store lands and
// the refresh ends. The owner's clock is a fake one the test moves: half a day, and then the other
// half, each while the refresh waits.
func TestARefreshRefusedForRoomForADayAlerts(t *testing.T) {
	w := startFullWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	fake := clocktest.New(time.Now())
	var logs logtest.Recorder
	cfg := config(p, holderA)
	cfg.Clock, cfg.Logger = fake, slog.New(&logs)
	owner, _, _ := w.acquire(t, 0, cfg)
	held := owner.CopyFence().Seq
	w.fillNotifications(t)
	refreshed := make(chan error, 1)
	go func() { refreshed <- owner.RefreshFences(ctx) }()
	alerts := func() []slog.Record {
		var out []slog.Record
		for _, record := range logs.Records() {
			if record.Level == slog.LevelError {
				out = append(out, record)
			}
		}
		return out
	}
	for range 2 {
		fake.AwaitArmed(t, "the refresh's wait for room", 1)
		if got := alerts(); len(got) != 0 {
			t.Fatalf("the owner alerted %q before its refresh was refused for a day", got[0].Message)
		}
		fake.Advance(12 * time.Hour)
	}
	got := testwait.Until(t, "the owner's alert of a refresh refused for a day", func() ([]slog.Record, bool) {
		got := alerts()
		return got, len(got) > 0
	})
	named := false
	got[0].Attrs(func(attr slog.Attr) bool {
		named = named || attr.Key == "fence" && attr.Value.String() == native.CopyFenceSubject(p)
		return true
	})
	if len(got) != 1 || !named {
		t.Fatalf("the owner alerted %d times, the first naming the copy fence %t, want once, naming it", len(got), named)
	}
	select {
	case err := <-refreshed:
		t.Fatalf("the refresh ended (%v) with ENVOY_NOTIFICATIONS full", err)
	default:
	}
	if err := owner.Err(); err != nil {
		t.Fatalf("the owner stopped while its refresh waited for room: %v", err)
	}

	w.makeRoom(t)
	fake.AwaitArmed(t, "the refresh's wait for room", 1)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the refresh once the stream has room", refreshed); err != nil {
		t.Fatalf("the refresh once the stream has room: %v", err)
	}
	if now := owner.CopyFence().Seq; now <= held {
		t.Fatalf("the owner's copy fence is at %d after its refresh, want past %d", now, held)
	}
	if err := owner.Err(); err != nil {
		t.Fatalf("the owner stopped: %v", err)
	}
}

// A gate the owner records while its fence refresh waits for room (Owner.RecordGate) keeps the
// owner writing, once with ENVOY_NOTIFICATIONS full, which holds back the copy fence's store, and
// once with ENVOY_MAILBOXES full, which holds back the mailbox fence's after the copy fence's has
// landed, envoy_fanout uncapped each time. With the refresh seen waiting on a store refused for room
// (10077), its retry armed on the owner's fake clock, RecordGate completes with no clock advance and
// no room freed: the owner key holds the gate under the owner's term at a new revision, which is the
// owner's, with its holder, phase and every fence sequence the refresh adopted so far unchanged, and
// a checkpoint commits while the refresh still waits. Once the stream has room and the refresh
// ends, the owner key holds the same gate beside every fence sequence the owner holds, and a second
// checkpoint commits.
func TestRecordGateKeepsTheOwnerWriting(t *testing.T) {
	for _, full := range []struct {
		name, stream string
		fence        func(uint64) string
	}{
		{"with ENVOY_NOTIFICATIONS full", bus.Stream, native.CopyFenceSubject},
		{"with ENVOY_MAILBOXES full", native.MailboxStream, native.MailboxFenceSubject},
	} {
		t.Run(full.name, func(t *testing.T) {
			options := fanouttest.Options{Partitions: readerPartitions}
			if full.stream == bus.Stream {
				options.NotificationsMaxBytes = roomLimit
			} else {
				options.MailboxesMaxBytes = roomLimit
			}
			w := startWorldOf(t, options)
			const p = 0
			ctx := testnats.Context(t)
			fake := clocktest.New(time.Now())
			cfg := config(p, holderA)
			cfg.Clock = fake
			owner, _, proxy := w.acquire(t, 0, cfg)
			first, second := w.source(t, p), w.source(t, p)
			stores := proxy.RecordAnswers(full.fence(p), "")
			w.fillStream(t, full.stream)
			refreshed := make(chan error, 1)
			go func() { refreshed <- owner.RefreshFences(ctx) }()
			testwait.Until(t, "the refresh's fence store to be refused for room", func() (int, bool) {
				n := refusedForRoom(stores.Answers())
				return n, n >= 1
			})
			fake.AwaitArmed(t, "the refresh's wait for room", 1)
			before, _ := w.ownerKey(t, p)
			_, beforeRevision, _ := w.stateAt(t, store.OwnerKey(p))

			gate := listenerwire.FanoutGate{MarksStreamID: "marks-1", FanoutStreamID: w.streamID(t, stateStream), ReconcileGen: 2, HeldSessions: 1}
			if err := owner.RecordGate(ctx, gate); err != nil {
				t.Fatalf("the owner records its gate while its refresh waits: %v", err)
			}
			want := gate
			want.Term = owner.Term()
			got, _ := w.ownerKey(t, p)
			_, revision, _ := w.stateAt(t, store.OwnerKey(p))
			if got.Gate == nil || !reflect.DeepEqual(*got.Gate, want) || revision <= beforeRevision || owner.Revision() != revision {
				t.Fatalf("after RecordGate the owner key holds the gate %+v at %d and the owner's revision is %d, want %+v at the owner's revision, past %d",
					got.Gate, revision, owner.Revision(), want, beforeRevision)
			}
			if got.Term != before.Term || got.Holder != before.Holder || got.Phase != before.Phase || got.Damaged != nil || namedFences(got) != heldFences(owner) {
				t.Fatalf("RecordGate wrote the owner key %+v beside its gate, want the term, holder and phase of %+v with the fences the owner holds, %v", got, before, heldFences(owner))
			}
			w.advanceTo(t, owner, first)
			select {
			case err := <-refreshed:
				t.Fatalf("the refresh ended (%v) with %s full", err, full.stream)
			default:
			}

			w.makeRoomIn(t, full.stream)
			fake.AwaitArmed(t, "the refresh's wait for room", 1)
			fake.Advance(time.Second)
			if err := testwait.Receive(t, "the refresh once the stream has room", refreshed); err != nil {
				t.Fatalf("the refresh once the stream has room: %v", err)
			}
			after, _ := w.ownerKey(t, p)
			if after.Gate == nil || !reflect.DeepEqual(*after.Gate, want) {
				t.Fatalf("after the refresh the owner key holds the gate %+v, want %+v", after.Gate, want)
			}
			if namedFences(after) != heldFences(owner) {
				t.Fatalf("after the refresh the owner key names the fences %v, want the owner's %v", namedFences(after), heldFences(owner))
			}
			w.advanceTo(t, owner, second)
			if err := owner.Err(); err != nil {
				t.Fatalf("the owner stopped: %v", err)
			}
		})
	}
}

// A stop at damage the owner records while its fence refresh waits for room stands. With
// ENVOY_NOTIFICATIONS full and the refresh seen waiting on a store refused for room, its retry
// armed on the owner's fake clock, a skipped source that reads no message and that the stream's
// deleted list does not name, read once and again DamageRecheck later (Owner.ReadSkipped), stops
// the owner at damage, writing its owner key in the phase damaged. Once the stream has room and the
// refresh ends, the owner key still holds the phase damaged with that damage beside the fences the
// owner holds, and so does the owner's record, which a gate recorded after the refresh writes on.
func TestADamageStopDuringARefreshStands(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{Partitions: readerPartitions, NotificationsMaxBytes: roomLimit})
	const p = 0
	ctx := testnats.Context(t)
	fake := clocktest.New(time.Now())
	cfg := config(p, holderA)
	cfg.Clock = fake
	owner, _, proxy := w.acquire(t, 0, cfg)
	before, skipped, after := w.source(t, p), w.source(t, p), w.source(t, p)
	stores := proxy.RecordAnswers(native.CopyFenceSubject(p), "")
	w.fillNotifications(t)
	refreshed := make(chan error, 1)
	go func() { refreshed <- owner.RefreshFences(ctx) }()
	testwait.Until(t, "the refresh's copy-fence store to be refused for room", func() (int, bool) {
		n := refusedForRoom(stores.Answers())
		return n, n >= 1
	})
	fake.AwaitArmed(t, "the refresh's wait for room", 1)

	proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(skipped), testnats.UntilReleased)
	if _, _, err := owner.ReadSkipped(ctx, sourceSubjectOf(p), before, after); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("the first read of the skipped source at %d answered %v, want it undecided", skipped, err)
	}
	fake.Advance(store.DamageRecheck)
	fake.AwaitArmed(t, "the refresh's wait for room after its retry", 1)
	if _, _, err := owner.ReadSkipped(ctx, sourceSubjectOf(p), before, after); !errors.Is(err, store.ErrDamaged) {
		t.Fatalf("the read of the skipped source at %d %v later answered %v, want the owner's stop at damage", skipped, store.DamageRecheck, err)
	}
	requireDamaged := func(what string) listenerwire.FanoutOwner {
		t.Helper()
		key, ok := w.ownerKey(t, p)
		if !ok || key.Phase != listenerwire.FanoutPhaseDamaged || key.Damaged == nil || key.Damaged.Seq != skipped {
			t.Fatalf("%s the owner key holds %+v, want the phase damaged at %d", what, key, skipped)
		}
		return key
	}
	requireDamaged("after the stop at damage")
	select {
	case err := <-refreshed:
		t.Fatalf("the refresh ended (%v) with %s full", err, bus.Stream)
	default:
	}

	w.makeRoomIn(t, bus.Stream)
	fake.AwaitArmed(t, "the refresh's wait for room", 1)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the refresh once the stream has room", refreshed); err != nil {
		t.Fatalf("the refresh once the stream has room: %v", err)
	}
	if key := requireDamaged("after the refresh"); namedFences(key) != heldFences(owner) {
		t.Fatalf("after the refresh the owner key names the fences %v, want the owner's %v", namedFences(key), heldFences(owner))
	}
	gate := listenerwire.FanoutGate{MarksStreamID: "marks-1", FanoutStreamID: w.streamID(t, stateStream), ReconcileGen: 1}
	if err := owner.RecordGate(ctx, gate); err != nil {
		t.Fatalf("the owner records a gate after the refresh: %v", err)
	}
	if key := requireDamaged("after a gate recorded from the owner's record"); key.Gate == nil {
		t.Fatalf("the owner key holds no gate after RecordGate")
	}
}

// fillStream stores filler in stream until it refuses one byte more of it, as fillNotifications
// does: into ENVOY_NOTIFICATIONS as the test writer, and into ENVOY_MAILBOXES as its operator, on
// partition 1's mailbox, which no test of partition 0 reads.
func (w *world) fillStream(t *testing.T, stream string) {
	t.Helper()
	if stream == bus.Stream {
		w.fillNotifications(t)
		return
	}
	subject, _ := mailbox(t, 1)
	js := w.ops.JetStream(stream)
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			if _, err := js.Publish(testnats.Context(t), subject, make([]byte, size)); err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, stream)
				}
				break
			}
		}
	}
}

// makeRoomIn doubles stream's byte limit, as its operator: the stream has room again.
func (w *world) makeRoomIn(t *testing.T, stream string) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.MaxBytes *= 2
	if _, err := w.ops.JetStream(stream).UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("raise %s's byte limit to %d: %v", stream, cfg.MaxBytes, err)
	}
}

// namedFences are the copy, mailbox and control fence sequences record names, 0 for a control
// fence it names none of.
func namedFences(record listenerwire.FanoutOwner) [3]uint64 {
	control := uint64(0)
	if record.ControlFenceSeq != nil {
		control = *record.ControlFenceSeq
	}
	return [3]uint64{record.CopyFenceSeq, record.MailboxFenceSeq, control}
}

// heldFences are the copy, mailbox and control fence sequences owner holds.
func heldFences(owner *store.Owner) [3]uint64 {
	return [3]uint64{owner.CopyFence().Seq, owner.MailboxFence().Seq, owner.ControlFence().Seq}
}

// A refresh that finds no version of a fence while the fence's subject is a record its stream's
// leader lists and cannot read, which the rig's proxy stands in for by answering "no message" to
// every get of the subject's last message while it stays listed, stores nothing over it and stops
// nothing, as a refresh refused for room: it reports it, reads and stores again each retry
// interval, and the owner goes on copying under the versions it holds. Once the record reads
// again, the refresh stores its version and ends. For the copy fence, the read after each wait
// that finds its subject still listed keeps the refresh waiting; only a subject that read finds
// empty, its version aged out, stops the owner.
func TestARefreshOverAnUnreadableFenceWaitsAndStoresOnceItReads(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	for i, row := range []struct {
		name, stream string
		fence        func(store.Fence, store.Fence) store.Fence
	}{
		{"the copy fence", bus.Stream, func(c, _ store.Fence) store.Fence { return c }},
		{"the mailbox fence", native.MailboxStream, func(_, m store.Fence) store.Fence { return m }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := uint32(i)
			logs := &logtest.Recorder{}
			cfg := config(p, holderA)
			cfg.Logger = slog.New(logs)
			conn, _, proxy := w.fanout(t, 0)
			owner, err := store.Acquire(ctx, conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition %d: %v", p, err)
			}
			cw := writerOf(t, owner, 0)
			held := row.fence(owner.CopyFence(), owner.MailboxFence())
			read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(row.stream), lastBySubject(held.Subject), testnats.UntilReleased)
			done := make(chan error, 1)
			go func() { done <- owner.RefreshFences(ctx) }()
			testwait.Until(t, "the refresh to read its fence again after a retry interval", func() (int, bool) {
				select {
				case err := <-done:
					t.Fatalf("the refresh ended while its fence could not be read: %v", err)
				default:
				}
				return read.Requests(), read.Requests() >= 7
			})
			if err := owner.Err(); err != nil {
				t.Fatalf("the owner stopped while its fence could not be read: %v", err)
			}
			src := w.storedSource(t, w.source(t, p))
			storeOne(t, cw, copyTo(src, sid(p), ctxN(1)), src)
			if !slices.ContainsFunc(logs.Records(), func(r slog.Record) bool {
				return r.Level == slog.LevelWarn && strings.Contains(r.Message, "listed and unreadable")
			}) {
				t.Fatal("the owner reported no refresh waiting on an unreadable fence")
			}
			read.Release()
			if err := testwait.Receive(t, "the refresh once its fence reads again", done); err != nil {
				t.Fatalf("the refresh once its fence reads again: %v", err)
			}
			if now := row.fence(owner.CopyFence(), owner.MailboxFence()); now.Seq <= held.Seq {
				t.Fatalf("the owner's %s is at %d after its refresh, want past %d", row.name, now.Seq, held.Seq)
			}
		})
	}
}
