//go:build natslive

package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// libs-v-merged-view-go, restore activation case 1, on the real catch-up service, whose tail answer
// names restored_through from the stream's recovery record: O registered before the restore, and
// the restore kept its registration marker below restored_through. After O's merged read of the
// restored stream, a copy of O's own mailbox stored above restored_through before O's marker comes
// again reaches the host through a merged read the session asks for once the copy is stored; O then
// activates at the marker fan-out's rebuild stores again above restored_through, before the
// rebuild_complete, and takes a further copy live. Catches: a library that activates at any
// registration marker, which activates O at its kept marker and takes that copy as a live frame,
// and one that activates at the rebuild_complete.
func TestLibsVMergedViewRestoreActivationCase1OHandlesNoLiveCopyBeforeTheMarkerStoredAgainAboveRestoredThrough(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	kept := r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
	run := startAndRestore(t, r)
	rebuilt := r.store(2)
	run.answered(t, r, rebuilt)
	identity, through := run.recovery.StreamID, run.recovery.RestoredThrough
	if marker := storedHeaderAt(t, r, kept).Get(native.HeaderMarker); marker != native.MarkerRegistration || kept >= through || rebuilt <= through {
		t.Fatalf("restore fixture: O's kept marker %d holds %q, rebuilt copy %d, restored_through %d", kept, marker, rebuilt, through)
	}
	r.hostShown(1, "gap "+native.GapKindStreamReplaced+" "+identity, "gap "+native.GapKindRetention+" "+identity, copyLine(run.handled, 1), copyLine(rebuilt, 2))
	r.awaitView(run.s, "O's merged read of the restored stream ended", func(v nativeclient.ContextView) bool {
		return v.MailboxStreamID == identity && v.ReadSeq >= rebuilt && !v.Reading
	})
	r.readsEnded()
	readSubject := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	readsBefore := len(run.tap.requestsSent(t, readSubject))
	calls := len(r.host.calls.all())
	before := r.store(3)
	r.hostShown(calls, copyLine(before, 3))
	r.awaitView(run.s, "the copy before the marker stored again handled", func(v nativeclient.ContextView) bool {
		return v.MailboxSeq == before && !v.Reading
	})
	reads := run.tap.requestsSent(t, readSubject)[readsBefore:]
	if len(reads) == 0 || reads[0].ReadSeq == nil || *reads[0].ReadSeq != rebuilt || reads[0].MailboxStreamID != identity {
		t.Fatalf("O took copy %d, stored above restored_through %d before its marker came again, as a live frame: it sent the reads %q after the copy, want a merged read from read_seq %d under %s first", before, through, requestLines(reads), rebuilt, identity)
	}
	point := storeRestoreMarker(t, r, r.registration)
	rebuild := storeRebuildComplete(t, r, run.recovery)
	r.awaitView(run.s, "the merged read past the rebuild_complete ended", func(v nativeclient.ContextView) bool {
		return v.ReadSeq >= rebuild && !v.Reading
	})
	assertLiveAfterRestore(t, r, run.s, run.tap, point, newPublication(4))
}

// libs-v-merged-view-go, restore activation case 2, on the real catch-up service: the restore came
// before fan-out applied N's registration, so N's registration marker is stored above
// restored_through, and N's mailbox holds no stream_replaced and no rebuild_complete. N reads the
// restored stream through its merged view, activates at that marker, and takes a further copy live.
// Catches: a library that activates only at a rebuild_complete, which never activates N and asks
// catch-up for a merged read for the further copy.
func TestLibsVMergedViewRestoreActivationCase2NActivatesAtItsMarkerStoredAboveRestoredThrough(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	run := startAndRestore(t, r)
	marker := r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
	run.answered(t, r, marker)
	identity, through := run.recovery.StreamID, run.recovery.RestoredThrough
	if marker <= through {
		t.Fatalf("restore fixture: N's registration marker %d, restored_through %d", marker, through)
	}
	for seq := uint64(1); seq <= marker; seq++ {
		if h := storedHeaderAt(t, r, seq); h.Get(native.HeaderMarker) == native.MarkerRebuildComplete || h.Get(native.HeaderGapKind) == native.GapKindStreamReplaced {
			t.Fatalf("restore fixture: N's mailbox holds %v at %d", h, seq)
		}
	}
	r.hostShown(1, "gap "+native.GapKindStreamReplaced+" "+identity, "gap "+native.GapKindRetention+" "+identity, copyLine(run.handled, 1))
	r.awaitView(run.s, "N's merged read past its marker ended", func(v nativeclient.ContextView) bool {
		return v.MailboxStreamID == identity && v.ReadSeq >= marker && !v.Reading
	})
	assertLiveAfterRestore(t, r, run.s, run.tap, marker, newPublication(2))
}

// libs-v-merged-view-go, restore activation case 3, on the real catch-up service: the snapshot lost
// N's registration marker, and the rebuild stores it again above restored_through after the copies
// of earlier sources it stores in N's sibling mailbox of the session, which N's merged view owes.
// The snapshot keeps the marker of N's earlier registration below restored_through. N reads the
// restored stream and those sibling copies through its merged view, activates at the re-stored
// marker, and from then on takes no copy of the sibling mailbox: the rebuild's later sibling copy
// reaches no host, the rebuild_complete that follows changes nothing, and a further copy of N's own
// is taken live. Catches: a library that activates at any marker, which activates N at the earlier
// registration's kept marker and never hands the host the sibling copies, and one that activates
// only at a rebuild_complete, which leaves N reading its merged view past its marker.
func TestLibsVMergedViewRestoreActivationCase3NReadsTheSiblingCopiesThenActivatesAtItsMarkerTheRebuildStoresAgain(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	earlier := r.recordRegistration(r.ctx, liveToken)
	r.position()
	kept := r.writer.RegistrationMarker(liveSession, r.ctx, earlier)
	lost := r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
	run := startAndRestore(t, r, lost)
	sibling := contextOf(t, "DOCS", "INFRA")
	owed := []uint64{r.copyIn(sibling, newPublication(2), ""), r.copyIn(sibling, newPublication(3), "")}
	marker := r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
	run.answered(t, r, marker)
	identity, through := run.recovery.StreamID, run.recovery.RestoredThrough
	if h := storedHeaderAt(t, r, kept); h.Get(native.HeaderMarker) != native.MarkerRegistration || kept >= through || lost >= through || owed[0] <= through || owed[1] >= marker {
		t.Fatalf("restore fixture: earlier marker %d holds %v, lost marker %d, sibling copies %d, re-stored marker %d, restored_through %d", kept, h, lost, owed, marker, through)
	}
	if _, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, lost); err == nil {
		t.Fatalf("restore fixture: the restored stream holds N's lost marker at %d", lost)
	}
	r.awaitView(run.s, "N's merged read past its re-stored marker ended", func(v nativeclient.ContextView) bool {
		return v.MailboxStreamID == identity && v.ReadSeq >= marker && !v.Reading
	})
	want := []string{"gap " + native.GapKindStreamReplaced + " " + identity, "gap " + native.GapKindRetention + " " + identity,
		copyLine(run.handled, 1), copyLine(owed[0], 2), copyLine(owed[1], 3)}
	if got := shown(r.host.calls.all()[1:]); !slices.Equal(got, want) {
		t.Fatalf("by its re-stored marker %d N's merged read showed the host %q, want %q: the sibling copies stored before the marker", marker, got, want)
	}
	if got, known := nativeclient.SessionActivationPoint(run.s, r.ctx); !known || got != marker {
		t.Fatalf("N's activation (%d,%t) once its read passed the re-stored marker, want the marker %d", got, known, marker)
	}
	r.copyIn(sibling, newPublication(4), "")
	point := storeRebuildComplete(t, r, run.recovery)
	r.awaitView(run.s, "the rebuild_complete passed", func(v nativeclient.ContextView) bool { return v.ReadSeq >= point && !v.Reading })
	if got := shown(r.host.calls.all()[1:]); !slices.Equal(got, want) {
		t.Fatalf("after N activated at %d the host was shown %q, want nothing beyond %q: no sibling copy after the activation point", marker, got, want)
	}
	assertLiveAfterRestore(t, r, run.s, run.tap, marker, newPublication(5))
}

// libs-v-merged-view-go, restore activation case 3b, on the real catch-up service: a marker that
// comes late. L's position names the pair in force, as after a registration that catch-up answered
// with it. After the restore, fan-out's rebuild stored the marker of L's earlier pair above
// restored_through and then a rebuild_complete; after them come a copy of L's sibling mailbox,
// which L's merged view owes, and the marker of L's pair in force, as when L's registration lands
// again at a new pair after a later restore of ENVOY_NOTIFICATIONS. In the first run the earlier
// pair's marker has left by its TTL; in the second it still stands, and its pair check names the
// pair in force. In both, the host is shown the owed sibling copy, L activates at the marker of its
// pair in force and at nothing before it, and takes a further copy live. Catches: a library that
// activates at the first rebuild_complete above restored_through with no marker of its pair before
// it, which never shows the host the sibling copy, and one that takes a marker of any pair above
// restored_through, which loses that copy in the second run.
func TestLibsVMergedViewRestoreActivationCase3bLActivatesAtTheLateMarkerOfItsPairInForce(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{true, false} {
		t.Run(fmt.Sprintf("earlier marker gone %t", gone), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			earlier := r.recordRegistration(r.ctx, liveToken)
			r.position()
			run := startAndRestore(t, r)
			earlierAgain := storeRestoreMarker(t, r, earlier)
			storeRebuildComplete(t, r, run.recovery)
			owed := r.copyIn(contextOf(t, "DOCS", "INFRA"), newPublication(2), "")
			marker := r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
			if gone {
				stream, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.DeleteMsg(testwait.Context(t), earlierAgain); err != nil {
					t.Fatalf("delete the earlier pair's marker at %d: %v", earlierAgain, err)
				}
			}
			run.answered(t, r, marker)
			identity, through := run.recovery.StreamID, run.recovery.RestoredThrough
			if earlierAgain <= through || owed <= earlierAgain || marker <= owed {
				t.Fatalf("restore fixture: earlier pair's marker %d, sibling copy %d, marker in force %d, restored_through %d", earlierAgain, owed, marker, through)
			}
			r.awaitView(run.s, "L's merged read past its marker ended", func(v nativeclient.ContextView) bool {
				return v.MailboxStreamID == identity && v.ReadSeq >= marker && !v.Reading
			})
			want := []string{"gap " + native.GapKindStreamReplaced + " " + identity, "gap " + native.GapKindRetention + " " + identity,
				copyLine(run.handled, 1), copyLine(owed, 2)}
			if got := shown(r.host.calls.all()[1:]); !slices.Equal(got, want) {
				t.Fatalf("by its marker %d L's merged read showed the host %q, want %q: the sibling copy stored after the rebuild_complete", marker, got, want)
			}
			assertLiveAfterRestore(t, r, run.s, run.tap, marker, newPublication(3))
		})
	}
}

// restoreRun is a session of the rig's context, through a proxy and with its connections tapped,
// that handled the context's copy 1 (handled) under ENVOY_MAILBOXES' old identity, and the restore
// of that stream under it: recovery is the restore's record, and hold the proxy's hold of the
// session's tail requests from tailsBefore on.
type restoreRun struct {
	s           *nativeclient.Session
	tap         *wireTap
	handled     uint64
	recovery    listenerwire.CatchupRecoveryRecord
	hold        *testnats.Withheld
	tailSubject string
	tailsBefore int
}

// startAndRestore stores the context's copy 1 and starts a session that handles it. Once the
// session's reads end, the messages of ENVOY_MAILBOXES at lost are deleted, ENVOY_MAILBOXES is
// snapshotted and restored from that snapshot under a new identity, whose recovery record names the
// snapshot's last sequence as restored_through. The proxy holds the tail request the first frame
// under the new identity starts.
func startAndRestore(t *testing.T, r *liveRig, lost ...uint64) restoreRun {
	t.Helper()
	oldIdentity := r.writer.MailboxIdentity()
	run := restoreRun{tap: newWireTap(), handled: r.store(1), tailSubject: serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	run.s = r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), run.tap.on)
	r.hostShown(0, copyLine(run.handled, 1))
	r.awaitView(run.s, "copy 1 handled under the old identity", func(v nativeclient.ContextView) bool {
		return v.MailboxStreamID == oldIdentity && v.MailboxSeq == run.handled && !v.Reading
	})
	r.readsEnded()
	if len(lost) > 0 {
		stream, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
		if err != nil {
			t.Fatal(err)
		}
		for _, seq := range lost {
			if err := stream.DeleteMsg(testwait.Context(t), seq); err != nil {
				t.Fatalf("delete the message at %d of %s: %v", seq, native.MailboxStream, err)
			}
		}
	}
	through := r.writer.MailboxTail()
	snap := r.snapshot(native.MailboxStream)
	run.tailsBefore = len(sentOn(run.tap.carried.all(), run.tailSubject))
	run.hold = proxy.Withhold(run.tailSubject, "")
	t.Cleanup(run.hold.Release)
	r.restore(native.MailboxStream, snap)
	run.recovery = listenerwire.CatchupRecoveryRecord{RecoveryID: id.New(), PreviousStreamID: oldIdentity, StreamID: id.New(), RestoredThrough: through}
	r.writer.RestoreMailboxes(run.recovery)
	return run
}

// answered waits until the proxy holds the tail request the first frame under the new identity
// started, sends it on, and fails t unless the service's answer, as the session's connection
// carried it, names the new identity at tail with the recovery record's restored_through.
func (run restoreRun) answered(t *testing.T, r *liveRig, tail uint64) {
	t.Helper()
	testwait.Receive(t, "the new identity's tail request", run.hold.Held())
	run.hold.Release()
	_, _, prefix := r.subjects()
	got := r.tailResult(run.tap, run.tailSubject, prefix, run.tailsBefore)
	if got.MailboxStreamID != run.recovery.StreamID || got.TailSeq != tail || got.RestoredThrough == nil || *got.RestoredThrough != run.recovery.RestoredThrough {
		t.Fatalf("tail on the real wire %+v, want new identity %s at %d with restored_through %d", got, run.recovery.StreamID, tail, run.recovery.RestoredThrough)
	}
}

// storeRebuildComplete stores in the context's mailbox the rebuild_complete marker fan-out writes
// once its rebuild passed the boundary of recovery, with the header native.BuildFanoutMarkerHeader
// builds less its mailbox fence, which no fan-out runs here to hold (catchuptest.Writer.SessionCopy),
// and returns the sequence the stream stored it at.
func storeRebuildComplete(t *testing.T, r *liveRig, recovery listenerwire.CatchupRecoveryRecord) uint64 {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind: native.MarkerRebuildComplete, MailboxSubject: r.mailbox, MailboxStreamID: recovery.StreamID, RecoveryID: recovery.RecoveryID,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := nats.Header(header.Map())
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	ack, err := r.operator.PublishMsg(testwait.Context(t), &nats.Msg{Subject: r.mailbox, Header: h})
	if err != nil || ack.Duplicate {
		t.Fatalf("store the rebuild_complete marker: %+v, %v", ack, err)
	}
	return ack.Sequence
}

// storedHeaderAt is the header of the message ENVOY_MAILBOXES stores at seq.
func storedHeaderAt(t *testing.T, r *liveRig, seq uint64) nats.Header {
	t.Helper()
	item, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatalf("the message at %d of %s: %v", seq, native.MailboxStream, err)
	}
	return nats.Header(item.Header)
}
