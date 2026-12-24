//go:build natslive

package router_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A partition takeover deletes a version of the crashed owner's mailbox fence only after it read
// that version at ENVOY_MAILBOXES' leader and the stream's identity there, each since the fence's
// last write: replica B takes partition 1 over from replica A, which left an older mailbox-fence
// version below its newest, so B deletes that leftover before its store, and the newest, which its
// store replaced, only once its first copy is answered (store.Owner.CleanUpFence). Each state value
// B takes comes from an answer that carried the partition's checkpoint at the witnessed revision,
// the sequence at which B's rewrite of the checkpoint was stored.
func TestATakeoversFenceDeletesFollowTheirReadsAndItsStateItsCheckpointProof(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	takeover := w.takeoverOverMailboxLeftover(t)
	if deleted := fanouttest.RequireMailboxFenceDeletesAfterTheirReads(t, takeover.window, 1); !slices.Equal(deleted, []uint64{takeover.leftover}) {
		t.Fatalf("the takeover deleted the mailbox-fence versions at %v before its first copy, want the leftover at %d alone", deleted, takeover.leftover)
	}
	if deleted := fanouttest.RequireMailboxFenceDeletesAfterTheirReads(t, takeover.through, 1); !slices.Equal(deleted, []uint64{takeover.leftover, takeover.newest}) {
		t.Fatalf("the takeover and its cleanup deleted the mailbox-fence versions at %v, want the leftover at %d and then the replaced newest at %d", deleted, takeover.leftover, takeover.newest)
	}
	fanouttest.RequireReplacedDeletedAfterTheFirstCopy(t, takeover.through, takeover.window, takeover.newest)
	fanouttest.RequireStateFromTheWitnessedCheckpoint(t, takeover.window, 1)
}

// mailboxLeftoverTakeover is replica B's takeover of partition 1 from a crashed replica A that
// left an older mailbox-fence version below its newest: the requests B sent from its liveness round
// that found the partition's key gone to its copy of the source A left uncopied (window), and on to
// the end of its cleanup (through), and the sequences of A's two mailbox-fence versions.
type mailboxLeftoverTakeover struct {
	window, through  []fanouttest.Exchange
	leftover, newest uint64
}

// takeoverOverMailboxLeftover has replica R run the router and replica C own partition 0 of w, a
// world of two partitions, and replica A's arm own partition 1; A crashes right after a renewal of
// its liveness, a direct message to a session of partition 1 is stored, and A's mailbox fence is
// given a version above its newest, as a refresh that stopped before deleting the version it
// replaced leaves it. Replica B's arm, its storage connection traced, takes partition 1 over once
// its key has aged out, copies the message, which R routes to it, and deletes A's newest version,
// which its store replaced.
func (w *world) takeoverOverMailboxLeftover(t *testing.T) mailboxLeftoverTakeover {
	t.Helper()
	sid := w.sessionIn(t, "ses_takeover", 1)
	w.register(t, sid, ctxN(1), alpha)
	w.startRouter(t, 2, w.config("replica-r"))
	w.startOwners(t, 2, w.config("replica-c"), 0)
	for _, slot := range []uint32{listenerwire.RouterSlot, 0} {
		testwait.Until(t, fmt.Sprintf("slot %d's liveness", slot), func() (string, bool) {
			msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(slot)))
			return string(msg.Data), err == nil
		})
	}
	armA, a := w.startArm(t, 0, w.config("replica-a"))
	testwait.Until(t, "replica A to own partition 1 alone", func() (string, bool) {
		owned := armA.Owned()
		return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), !armA.Routing() && slices.Equal(owned, []uint32{1})
	})
	w.awaitMarker(t, sid, ctxN(1))
	fanouttest.AwaitRenewal(t, w.ops, 1)
	a.crash(t)
	src := w.directMail(t, sid)
	leftover, newest := fanouttest.StoreLeftover(t, w.ops.Leader(native.MailboxStream), w.ops.JetStream(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(1))

	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	w.startArmOn(t, conn, proxy, w.config("replica-b"))
	w.awaitCopies(t, "after replica B's takeover", sid, ctxN(1), src)
	fanouttest.AwaitNewVersionAlone(t, w.ops.Leader(native.MailboxStream), native.MailboxFenceSubject(1), newest)
	exchanges := trace.Exchanges()
	window := fanouttest.TakeoverWindow(t, exchanges, 1, mailboxOf(t, sid, ctxN(1)), src)
	start := slices.IndexFunc(exchanges, func(e fanouttest.Exchange) bool { return e.Wrote == window[0].Wrote && e.Subject == window[0].Subject })
	return mailboxLeftoverTakeover{
		window:   window,
		through:  exchanges[start:],
		leftover: leftover,
		newest:   newest,
	}
}
