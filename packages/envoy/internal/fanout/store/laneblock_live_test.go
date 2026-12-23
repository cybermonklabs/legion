//go:build natslive

// The lane rule's real-server cases: what a source stored under a writer's lane subject is decided
// on (store.DecideLaneSource), its raw header block as ENVOY_NOTIFICATIONS' leader stores it, in a
// live decision, a moved session's backfill and a rebuild, and the duplicate window that keeps a
// writer's repeated key from being stored twice.

package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// laneBlockSession is the session whose lanes these tests write, and laneBlockContext its one
// context.
const laneBlockSession = "ses_lane"

var laneBlockContext = fmt.Sprintf("%064x", 1)

// laneBlockHeld is the stream of the tests' own beside ENVOY_NOTIFICATIONS that holds each message a
// raw HPUB plants, which a direct get's answer aimed at a lane carries.
const laneBlockHeld = "LANE_HELD"

// laneBlockCopies is how many copies a decision of DecideLaneSource owes.
func laneBlockCopies(result protocol.Result) int {
	n := 0
	for _, w := range result.Writes {
		if w.Kind == protocol.WriteCopy {
			n++
		}
	}
	return n
}

// laneBlockWake stores, as the writer, a clean wake on brokerWake, a broker's wake lane, under its
// writer's Nats-Msg-Id form with nonce n, and returns its sequence.
func (w *world) laneBlockWake(t *testing.T, brokerWake string, n int) uint64 {
	t.Helper()
	return w.publishMsg(t, &natsgo.Msg{Subject: brokerWake, Header: natsgo.Header{native.HeaderNatsMsgID: {fmt.Sprintf("brokerwake.%032x", n)}}, Data: []byte("wake")})
}

// laneBlockStreams is a world whose ENVOY_NOTIFICATIONS also carries the broker's wake lane and the
// notice lane, which the rig's subjects leave out.
func laneBlockStreams(t *testing.T) *world {
	t.Helper()
	w := startWorld(t)
	ctx := testnats.Context(t)
	js := w.ops.JetStream(bus.Stream)
	notifications, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := notifications.CachedInfo().Config
	config.Subjects = append(config.Subjects, native.BrokerWakePrefix+">", native.NoticePrefix+">")
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("add the two lanes to %s: %v", bus.Stream, err)
	}
	return w
}

// laneBlockWorld is laneBlockStreams' world with laneBlockSession's context registered in a core of
// one partition, and fan-out's connection to member 0 through a proxy, whose client
// DecideLaneSource reads blocks on.
func laneBlockWorld(t *testing.T) (*world, *protocol.Partition, store.LaneBlocks, *testnats.Proxy) {
	t.Helper()
	w := laneBlockStreams(t)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	core := coreOf(t)
	mailboxWrites(t, core, w.contextRecord(t, laneBlockSession, laneBlockContext, registrationOf()))
	return w, core, store.LaneBlocks{Client: &bus.Client{Conn: conn}}, proxy
}

// laneBlockPlant stores on lane, a lane subject, a direct get's answer aimed there for a message a
// raw HPUB planted in laneBlockHeld on a subject of its own, the n-th: the planted message's stored
// header block holds the Nats-Msg-Id of lane's writer of form, an empty line and a header past it,
// X-Planted, after which nats-server writes the answer's four headers. It returns the answer as
// ENVOY_NOTIFICATIONS stores it, failing the test unless nats.go's decoded Header of it shows that
// id alone.
func (w *world) laneBlockPlant(t *testing.T, lane, form string, n int) protocol.Source {
	t.Helper()
	ctx := testnats.Context(t)
	if _, err := w.ops.JetStream(bus.Stream).CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: laneBlockHeld, Subjects: []string{"lane.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", laneBlockHeld, err)
	}
	heldSubject := fmt.Sprintf("lane.held.%d", n)
	planted := fmt.Sprintf("NATS/1.0\r\n%s: %s.%032x\r\n\r\nX-Planted: 1\r\n\r\n", native.HeaderNatsMsgID, form, 100+n)
	payload := fmt.Sprintf("planted %d for %s", n, lane)
	testnats.PublishHeaderBlock(t, w.rig.Servers[0].URL(), w.rig.OperatorSeed(bus.Stream), heldSubject, []byte(planted), []byte(payload))
	testwait.Until(t, laneBlockHeld+" to store the message planted on "+heldSubject, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, laneBlockHeld, heldSubject)
		return msg, err == nil && string(msg.Data) == payload
	})
	if err := w.ops.Conn(bus.Stream).PublishRequest("$JS.API.DIRECT.GET."+laneBlockHeld+"."+heldSubject, lane, nil); err != nil {
		t.Fatalf("aim a direct get of %s at %s: %v", heldSubject, lane, err)
	}
	answer := testwait.Until(t, "ENVOY_NOTIFICATIONS to store the answer aimed at "+lane, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, lane)
		return msg, err == nil && string(msg.Data) == payload
	})
	src := w.storedSource(t, answer.Sequence)
	if _, shown := src.Header[native.HeaderNatsStream]; shown || len(src.Header[native.HeaderNatsMsgID]) != 1 {
		t.Fatalf("nats.go decodes the planted answer on %s as %v, want its Nats-Msg-Id alone", lane, src.Header)
	}
	return src
}

// On the rig's three-server cluster, a direct get's answer aimed at each lane of laneBlockSession, the
// broker's wake lane and the project-less notice lane, for a message a raw HPUB planted in a stream
// of the test's own beside ENVOY_NOTIFICATIONS, laneBlockHeld: its stored header block holds the
// lane's own writer's Nats-Msg-Id form, an empty line and a header past it, so nats.go's decoded
// Header of the answer ENVOY_NOTIFICATIONS stores shows that id alone. ReadLaneBlock answers the
// stored block byte for byte, the four headers of the direct get's answer past its empty line, and
// DecideLaneSource decides the answer no copy. A writer's clean wake, while ENVOY_NOTIFICATIONS'
// message get is refused at fan-out's proxy, is answered the refusal and no decision, and once the
// read is answered it is decided its copy.
func TestAPlantedLaneAnswerIsRefusedOnItsRawHeaderBlock(t *testing.T) {
	w, core, blocks, proxy := laneBlockWorld(t)
	ctx := testnats.Context(t)
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject("_", laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	for i, lane := range []struct{ subject, form string }{{brokerWake, "brokerwake"}, {notice, "notice.kept"}} {
		src := w.laneBlockPlant(t, lane.subject, lane.form, i)
		block, err := blocks.ReadLaneBlock(ctx, src.Seq)
		empty := bytes.Index(block, []byte("\r\n\r\n"))
		if err != nil || empty < 0 || !bytes.Contains(block[empty:], []byte(native.HeaderNatsStream+": "+laneBlockHeld)) || !bytes.Contains(block[empty:], []byte("X-Planted: 1")) {
			t.Errorf("ReadLaneBlock of the planted answer on %s answers %q, %v; want the stored block, the four headers past its empty line", lane.subject, block, err)
		}
		result, err := store.DecideLaneSource(ctx, blocks, core, src)
		if err != nil || laneBlockCopies(result) != 0 {
			t.Errorf("the planted answer on %s is decided %d copies, %v; want none", lane.subject, laneBlockCopies(result), err)
		}
	}

	wake := w.storedSource(t, w.laneBlockWake(t, brokerWake, 200))
	refused := proxy.RefuseRequests("$JS.API.STREAM.MSG.GET."+bus.Stream, "")
	if result, err := store.DecideLaneSource(ctx, blocks, core, wake); err == nil || len(result.Writes) != 0 {
		t.Errorf("while its block's read is refused, the writer's wake is decided %+v, %v; want the refusal and no decision", result.Writes, err)
	}
	refused.Release()
	if result, err := store.DecideLaneSource(ctx, blocks, core, wake); err != nil || laneBlockCopies(result) != 1 {
		t.Errorf("once its block's read is answered, the writer's wake is decided %d copies, %v; want its one copy", laneBlockCopies(result), err)
	}
}

// A moved session's activation backfill decides each lane source it reads on the raw header block
// ENVOY_NOTIFICATIONS' leader stores for it. laneBlockSession's context registers following its
// broker's wake lane, activating a transfer whose start is before a direct get's answer planted on
// that lane (laneBlockPlant) and a writer's clean wake. While the read of the wake's block is
// refused at the owner's proxy, the backfill's resumption is that refusal and the core still holds
// the registration; once the read is answered, the backfill copies the wake alone, before the
// registration's marker, and the planted answer nowhere.
func TestABackfillDecidesALaneSourceOnItsRawHeaderBlock(t *testing.T) {
	w := laneBlockStreams(t)
	ctx := testnats.Context(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	start := w.publish(t, backfillTopic, bus.Stream)
	planted := w.laneBlockPlant(t, brokerWake, "brokerwake", 0)
	wake := w.laneBlockWake(t, brokerWake, 300)
	registration := w.contextRecord(t, laneBlockSession, laneBlockContext, registrationWith(&listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: start}, brokerWake))
	core := coreOf(t)
	b := heldBackfill(t, owner, core, registration)

	refused := proxy.RefuseRequests(notificationsGet, fmt.Sprintf(`{"seq":%d}`, wake))
	if result, err := b.Resume(ctx); err == nil {
		t.Errorf("while the read of the writer's wake's block is refused, the backfill's resumption answers %d writes; want the refusal", len(result.Writes))
	}
	if pending := core.Pending(); pending == nil || pending.Kind != protocol.PendingBackfill {
		t.Errorf("while the read of the writer's wake's block is refused, the core holds %+v; want the registration held for its backfill", pending)
	}
	refused.Release()
	if result, err := b.Resume(ctx); err != nil || result.Pending != nil {
		t.Fatalf("once the read of the wake's block is answered, the backfill's resumption = %+v, %v; want the writes it owes", result, err)
	}
	if _, err := b.Store(ctx, cw); err != nil {
		t.Fatalf("the backfill's stores: %v", err)
	}
	mailbox := mailboxOf(t, laneBlockSession, laneBlockContext)
	want := []string{copyAt(notifications, wake), native.MarkerRegistration}
	if got := (&restoreRig{world: w}).mailboxLog(t, mailbox); !slices.Equal(got, want) {
		t.Errorf("the backfill stores %q in %s; want %q: the writer's wake at %d copied, and the planted answer at %d copied nowhere", got, mailbox, want, wake, planted.Seq)
	}
}

// A rebuild after a restore of ENVOY_MAILBOXES decides each lane source on the raw header block
// ENVOY_NOTIFICATIONS' leader stores for it, through its arm's DecideLaneSource. Partition 1's routed
// owner copies a writer's clean wake w1 and commits it; ENVOY_MAILBOXES is snapshotted; the owner
// decides a direct get's answer planted on the same lane (laneBlockPlant), copied nowhere, and a
// second clean wake w2. The stream is restored from the snapshot under a new identity while the
// owner's connection is held, and the owner recovers in place. While the read of w2's block is
// refused at the owner's proxy, the rebuild reads it again and ends only once it is answered; then
// the mailbox holds w2's copy again, after the restore's gap marker and before rebuild_complete, and
// no copy of the planted answer.
func TestARebuildAfterAMailboxRestoreDecidesALaneSourceOnItsRawHeaderBlock(t *testing.T) {
	w := laneBlockStreams(t)
	r := &restoreRig{world: w, records: map[uint64]protocol.ContextRecord{}}
	o := confirmingOwnerIn(t, w, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register())
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	notifications := w.streamID(t, bus.Stream)
	brokerWake, err := native.BrokerWakeSubject(o.c.SID)
	if err != nil {
		t.Fatal(err)
	}
	w1 := w.laneBlockWake(t, brokerWake, 400)
	o.decide(t, w1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through w1: %v", err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	planted := w.laneBlockPlant(t, brokerWake, "brokerwake", 0)
	o.decide(t, planted.Seq)
	w2 := w.laneBlockWake(t, brokerWake, 401)
	o.decide(t, w2)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
	w.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
	}

	refused := o.proxy.RefuseRequests(notificationsGet, fmt.Sprintf(`{"seq":%d}`, w2))
	rebuilt := make(chan error, 1)
	go func() {
		for {
			done, err := o.owner.RebuildStep(ctx)
			if err != nil || done {
				rebuilt <- err
				return
			}
		}
	}()
	var ended bool
	var rebuildErr error
	reads := testwait.Until(t, "the rebuild to read w2's block again while its read is refused, or to end", func() (int, bool) {
		select {
		case rebuildErr = <-rebuilt:
			ended = true
			return refused.Requests(), true
		default:
			n := refused.Requests()
			return n, n >= 2
		}
	})
	if ended {
		t.Errorf("while the read of w2's block is refused, the rebuild ends after %d reads of it, %v; want it held at w2, reading the block again", reads, rebuildErr)
	}
	refused.Release()
	if !ended {
		rebuildErr = testwait.Receive(t, "the rebuild to end once the read of w2's block is answered", rebuilt)
	}
	if rebuildErr != nil {
		t.Fatalf("the rebuild after the restore: %v", rebuildErr)
	}
	want := []string{native.MarkerRegistration, copyAt(notifications, w1), "gap " + native.GapKindStreamReplaced, copyAt(notifications, w2), native.MarkerRebuildComplete}
	if got := r.mailboxLog(t, mailbox); !slices.Equal(got, want) {
		t.Errorf("after the rebuild from the mailbox restore, %s holds %q; want %q: the writer's wake w2 at %d copied again, and the planted answer at %d copied nowhere", mailbox, got, want, w2, planted.Seq)
	}
}

// On the rig's ENVOY_NOTIFICATIONS, whose duplicate window equals its retention, a writer's wake of
// laneBlockSession whose key is published again repeatGap later, well within that retention and past a
// window of a second, is stored once, so DecideLaneSource meets one source and decides its copy
// once, with no state of fan-out's own.
func TestALaneKeyRepeatedWithinRetentionIsDecidedOnce(t *testing.T) {
	const repeatGap = 2 * time.Second
	w, core, blocks, _ := laneBlockWorld(t)
	ctx := testnats.Context(t)
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	first := w.laneBlockWake(t, brokerWake, 500)
	time.Sleep(repeatGap)
	w.laneBlockWake(t, brokerWake, 500)
	var seqs []uint64
	for next := first; ; {
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(ctx, bus.Stream, brokerWake, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read the wakes stored from %d: %v", next, err)
		}
		seqs, next = append(seqs, msg.Sequence), msg.Sequence+1
	}
	copies := 0
	for _, seq := range seqs {
		result, err := store.DecideLaneSource(ctx, blocks, core, w.storedSource(t, seq))
		if err != nil {
			t.Fatalf("DecideLaneSource(%d): %v", seq, err)
		}
		copies += laneBlockCopies(result)
	}
	if len(seqs) != 1 || copies != 1 {
		t.Errorf("the wake whose key is published again %s later is stored %d times and decided %d copies, want once each", repeatGap, len(seqs), copies)
	}
}
