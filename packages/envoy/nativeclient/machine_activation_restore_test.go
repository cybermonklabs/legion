package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The activation point after a restore that made streamB with restored_through 10, for a
// registration captured under streamA, an identity before that restore. In history X the restore
// kept the marker of an earlier pair of the registration, at 5, and fan-out stores the marker of
// the pair in force, at 14, after streamB's rebuild_complete at 12. In history Y the restore kept
// the marker of the pair in force, so no marker of it need come above restored_through. The two
// give the library the same pair, captured triple, restored_through and floor; only the stored
// prefix (0, 10] tells them apart. Each case's merged view is served from its stored frames
// (restoredView), wherever the machine's reads start.

// earlierPair is the record sequence of the registration's pair before ENVOY_NOTIFICATIONS was
// restored and the registration landed again at registrationSeq.
const earlierPair = 3

// restoredView stands in for catch-up and the host over the merged view of the rig's context under
// streamB, a stream a restore made with restored_through through: frames is the view as fan-out
// stored it, in stored order.
type restoredView struct {
	r       *rig
	through uint64
	frames  []viewFrame
	// inForce, when set, is the registration in force each tail answer names; otherwise the one the
	// rig holds for the context.
	inForce *listenerwire.CatchupTailRegistration
	// reads is the cursor of each catch-up read, in order; shown is the mailbox sequence of each copy
	// the host was given, in order; log is each copy and gap the host was given, in order; written is
	// each position the context wrote.
	reads   []uint64
	shown   []uint64
	log     []string
	written []native.NativePosition
}

// viewFrame is one stored frame of the merged view: a copy of the sibling's mailbox, or a marker
// of the context's own. gapBefore says catch-up carries a read's retention gap on its frame.
type viewFrame struct {
	seq       uint64
	own       bool
	header    map[string][]string
	data      []byte
	gapBefore bool
}

// siblingAt is the sibling's copy of source seq, stored at seq.
func (r *rig) siblingAt(seq uint64) viewFrame {
	return viewFrame{seq: seq, header: copyHeader(r.t, r.siblingMailbox, streamB, seq), data: envelopeBody(r.t, seq)}
}

// markerAt is the marker, stored at seq, of the registration whose record is at registration.
func markerAt(seq, registration uint64) viewFrame {
	return viewFrame{seq: seq, own: true, header: registrationMarkerHeader(streamB, registration)}
}

// rebuildAt is streamB's rebuild_complete marker, stored at seq.
func rebuildAt(seq uint64) viewFrame {
	return viewFrame{seq: seq, own: true, header: rebuildMarkerHeader(streamB)}
}

// restoredView stores frames as the merged view under streamB, a stream a restore made with
// restored_through through, and tells the rig's checker each marker of the context's own mailbox
// among them, so the activation rule reads the stored stream wherever the machine's reads start.
func (r *rig) restoredView(through uint64, frames ...viewFrame) *restoredView {
	r.t.Helper()
	v := &restoredView{r: r, through: through, frames: frames}
	for _, f := range frames {
		if f.own {
			msg := v.frame(f, fmt.Sprintf("%032x", 0), 0)
			r.inv.stores(r.ctx, msg.header, msg.data)
		}
	}
	return v
}

// frame is the catch-up frame of request id of stored frame f, chained to last.
func (v *restoredView) frame(f viewFrame, id string, last uint64) message {
	r := v.r
	r.t.Helper()
	mailbox := r.siblingMailbox
	if f.own {
		mailbox = r.mailbox
	}
	h, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: f.seq, StoredAt: storedAt(f.seq), Headers: f.header},
		ReadStreamID: streamB,
		RequestID:    id,
		LastSequence: last,
		RetentionGap: f.gapBefore,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return message{header: h.Map(), data: f.data}
}

// run carries out effects, and the effects that follow, as catch-up and the host do: a catch-up
// read gets a frame of each stored frame above its cursor, of the context's own mailbox alone for
// a read from mailbox_seq, chained in stored order, then its answer at the view's tail; a tail
// check is answered at that tail with the registration in force and restored_through; the host
// applies each copy and gap; and each position write is confirmed.
func (v *restoredView) run(effects []nativeclient.Effect) {
	r := v.r
	r.t.Helper()
	for len(effects) > 0 {
		e := effects[0]
		effects = effects[1:]
		switch e := e.(type) {
		case nativeclient.SendCatchup:
			effects = append(effects, v.serve(e.Request)...)
		case nativeclient.SendTail:
			effects = append(effects, v.tail(e.Request.RequestID)...)
		case nativeclient.Deliver:
			v.shown = append(v.shown, e.Copy.MailboxSeq)
			v.log = append(v.log, fmt.Sprintf("copy %d", e.Copy.MailboxSeq))
			effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.ReportGap:
			v.log = append(v.log, fmt.Sprintf("gap %s %d", e.Gap.Kind, e.Gap.FirstSeq))
			effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.WritePosition:
			v.written = append(v.written, e.Position)
			effects = append(effects, r.written(e.Write)...)
		}
	}
}

func (v *restoredView) serve(req listenerwire.CatchupCatchupRequest) []nativeclient.Effect {
	r := v.r
	r.t.Helper()
	from := cursorOf(req)
	v.reads = append(v.reads, from)
	last := from
	var effects []nativeclient.Effect
	for _, f := range v.frames {
		if f.seq <= from || req.MailboxSeq != nil && !f.own {
			continue
		}
		effects = append(effects, r.live(v.frame(f, req.RequestID, last))...)
		last = f.seq
	}
	return append(effects, r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: req.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: v.tailSeq(), TailAt: r.now, LastFrameSeq: last},
	}})...)
}

func (v *restoredView) tail(id string) []nativeclient.Effect {
	r := v.r
	r.t.Helper()
	reg := r.registrationOf(r.ctx)
	if v.inForce != nil {
		reg = *v.inForce
	}
	through := v.through
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, RestoredThrough: &through, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: v.tailSeq(), TailAt: r.now, Registration: reg},
	}})
}

func (v *restoredView) tailSeq() uint64 {
	return v.frames[len(v.frames)-1].seq
}

// want requires the context activated at point, and the host shown exactly the copies of inView,
// in order, so each stored copy that inView leaves out reached the host not at all in this run.
func (v *restoredView) want(point uint64, inView ...uint64) {
	r := v.r
	r.t.Helper()
	if got, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || got != point {
		r.t.Fatalf("activation %d, %t; want the point %d (view %+v)", got, known, point, r.view())
	}
	if !slices.Equal(v.shown, inView) {
		r.t.Fatalf("the host was shown the copies %v; want %v", v.shown, inView)
	}
}

// historyX is X's merged view: the earlier pair's marker the restore kept at 5, the sibling's copy
// at 11, the rebuild_complete at 12, the sibling's copy at 13 (from a source fan-out applied before
// the registration landed again), the marker of the pair in force at 14 and the sibling's copy at 15.
func (r *rig) historyX() []viewFrame {
	return []viewFrame{markerAt(5, earlierPair), r.siblingAt(11), rebuildAt(12), r.siblingAt(13), markerAt(14, registrationSeq), r.siblingAt(15)}
}

// historyY is Y's merged view: the earlier pair's marker at 5 and the marker of the pair in force
// at 8, both kept, the sibling's copy at 11, the rebuild_complete at 12 and the sibling's copy at 13.
func (r *rig) historyY() []viewFrame {
	return []viewFrame{markerAt(5, earlierPair), markerAt(8, registrationSeq), r.siblingAt(11), rebuildAt(12), r.siblingAt(13)}
}

// X from a start with no record: the point is the marker of the pair in force at 14, the first
// stored above restored_through, not the rebuild_complete at 12, since the restore kept no marker of
// that pair. In view: the sibling's copies at 11 and 13. Out of view: the copy at 15. Catches: a
// rebuild_complete that activates whenever the registration was captured before the restore, so
// the copy at 13, in the view until 14, is dropped as not in the view.
func TestAContextWhoseRestoreKeptNoMarkerOfItsPairActivatesAtThatPairsMarkerAboveTheRebuild(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	v := r.restoredView(10, r.historyX()...)
	v.run(r.written(w.Write))
	v.want(14, 11, 13)
}

// Y from a start with no record: the restore kept the marker of the pair in force at 8, at or below
// restored_through, and no marker of that pair is stored above it before the rebuild_complete, so
// the first rebuild_complete above restored_through, at 12, is the point. In view: the sibling's
// copy at 11. Out of view: the copy at 13. Catches: a context that waits for a marker of its pair
// above restored_through, which Y never stores, and so takes the copy at 13 and every later one
// outside its view.
func TestAContextWhoseRestoreKeptItsPairsMarkerActivatesAtTheRebuildComplete(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	v := r.restoredView(10, r.historyY()...)
	v.run(r.written(w.Write))
	v.want(12, 11)
}

// A context whose point is not known restarts, or meets a found record of its own pair, at
// mailbox_seq m and read_seq 11, above restored_through 10, so the kept prefix (0, 10] lies below
// its cursor. It reads that prefix again: the copy at 11, at or below read_seq, which the host
// handled before, passes again as not in the view with no host call, and no position write lowers
// read_seq 11. X's point is the marker at 14: the host is shown the copy at 13, in the view, and
// not the copy at 15, out of it. Y's point is the rebuild_complete at 12: the host is shown no
// copy, the copy at 13 being out of the view. Catches: a read from read_seq 11 that never reads the
// prefix, so X activates at the rebuild_complete and drops the copy at 13, and Y never learns that
// the restore kept its pair's marker and waits past 12.
func TestAContextAboveRestoredThroughWithNoKnownPointReadsTheKeptPrefixAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		history    func(*rig) []viewFrame
		mailboxSeq uint64
		found      bool
		point      uint64
		inView     []uint64
	}{
		{name: "X restarted", history: (*rig).historyX, mailboxSeq: 5, point: 14, inView: []uint64{13}},
		{name: "Y restarted", history: (*rig).historyY, mailboxSeq: 8, point: 12},
		{name: "X found", history: (*rig).historyX, mailboxSeq: 5, found: true, point: 14, inView: []uint64{13}},
		{name: "Y found", history: (*rig).historyY, mailboxSeq: 8, found: true, point: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const readSeq = 11
			var r *rig
			var start func() []nativeclient.Effect
			if tc.found {
				var w nativeclient.WritePosition
				r, w = registeredBeforeTheRestore(t)
				found := *positionAt(r.ctx, tc.mailboxSeq, readSeq)
				found.MailboxStreamID = streamB
				start = func() []nativeclient.Effect {
					return r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found})
				}
			} else {
				r = newRig(t, func(cc *nativeclient.ContextConfig) {
					withPosition(tc.mailboxSeq, readSeq)(cc)
					cc.Position.MailboxStreamID = streamB
				})
				start = func() []nativeclient.Effect { return r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}) }
			}
			v := r.restoredView(10, tc.history(r)...)
			v.run(start())
			v.want(tc.point, tc.inView...)
			for _, p := range v.written {
				if p.ReadSeq < readSeq {
					t.Fatalf("the context wrote %+v, read_seq below the %d it held", p, readSeq)
				}
			}
		})
	}
}

// A context whose point is not known restarts, or meets a found record of its own pair, at read_seq
// 11 under streamB, and its registration was captured under streamB, so it committed after the
// restore and fan-out stores its marker above restored_through 10. The kept prefix can hold no marker
// of it, so its one read goes on from read_seq 11, and X's point is the marker at 14. Catches: a tail
// answer whose triple the restarted context does not take, and a found record that drops the capture
// the context's commit gave, each of which reads the whole view again from 0.
func TestAContextCapturedUnderTheRestoredStreamReadsOnFromItsCursor(t *testing.T) {
	t.Parallel()
	const mailboxSeq, readSeq = 5, 11
	for _, found := range []bool{false, true} {
		t.Run(fmt.Sprintf("found=%t", found), func(t *testing.T) {
			t.Parallel()
			var r *rig
			var v *restoredView
			if found {
				var tail string
				var w nativeclient.WritePosition
				r, tail, w = startedWithNoRecord(t, false)
				v = r.restoredView(10, r.historyX()...)
				none[nativeclient.SendCatchup](t, v.tail(tail))
				record := *positionAt(r.ctx, mailboxSeq, readSeq)
				record.MailboxStreamID = streamB
				v.run(r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: record}))
			} else {
				r = newRig(t, func(cc *nativeclient.ContextConfig) {
					withPosition(mailboxSeq, readSeq)(cc)
					cc.Position.MailboxStreamID = streamB
				})
				r.registrations[r.ctx] = tailRegistrationOf(native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, streamB, r.now)
				v = r.restoredView(10, r.historyX()...)
				v.run(r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
			}
			v.want(14, 13)
			if want := []uint64{readSeq}; !slices.Equal(v.reads, want) {
				t.Fatalf("the context's reads started from %v; want %v", v.reads, want)
			}
		})
	}
}

// Y with fan-out's rebuild storing the kept marker of the pair in force again at 11, before the
// rebuild_complete at 12: that marker is the first of the pair stored above restored_through, so it
// is the point whether or not the restore kept another. In view: the sibling's copy at 7. Out of
// view: the copy at 13. Catches: a marker of the pair in force that activates only where the restore
// kept none, so the point moves to 12.
func TestAMarkerOfThePairInForceTheRebuildStoresAgainBeforeTheRebuildCompleteIsThePoint(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	v := r.restoredView(10, markerAt(5, registrationSeq), r.siblingAt(7), markerAt(11, registrationSeq), rebuildAt(12), r.siblingAt(13))
	v.run(r.written(w.Write))
	v.want(11, 7)
}

// Y with a marker of the pair in force stored again at 14, after the rebuild_complete at 12 fixed
// the point: a marker stored after the point does not move it. In view: the sibling's copy at 7.
// Out of view: the copies at 13 and 15. Catches: a point taken from the first marker of the pair
// above restored_through wherever it is stored, so the context waits past 12 and takes the copy at
// 13, or moves its point to 14.
func TestAMarkerOfThePairInForceStoredAgainAfterThePointDoesNotMoveIt(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	v := r.restoredView(10, markerAt(5, registrationSeq), r.siblingAt(7), rebuildAt(12), r.siblingAt(13), markerAt(14, registrationSeq), r.siblingAt(15))
	v.run(r.written(w.Write))
	v.want(12, 7)
}

// The registration in force changes to pair 6, also captured under streamA, whose marker the
// restore kept at 3: that marker starts the pair check, the context takes pair 6 and reads the view
// again from 0, where the kept marker of pair 6 lets the first rebuild_complete above
// restored_through, at 12, be the point. In view: the sibling's copy at 7. Out of view: the copy at
// 13. Catches: a pair change whose new pair never learns the marker the restore kept of it, so it
// waits past 12 and takes the copy at 13.
func TestAPairChangeToAPairWhoseMarkerTheRestoreKeptActivatesAtTheRebuildComplete(t *testing.T) {
	t.Parallel()
	const changed = 6
	r, w := registeredBeforeTheRestore(t)
	q := tailRegistrationOf(native.ContextRetirementPair{Seq: changed, Stream: registrationStream}, streamA, r.now)
	v := r.restoredView(10, markerAt(3, changed), r.siblingAt(7), rebuildAt(12), r.siblingAt(13))
	v.inForce = &q
	v.run(r.written(w.Write))
	if got := r.view().RegistrationSeq; got != changed {
		t.Fatalf("the position holds pair %d; want the pair %d the pair check named", got, changed)
	}
	v.want(12, 7)
}

// A restart at (5, 11) above restored_through 10 reads X's kept prefix again, and its copy at 11,
// at or below read_seq, is the read's first copy above accounted_seq 3, so catch-up carries the
// read's retention gap on it. The copy passes again with no host call, and the gap goes to the host
// in its place, before the copy at 13. Catches: a reread that drops the gap with the copy below
// read_seq, so the read's retention gap is never shown.
func TestAReadOfTheKeptPrefixAgainShowsTheRetentionGapItsCopyCarries(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(5, 11)(cc)
		cc.Position.MailboxStreamID = streamB
		cc.Position.AccountedSeq = 3
	})
	frames := r.historyX()
	frames[1].gapBefore = true
	v := r.restoredView(10, frames...)
	v.run(r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
	v.want(14, 13)
	if want := []string{"gap retention 11", "copy 13"}; !slices.Equal(v.log, want) {
		t.Fatalf("the host was shown %q; want %q", v.log, want)
	}
}
