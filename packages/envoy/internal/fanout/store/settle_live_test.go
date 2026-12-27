//go:build natslive

package store_test

import (
	"log/slog"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A backfill copy stored again under a nonce settles with the registration that owes it, not with
// the older source it copies. Sources b and s follow the transfer's start, and registration R
// after them activates the transfer; the role-service stand-in stored a foreign message under the
// id of R's backfill copy of b first. Owner A, its checkpoint at s-1, stores R's backfill: the copy
// of b is answered as that duplicate and stored again under a nonce whose key A creates. A's
// checkpoint then passes s, and R is still unsettled: the key stays, naming R. B takes the
// partition over and stores R's backfill again: the copy of b goes under the recorded nonce, and
// the mailbox holds it once.
func TestABackfillCopyStoredAgainUnderANonceSettlesWithItsRegistration(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	b := w.publish(t, backfillTopic, bus.Stream)
	s := w.source(t, p)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(p), ctx, transferRegistration(start, false))
	mailbox := mailboxOf(t, sid(p), ctx)
	id := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(notifications, b), backfillTopic), mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+id)
	w.advanceTo(t, a, aw, s-1)

	backfill(t, a, coreOf(t), aw, registration)
	if _, ok := w.nonceKeys(t, p)[id]; !ok {
		t.Fatalf("A stored R's backfill copy of b again with no nonce key for copy %s", id)
	}
	w.advanceTo(t, a, aw, s)
	if n, ok := w.nonceKeys(t, p)[id]; !ok || n.SettleSeq != registration.Seq {
		t.Fatalf("once A's checkpoint passes s at %d, the nonce key of R's backfill copy of b is %+v (present %t); want it kept, settled by R at %d", s, n, ok, registration.Seq)
	}

	bOwner, _, _ := w.acquire(t, 1, config(p, holderB))
	bw := writerOf(t, bOwner, 0)
	backfill(t, bOwner, coreOf(t), bw, registration)
	w.requireBackfillLog(t, mailbox, copyAt(notifications, b), native.MarkerRegistration)
}

// A copy or marker a rebuild in place stores again under a nonce settles past the rebuild, not with
// the source it names: a commit during the rebuild names the source the owner had reached, which
// the restore still owes. Partition 1's routed owner, on a storage connection that reconnects,
// applies a registration, copies s1 and commits it with a recovery point; ENVOY_MAILBOXES is
// snapshotted; the owner copies s2 and commits it, then copies s3. The stream is restored from the
// snapshot under a new identity, the role-service stand-in stores a foreign message under the id
// of s2's copy and one under the id of the rebuild's stream_replaced marker, and the owner recovers
// in place from that point. Its rebuild stores that marker and s2's copy again, each under a nonce
// whose key it creates, and a commit step then moves the checkpoint to s3: both keys stay, settled
// past s3. The owner stops there, and the owner that takes the partition over rebuilds both under
// their recorded nonces: the mailbox holds each once.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARebuiltCopyStoredAgainUnderANonceSettlesPastTheRebuildInPlace(t *testing.T) {
	r := startRestoreRig(t)
	clock := fixturePointClock(t)
	var logs logtest.Recorder
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.Logger = clock, slog.New(&logs)
		return cfg
	}, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	notifications := r.streamID(t, bus.Stream)
	point := awaitFixturePoint(t, r, clock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s2)
	items := r.mailboxItems(t, mailbox)
	raw := natsgo.Header(items[len(items)-1].Header).Get(jetstream.MsgIDHeader)
	id, ok := strings.CutPrefix(raw, native.FanoutMsgIDPrefix)
	if !ok || strings.Contains(id, ":") {
		t.Fatalf("s2's copy carries Nats-Msg-Id %q, want its raw copy id", raw)
	}
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s2: %v", err)
	}
	s3 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s3)
	const restored = "mailboxes-restored"
	link := r.restore(t, native.MailboxStream, snap, restored, "restore-mailboxes-1")
	gap := markerIDOf(t, native.FanoutMarker{Kind: native.GapKindStreamReplaced, MailboxSubject: mailbox, GapStreamID: restored, GapFirstSeq: link.RestoredThrough + 1})
	role := r.roleService(t, 1)
	r.roleCopy(t, role, raw)
	r.roleCopy(t, role, native.FanoutMsgIDPrefix+gap)
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
	}
	point.requireSelected(t, &logs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
	for {
		if _, ok := r.nonceKeys(t, 1)[id]; ok {
			break
		}
		done, err := o.owner.RebuildStep(ctx)
		if err != nil {
			t.Fatalf("a step of the rebuild in place: %v", err)
		}
		if done {
			t.Fatalf("the rebuild in place ended with no nonce key for s2's copy %s", id)
		}
	}
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("a commit step during the rebuild in place: %v", err)
	}
	if got, ok := r.checkpoint(t, 1); !ok || got.SourceSeq != s3 {
		t.Fatalf("after a commit step during the rebuild in place, partition 1's checkpoint is %+v (present %t), want s3's, %d", got, ok, s3)
	}
	for what, key := range map[string]string{"s2's rebuilt copy": id, "the rebuild's stream_replaced marker": gap} {
		if n, ok := r.nonceKeys(t, 1)[key]; !ok || n.SettleSeq <= s3 {
			t.Fatalf("once the checkpoint names s3 at %d during the rebuild in place, the nonce key of %s is %+v (present %t); want it kept, settled past s3", s3, what, n, ok)
		}
	}

	o.owner.Close()
	conn, proxy := r.rig.ConnectFanout(t, 1)
	b, err := scan.ActivateRouted(ctx, conn, routedConfig(holderB, r.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate partition 1 as %s after the owner stopped mid-rebuild: %v", holderB, err)
	}
	t.Cleanup(b.Close)
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(notifications, s2), copyAt(notifications, s3), native.MarkerRegistration, native.MarkerRebuildComplete)
}
