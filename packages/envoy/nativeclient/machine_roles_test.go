package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The role adapter's tests: each case of libs-v-role-retention (committed role position 10 unless
// a case says otherwise) and case 6 of libs-v-frame-identity, driven through the role rig's
// role-service and host stand-ins.

// retryThenCommit plays the receipt half of cases 1 and 2 on receipt s of 30: the role service
// answers it with a retry, live copy 40 arrives and is handled while 30 is pending, the same
// receipt of 30 goes again after the retry's interval, and the service commits 30 and then 40.
func (r *roleRig) retryThenCommit(s nativeclient.SendReceipt) {
	r.t.Helper()
	effects := r.answer(s, retry(30, 1500))
	none[nativeclient.SendReceipt](r.t, effects)
	at := r.armedAt(effects, nativeclient.TimerReceipt)
	if !at.Equal(r.now.Add(1500 * time.Millisecond)) {
		r.t.Fatalf("the retry is armed at %s, want after its retry_after_ms", at)
	}
	r.handled40()
	again := r.wantReceipt(r.fireRole(nativeclient.TimerReceipt, at), 30)
	if again.Attempt == s.Attempt {
		r.t.Fatalf("the resend %+v reuses attempt %d", again, s.Attempt)
	}
	r.commit30Then40(again, 30)
}

// handled40 sends live copy 40, whose predecessor is 30, while receipt 30 is pending: the host
// handles it and its receipt waits behind 30's.
func (r *roleRig) handled40() {
	r.t.Helper()
	effects := r.push(roleCopy(40, 30))
	if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{40}) {
		r.t.Fatalf("delivered %v, want copy 40", got)
	}
	none[nativeclient.SendReceipt](r.t, effects)
	if v := r.roleView(); v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) {
		r.t.Fatalf("role view %+v, want receipt 30 pending and 40 queued behind it", v)
	}
}

// commit30Then40 answers receipt s of 30 with success at position30, which completes it and
// releases receipt 40, and then commits 40.
func (r *roleRig) commit30Then40(s nativeclient.SendReceipt, position30 uint64) {
	r.t.Helper()
	s40 := r.wantReceipt(r.answer(s, success(30, position30)), 40)
	none[nativeclient.SendReceipt](r.t, r.answer(s40, success(40, 40)))
	if v := r.roleView(); v.Committed != 40 || v.Pending != 0 || len(v.Queued) != 0 {
		r.t.Fatalf("role view %+v, want receipts 30 and 40 complete at position 40", v)
	}
}

// noRecordNames requires that no receipt the context sent, and no copy it gave the host, names
// any of seqs.
func (r *roleRig) noRecordNames(effects []nativeclient.Effect, seqs ...uint64) {
	r.t.Helper()
	if got := receiptsNaming(effects, seqs...); len(got) != 0 {
		r.t.Fatalf("receipts %+v name a gap or a descriptor among %v", got, seqs)
	}
	for _, seq := range r.deliveredSeqs(effects) {
		if slices.Contains(seqs, seq) {
			r.t.Fatalf("copy %d went to the host as a handled message", seq)
		}
	}
}

func hasCount(effects []nativeclient.Effect, reason string) bool {
	return slices.Contains(counts(effects), reason)
}

// libs-v-role-retention case 1: copy 30 carries predecessor 20, which the mailbox no longer holds,
// and the role read it starts answers with an expired gap for 20. The host is shown the gap for 20
// before copy 30, as a gap, and nothing names 20 as handled; the first receipt of 30 is answered
// with a retry, copy 40 is handled meanwhile, and 30 goes again before 40. The bugs it catches are
// a client that delivers 30 past an unread gap, one that reports the gap as a handled message, one
// that drops the pending receipt after a retry, and one that sends receipt 40 while 30 is pending.
func TestRoleRetentionCase1AnExpiredGapOfARoleReadGoesBeforeTheCopyAboveIt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.items = []stored{roleCopy(30, 20)}
	r.readGaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}

	effects := r.push(roleCopy(30, 20))
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Request.Position != 10 {
		t.Fatalf("role read %+v, want the mailbox from its committed position 10", read.Request)
	}
	r.wantShown("gap expired 20", "copy 30")
	gap := one[nativeclient.ReportGap](t, effects).Gap
	if want, _ := native.GapDigest(r.subject, streamA, 20); gap.RoleGap.Digest != want || gap.MailboxSubject != r.subject {
		t.Fatalf("gap %+v %+v, want the scalar gap digest of 20 under %s", gap, gap.RoleGap, streamA)
	}
	s := r.wantReceipt(effects, 30)
	r.retryThenCommit(s)
	r.wantShown("gap expired 20", "copy 30", "copy 40")
	r.noRecordNames(effects, 20)
}

// libs-v-role-retention case 2: the role service sends 20's gap as a live role frame ahead of copy
// 30, once each as expired, lost and retention; in the expired run a role read then reports a
// retention gap for the same 20. The host is shown one gap for 20, of the kind sent first, before
// 30, and the later report of 20 under another kind answers already_applied, since the gap digest
// has no kind in it. Receipts then go as in case 1. The bugs it catches are a client that keys a
// gap with its kind and shows 20 twice, and the receipt bugs of case 1.
func TestRoleRetentionCase2ALiveGapFrameOf20GoesBefore30UnderOneDigestForEveryKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{native.GapKindExpired, native.GapKindLost, native.GapKindRetention} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.connect()
			gap20 := roleGap(20, 10, kind, 20)
			r.items = []stored{gap20, roleCopy(30, 20)}
			effects := r.push(gap20)
			r.wantShown("gap " + kind + " 20")

			var s nativeclient.SendReceipt
			if kind == native.GapKindExpired {
				r.readGaps = []native.FrameGap{scalarGap(native.GapKindRetention, 20)}
				reconnect, tail := r.reconnect()
				effects = append(effects, reconnect...)
				read := r.tailed(tail, streamA)
				effects = append(effects, read...)
				if !slices.Contains(r.rec.repeats, "gap retention 20") {
					t.Fatalf("the read's retention gap for 20 was not answered already_applied: %q", r.rec.repeats)
				}
				s = r.wantReceipt(read, 30)
			} else {
				push := r.push(roleCopy(30, 20))
				effects = append(effects, push...)
				s = r.wantReceipt(push, 30)
			}
			r.wantShown("gap "+kind+" 20", "copy 30")
			r.retryThenCommit(s)
			r.noRecordNames(effects, 20)
		})
	}
}

// libs-v-role-retention case 3: the role service commits receipt 30 but its answer is lost while
// the connection stays up, so only the receipt's timeout starts recovery: a lease read naming this
// session at the same pair sends the same receipt again, and the same-pair duplicate's success,
// decoded by the contracts' canonical decoder, completes it, at position 30 and, in the variant,
// at position 40, above the receipt's sequence, with receipt 40 then completing at 40. A lease
// read that times out starts the same recovery again. The bugs it catches are a client that
// recovers only on a reconnect, one that completes a success only when its position equals the
// receipt's sequence, and one that sends receipt 40 while 30 is pending.
func TestRoleRetentionCase3OnlyTheReceiptTimeoutStartsRecoveryOnALiveConnection(t *testing.T) {
	t.Parallel()
	// lost leaves receipt 30's answer lost with 40 queued, and returns the lease read the
	// receipt's timeout sends.
	lost := func(t *testing.T) (*roleRig, nativeclient.SendReceipt, nativeclient.ReadLease) {
		r := newRoleRig(t, 10)
		r.connect()
		r.items = []stored{roleCopy(30, 10), roleCopy(40, 30)}
		effects := r.push(roleCopy(30, 10))
		s := r.wantReceipt(effects, 30)
		deadline := r.armedAt(effects, nativeclient.TimerReceipt)
		if !deadline.Equal(r.now.Add(nativeclient.DefaultRoleAnswer)) {
			t.Fatalf("receipt deadline %s, want Periods.RoleAnswer after the send", deadline)
		}
		r.handled40()
		effects = r.fireRole(nativeclient.TimerReceipt, deadline)
		none[nativeclient.SendReceipt](t, effects)
		return r, s, one[nativeclient.ReadLease](t, effects)
	}
	t.Run("the same-pair duplicate at position 30", func(t *testing.T) {
		t.Parallel()
		r, s, rd := lost(t)
		again := r.wantReceipt(r.lease(rd, session, 1, 7), 30)
		if again.Attempt == s.Attempt {
			t.Fatalf("the resend %+v reuses attempt %d", again, s.Attempt)
		}
		r.commit30Then40(again, 30)
	})
	t.Run("the position already at 40", func(t *testing.T) {
		t.Parallel()
		r, _, rd := lost(t)
		again := r.wantReceipt(r.lease(rd, session, 1, 7), 30)
		effects := r.answer(again, success(30, 40))
		if v := r.roleView(); v.Committed != 40 || v.Pending != 40 {
			t.Fatalf("role view %+v, want receipt 30 complete at position 40 and receipt 40 sent", v)
		}
		s40 := r.wantReceipt(effects, 40)
		none[nativeclient.SendReceipt](t, r.answer(s40, success(40, 40)))
		if v := r.roleView(); v.Committed != 40 || v.Pending != 0 || len(v.Queued) != 0 {
			t.Fatalf("role view %+v, want both receipts complete at 40", v)
		}
	})
	t.Run("a lease read that times out", func(t *testing.T) {
		t.Parallel()
		r, _, rd := lost(t)
		effects := r.fireRole(nativeclient.TimerLease, r.now.Add(nativeclient.DefaultRoleAnswer))
		rd2 := one[nativeclient.ReadLease](t, effects)
		if rd2.Attempt == rd.Attempt {
			t.Fatalf("the second lease read %+v reuses attempt %d", rd2, rd.Attempt)
		}
		effects = r.lease(rd, session, 1, 7)
		wantCounts(t, effects, nativeclient.CountStaleAnswer)
		none[nativeclient.SendReceipt](t, effects)
		r.commit30Then40(r.wantReceipt(r.lease(rd2, session, 1, 7), 30), 30)
	})
}

// libs-v-role-retention case 4: the connection drops while receipt 30 is pending, with 40 queued;
// after the reconnect a lease read names the same holder and pair, the same receipt of 30 goes
// again, and 30 and 40 then commit. The bug it catches is a client that drops the pending receipt
// with the connection, or sends receipt 40 while 30's result is unknown.
func TestRoleRetentionCase4AReconnectReadsTheLeaseAndSendsTheSameReceiptAgain(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.items = []stored{roleCopy(30, 10), roleCopy(40, 30)}
	s := r.wantReceipt(r.push(roleCopy(30, 10)), 30)
	r.handled40()

	effects, tail := r.reconnect()
	none[nativeclient.SendReceipt](t, effects)
	rd := one[nativeclient.ReadLease](t, effects)
	again := r.wantReceipt(r.lease(rd, session, 1, 7), 30)
	if again.Attempt == s.Attempt {
		t.Fatalf("the resend %+v reuses attempt %d", again, s.Attempt)
	}
	none[nativeclient.SendReceipt](t, r.tailed(tail, streamA))
	r.commit30Then40(again, 30)
}

// libs-v-role-retention case 5: at committed position 20, with copies 30 and 40 handled and
// receipt 30 pending, another session takes the role and the role service refuses receipt 30 for
// the old pair: the receipt and its queue end, nothing is marked handled and no position moves. A
// later claim at a newer pair whose lease still names 20 reads 30 and 40 again, which the host
// answers already_applied; the old pair's late success for 30 then completes nothing and releases
// no receipt 40, and only the newer pair's own answer to 30 releases 40, which commits at that
// pair. A lease read naming another holder ends the pair the same way, and so does one that names
// a vacant lease (a null holder) or no lease. The bugs it catches are a client that keeps the old
// pair's queue, one that lets the old success release the newer pair's queue, and one that takes a
// vacant lease at its own pair for its own.
func TestRoleRetentionCase5ARefusedPairEndsItsQueueAndALaterEpochStartsFromItsLease(t *testing.T) {
	t.Parallel()
	// pending handles 30 and 40 at position 20 and returns receipt 30's send.
	pending := func(t *testing.T) (*roleRig, nativeclient.SendReceipt) {
		r := newRoleRig(t, 20)
		r.connect()
		r.items = []stored{roleCopy(30, 20), roleCopy(40, 30)}
		s := r.wantReceipt(r.push(roleCopy(30, 20)), 30)
		r.handled40()
		return r, s
	}
	ended := func(t *testing.T, r *roleRig, effects []nativeclient.Effect) {
		t.Helper()
		if !hasCount(effects, nativeclient.CountRoleEnded) {
			t.Fatalf("counts %q, want the pair ended", counts(effects))
		}
		none[nativeclient.SendReceipt](t, effects)
		if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 20 {
			t.Fatalf("role view %+v, want the pair ended with no receipt and the position at 20", v)
		}
	}
	t.Run("a refusal for the old pair", func(t *testing.T) {
		t.Parallel()
		r, old30 := pending(t)
		ended(t, r, r.answer(old30, refused(30, native.ReceiptRefusalOtherPair)))
		wantCounts(t, r.run(r.live(r.liveRole(roleCopy(50, 40)))), nativeclient.CountWrongPair)

		effects := r.claim(1, 8, 20)
		if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{30, 40}) {
			t.Fatalf("delivered %v, want 30 and 40 again from the new lease's position", got)
		}
		if !slices.Equal(r.rec.repeats, []string{"copy 30", "copy 40"}) {
			t.Fatalf("already applied %q, want the replayed copies 30 and 40", r.rec.repeats)
		}
		new30 := r.wantReceipt(effects, 30)
		if v := r.roleView(); v.HolderEpoch != 8 || v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) || v.Committed != 20 {
			t.Fatalf("role view %+v, want the newer pair's receipt 30 pending with 40 queued at 20", v)
		}
		// The live replays at the newer pair are behind the traversal, and the old pair's frames
		// are dropped and counted.
		wantCounts(t, r.push(roleCopy(30, 20)), nativeclient.CountDuplicate)
		wantCounts(t, r.run(r.live(r.liveRoleAt(roleCopy(40, 30), session, 1, 7))), nativeclient.CountWrongPair)

		effects = r.answer(old30, success(30, 30))
		wantCounts(t, effects, nativeclient.CountStaleAnswer)
		none[nativeclient.SendReceipt](t, effects)
		if v := r.roleView(); v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) || v.Committed != 20 {
			t.Fatalf("role view %+v, want the old success to change nothing", v)
		}
		r.commit30Then40(new30, 30)
		r.wantShown("copy 30", "copy 40")
	})
	t.Run("a lease read naming another holder", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		effects := r.fireRole(nativeclient.TimerReceipt, r.now.Add(nativeclient.DefaultRoleAnswer))
		ended(t, r, r.lease(one[nativeclient.ReadLease](t, effects), "s2", 1, 8))
	})
	for name, read := range map[string]native.RoleLeaseRead{
		"a lease read naming a vacant lease at the held pair": {Result: native.LeaseResultLease, HolderGeneration: 1, HolderEpoch: 7, ServingSide: native.ServingRoleService},
		"a lease read naming no lease":                        {Result: native.LeaseResultNoLease},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := pending(t)
			effects := r.fireRole(nativeclient.TimerReceipt, r.now.Add(nativeclient.DefaultRoleAnswer))
			ended(t, r, r.answerLease(one[nativeclient.ReadLease](t, effects), read))
		})
	}
}

// libs-v-role-retention case 6: the context reconnects at an authoritative position of 20 that an
// expiry decision moved, with the gap for copy 20 still owed, and copy 30 follows. The gap
// evidence at or below the position, a role read's gap at its cursor or a live gap frame, is
// reported before 30, and nothing names 20 as handled. The bug it catches is a client that filters
// gap evidence by the committed position and drops the gap.
func TestRoleRetentionCase6GapEvidenceAtOrBelowAMovedPositionIsReported(t *testing.T) {
	t.Parallel()
	t.Run("a role read's gap at its cursor", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		r.claim(1, 7, 20)
		if v := r.roleView(); v.Committed != 20 || v.Passed != 20 {
			t.Fatalf("role view %+v, want the lease's position 20", v)
		}
		tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request.RequestID
		r.readGaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
		effects := r.tailed(tail, streamA)
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Request.Position != 20 {
			t.Fatalf("role read %+v, want the mailbox from 20", read.Request)
		}
		r.readGaps = nil
		r.items = []stored{roleCopy(30, 20)}
		effects = append(effects, r.push(roleCopy(30, 20))...)
		r.wantShown("gap expired 20", "copy 30")
		r.wantReceipt(effects, 30)
		r.noRecordNames(effects, 20)
	})
	t.Run("a live gap frame", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 20)
		r.connect()
		effects := r.push(roleGap(20, 10, native.GapKindExpired, 20), roleCopy(30, 20))
		r.wantShown("gap expired 20", "copy 30")
		r.wantReceipt(effects, 30)
		r.noRecordNames(effects, 20)
	})
}

// libs-v-role-retention-go, the ordered role read gives the host nothing until it is done: at
// position 20, the read the connect starts returns copy 30, whose predecessor 20 is passed, and
// its answer names an expired gap for 20, the message just below that copy. The host is shown the
// gap for 20 before copy 30, and nothing names 20 as handled; the start's hold then reads once more,
// from 30, and that page brings no frame. The bug it catches is a client that gives a read's copy
// to the host as its frame arrives, once its predecessor is passed, so the answer's gap evidence
// below it reaches the host after it.
func TestARoleReadGivesTheHostNoCopyBeforeItsAnswerPlacesTheGapBelowIt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 20)
	r.items = []stored{roleCopy(30, 20)}
	r.readGaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
	effects := r.connect()
	var positions []uint64
	for _, read := range all[nativeclient.SendRoleCatchup](effects) {
		positions = append(positions, read.Request.Position)
	}
	if !slices.Equal(positions, []uint64{20, 30}) {
		t.Fatalf("role reads from %v, want the mailbox from 20, then from the released head 30", positions)
	}
	r.wantShown("gap expired 20", "copy 30")
	r.wantReceipt(effects, 30)
	r.noRecordNames(effects, 20)
}

// The page of an ordered role read brings stored marker 25 for copy 20 as a frame, and its answer
// names 20's gap too. Both reports go to the host under one digest, 20's under the mailbox's
// identity, so its record shows the gap once and answers the later report already_applied, before
// copy 30, whose predecessor is the marker. Catches: a machine that gives the two reports of one
// lost message two identities, so the host shows the gap twice.
func TestARoleGapThatAFrameAndTheAnswerNameIsShownOnce(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.items = []stored{roleGap(25, 10, native.GapKindExpired, 20), roleCopy(30, 25)}
	r.readGaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
	r.holdReads = true
	effects := r.run(r.serve(one[nativeclient.SendRoleCatchup](t, r.connect())))
	digest, err := native.GapDigest(r.subject, streamA, 20)
	if err != nil {
		t.Fatal(err)
	}
	reports := all[nativeclient.ReportGap](effects)
	if len(reports) != 2 || reports[0].Gap.RoleGap.Digest != digest || reports[1].Gap.RoleGap.Digest != digest {
		t.Fatalf("%d reports among %s, want the answer's and the marker's, each under digest %s", len(reports), show(effects), digest)
	}
	r.wantShown("gap expired 20", "copy 30")
	if !slices.Equal(r.rec.repeats, []string{"gap expired 20"}) {
		t.Fatalf("already applied %q, want the later report of 20", r.rec.repeats)
	}
}

// libs-v-role-retention case 7: at position 20 the mailbox stores gap marker 25 for copy 20 and
// copy 30 whose predecessor is 25. Once the host records the marker's gap, the marker counts as
// passed and releases 30, with no handled record and no receipt naming 20 or 25. The bug it
// catches is a client that waits for a handled receipt of the marker and never releases 30.
func TestRoleRetentionCase7ARecordedGapMarkerReleasesTheCopyWhosePredecessorItIs(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 20)
	r.connect()
	marker := roleGap(25, 20, native.GapKindExpired, 20)
	r.items = []stored{marker, roleCopy(30, 25)}
	effects := r.push(marker, roleCopy(30, 25))
	r.wantShown("gap expired 20", "copy 30")
	gap := one[nativeclient.ReportGap](t, effects).Gap
	if want, _ := native.GapDigest(r.subject, streamA, 20); gap.MailboxSeq != 25 || gap.RoleGap.Digest != want {
		t.Fatalf("gap %+v %+v, want marker 25 under the gap digest of 20", gap, gap.RoleGap)
	}
	s := r.wantReceipt(effects, 30)
	r.noRecordNames(effects, 20, 25)
	none[nativeclient.SendReceipt](t, r.answer(s, success(30, 30)))
	if v := r.roleView(); v.Committed != 30 {
		t.Fatalf("role view %+v, want receipt 30 committed", v)
	}
}

// libs-v-role-retention case 8: the role service compacts decided copies 20 and 30 under a
// retention descriptor (10, 30] before the holder claims, then sends the descriptor and copy 40,
// whose predecessor 30 is deleted; in a second run it sends (10, 30], the connection drops, and
// after the reconnect it replays (10, 30] and sends the wider (10, 35] and copy 40, whose
// predecessor is 35. The host is shown one retention gap per descriptor digest before 40, the
// replay answers already_applied, and no receipt or position names a descriptor; receipt 40
// commits. The bugs it catches are a client that keys a descriptor by its from alone, one that
// waits for a stored or handled copy 30 or 35, and one that counts a descriptor as handled
// progress.
func TestRoleRetentionCase8ARecordedRetentionDescriptorPassesItsInterval(t *testing.T) {
	t.Parallel()
	t.Run("one descriptor", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		d := roleDescriptor(30, 10, 10, 30)
		r.items = []stored{d, roleCopy(40, 30)}
		effects := r.push(d)
		gap := one[nativeclient.ReportGap](t, effects).Gap
		if want, _ := native.GapRangeDigest(r.subject, streamA, 10, 30); gap.RoleGap.Digest != want || gap.Kind != native.GapKindRetention {
			t.Fatalf("gap %+v %+v, want the range digest of (10, 30]", gap, gap.RoleGap)
		}
		if v := r.roleView(); v.Committed != 10 || v.Passed != 30 {
			t.Fatalf("role view %+v, want (10, 30] passed and the position at 10", v)
		}
		push := r.push(roleCopy(40, 30))
		effects = append(effects, push...)
		r.wantShown("gap retention (10,30]", "copy 40")
		s := r.wantReceipt(push, 40)
		r.noRecordNames(effects, 20, 30)
		none[nativeclient.SendReceipt](t, r.answer(s, success(40, 40)))
		if v := r.roleView(); v.Committed != 40 {
			t.Fatalf("role view %+v, want receipt 40 committed", v)
		}
	})
	t.Run("a replayed and a wider descriptor", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		d30, d35 := roleDescriptor(30, 10, 10, 30), roleDescriptor(35, 10, 10, 35)
		effects := r.push(d30)
		reconnect, tail := r.reconnect()
		effects = append(effects, reconnect...)
		effects = append(effects, r.tailed(tail, streamA)...)
		effects = append(effects, r.push(d30)...)
		if !slices.Equal(r.rec.repeats, []string{"gap retention (10,30]"}) {
			t.Fatalf("already applied %q, want the replayed (10, 30]", r.rec.repeats)
		}
		effects = append(effects, r.push(d35)...)
		if v := r.roleView(); v.Committed != 10 || v.Passed != 35 {
			t.Fatalf("role view %+v, want (10, 35] passed and the position at 10", v)
		}
		push := r.push(roleCopy(40, 35))
		effects = append(effects, push...)
		r.wantShown("gap retention (10,30]", "gap retention (10,35]", "copy 40")
		s := r.wantReceipt(push, 40)
		r.noRecordNames(effects, 30, 35)
		none[nativeclient.SendReceipt](t, r.answer(s, success(40, 40)))
		if v := r.roleView(); v.Committed != 40 {
			t.Fatalf("role view %+v, want receipt 40 committed", v)
		}
	})
}

// libs-v-role-retention case 9: the host has recorded (10, 35], and a restore brings the mailbox
// stream back to tail 30 under a new mailbox_stream_id; the role service's next frames carry the
// new identity, with lost marker 31 for the coverage above 30 and new copy 32 whose predecessor is
// 31. The role mailbox takes the stream_replaced path first, then the host gets the lost gap under
// the scalar digest of marker 31 under the new identity, then copy 32 as a new message, and
// receipt 32 commits. The read under the new identity also reports the descriptor's coverage up to
// the recovered tail, under the new identity's digest, which the host may show again. The bugs it
// catches are a client that keeps a recorded descriptor's interval across the identity change and
// drops copy 32, and one that goes on from the old traversal's point and never releases 32.
func TestRoleRetentionCase9AfterARestoreTheRoleMailboxTakesTheStreamReplacedPathFirst(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.push(roleDescriptor(35, 10, 10, 35))
	r.wantShown("gap retention (10,35]")

	r.stream = streamB
	lost, copy32 := roleGap(31, 30, native.GapKindLost, 0), roleCopy(32, 31)
	r.items = []stored{roleDescriptor(30, 10, 10, 30), lost, copy32}
	effects := r.run(r.live(r.liveRole(lost)))
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	effects = append(effects, r.run(r.live(r.liveRole(copy32)))...)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)

	effects = r.tailed(tail, streamB)
	r.wantShown("gap retention (10,35]", "gap stream_replaced", "gap retention (10,30]", "gap lost 31", "copy 32")
	want, _ := native.GapDigest(r.subject, streamB, 31)
	for _, g := range all[nativeclient.ReportGap](effects) {
		if g.Gap.Kind == native.GapKindLost && (g.Gap.RoleGap.Digest != want || g.Gap.MailboxStreamID != streamB) {
			t.Fatalf("lost gap %+v %+v, want the scalar digest of marker 31 under %s", g.Gap, g.Gap.RoleGap, streamB)
		}
	}
	if v := r.roleView(); v.MailboxStreamID != streamB {
		t.Fatalf("role view %+v, want the traversal under %s", v, streamB)
	}
	s := r.wantReceipt(effects, 32)
	none[nativeclient.SendReceipt](t, r.answer(s, success(32, 32)))
	if v := r.roleView(); v.Committed != 32 {
		t.Fatalf("role view %+v, want receipt 32 committed", v)
	}
}

// libs-v-frame-identity case 6: role copies 20 and 30 are stored on one role mailbox and their
// live role frames arrive 30 first, then 20, each with its stored predecessor. Frame 30's
// predecessor is not passed, so the mailbox reads the gap in order and gives the host nothing
// until that read is done: the host gets 20 before 30, and no receipt of 30 goes before 20's
// completes. The bug it catches is a client that chains role frames by sending order and gives 30
// to the host first.
func TestFrameIdentityCase6RoleFramesReachTheHostInStoredOrder(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.items = []stored{roleCopy(20, 10), roleCopy(30, 20)}
	r.holdReads = true

	effects := r.run(r.live(r.liveRole(roleCopy(30, 20))))
	if got := r.deliveredSeqs(effects); len(got) != 0 {
		t.Fatalf("delivered %v before copy 20 was read", got)
	}
	read := one[nativeclient.SendRoleCatchup](t, effects)
	if read.Request.Position != 10 {
		t.Fatalf("role read %+v, want the mailbox from 10", read.Request)
	}
	none[nativeclient.Deliver](t, r.run(r.live(r.liveRole(roleCopy(20, 10)))))

	effects = r.run(r.serve(read))
	if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{20, 30}) {
		t.Fatalf("delivered %v, want 20 before 30", got)
	}
	s20 := r.wantReceipt(effects, 20)
	r.wantReceipt(r.answer(s20, success(20, 20)), 30)
	r.wantShown("copy 20", "copy 30")
}

// A live role frame waits for the identity a tail answer holds, as every frame does, and is taken
// only at the lease's holder and epoch pair the context holds: one naming another pair or another
// holder is dropped and counted. The bugs it catches are a client that hands the host a role copy
// before it holds the stream's identity, and one that takes a frame of an earlier or another
// holder's lease.
func TestARoleFrameWaitsForTheIdentityAndIsTakenOnlyAtTheHeldPair(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	tail := r.subscribe()
	copy20 := roleCopy(20, 10)
	if effects := r.live(r.liveRole(copy20)); len(effects) != 0 {
		t.Fatalf("a role frame before the tail answer had effects: %s", show(effects))
	}
	wantCounts(t, r.run(r.live(r.liveRoleAt(copy20, session, 1, 6))), nativeclient.CountWrongPair)
	wantCounts(t, r.run(r.live(r.liveRoleAt(copy20, "s2", 1, 7))), nativeclient.CountWrongPair)

	r.items = []stored{copy20}
	effects := r.tailed(tail, streamA)
	if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{20}) {
		t.Fatalf("delivered %v, want copy 20 once the identity is held", got)
	}
	if !hasCount(effects, nativeclient.CountDuplicate) {
		t.Fatalf("counts %q, want the waiting live frame of 20 dropped behind the read", counts(effects))
	}
	r.wantReceipt(effects, 20)
}

// NewMachine refuses a held role that is not one subject token, held by another session, or whose
// role mailbox two contexts hold; it takes the same role held by one context, and a granted claim
// that names no project, which holds no role mailbox. The bugs it catches are a machine whose role
// frames could go to either of two contexts, one that takes another session's lease, and one that
// refuses the canonical claim of a scope that sees none of the role's projects.
func TestNewMachineRefusesAHeldRoleItCannotRead(t *testing.T) {
	t.Parallel()
	held := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {}})
	config := func(roles ...[]nativeclient.HeldRole) nativeclient.Config {
		cfg := nativeclient.Config{
			Session:      session,
			NewRequestID: func() string { return "00000000000000000000000000000001" },
			NewChangeID:  func() (string, error) { return drawnChange(1), nil },
		}
		for i, scope := range []string{"scope-o", "scope-n"}[:len(roles)] {
			cfg.Contexts = append(cfg.Contexts, nativeclient.ContextConfig{ID: contextID(t, scope), Scope: scope, Projects: []string{"INFRA"}, Roles: roles[i]})
		}
		return cfg
	}
	badToken, otherHolder := held, held
	badToken.Role = "a.b"
	otherHolder.Claim.Holder.Session = "s2"
	for _, tc := range []struct {
		name string
		cfg  nativeclient.Config
		want string
	}{
		{"no role token", config([]nativeclient.HeldRole{badToken}), "not one subject token"},
		{"another holder", config([]nativeclient.HeldRole{otherHolder}), `held by session "s2"`},
		{"two contexts", config([]nativeclient.HeldRole{held}, []nativeclient.HeldRole{held}), "is held by contexts"},
	} {
		if _, err := nativeclient.NewMachine(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: NewMachine error %v, want one that says %q", tc.name, err, tc.want)
		}
	}
	if _, err := nativeclient.NewMachine(config([]nativeclient.HeldRole{held}, nil)); err != nil {
		t.Fatalf("NewMachine refused a role one context holds: %v", err)
	}
	if _, err := nativeclient.NewMachine(config([]nativeclient.HeldRole{heldRole(1, 7, map[string]listenerwire.RoleClaimProject{})})); err != nil {
		t.Fatalf("NewMachine refused a granted claim that names no project: %v", err)
	}
}

// A hold at the pair the context holds: a claim at (1, 7) that names project OPS
// beside INFRA reads the new OPS mailbox from its handled position 5, and sends INFRA, which the
// context holds at that pair, no read. The bug it catches is a machine that sends a hold at a held
// pair no read at all, so a message stored in the new project's mailbox before the hold, with no
// later frame, never reaches the host.
func TestAHoldAtTheHeldPairReadsOnlyTheMailboxTheContextDidNotHold(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	effects := r.claimProjects(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
		"OPS":       {HandledPosition: 5, ExpiryFloor: 5},
	})
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Request.Project != "OPS" || read.Request.Position != 5 {
		t.Fatalf("role read %+v, want project OPS's mailbox from its handled position 5", read.Request)
	}
	if v := r.roleView(); v.Reading || v.Committed != 10 {
		t.Fatalf("INFRA's role view %+v, want no read at the pair it holds", v)
	}
	if v, ok := r.m.RoleView(r.ctx, "OPS", roleName); !ok || !v.Reading || v.Committed != 5 {
		t.Fatalf("OPS's role view %+v (held %t), want its read from 5 under way", v, ok)
	}
}

// A scope change's new context's hold: old context O holds the role at (1, 7) and owes
// receipt 15 when new context N, whose registration is not yet in force, takes a hold of the same
// mailbox. The hold is taken at once, and a later hold in O of the mailbox N holds is refused.
// Outside the session's end, N sends no role read and O does not retire, even once N's
// registration is in force, until O's receipt succeeds; that success hands the mailbox over, and N
// then reads it from 10 as O retires. At the session's end O and N retire at once while the receipt
// is pending. The bugs it catches are a machine that refuses N's hold, lets N read the mailbox
// before O hands it over, retires O first, so the receipt O owes is lost, or makes the session's
// end wait for the handover.
func TestAScopeChangesNewContextWorksAHeldMailboxOnlyOnceTheOldOneHandsItOver(t *testing.T) {
	t.Parallel()
	// heldByBoth has N hold the mailbox while O owes receipt 15, and returns the rig, N, O's
	// receipt and N's registration.
	heldByBoth := func(t *testing.T) (*roleRig, string, nativeclient.SendReceipt, nativeclient.SendRegistration) {
		t.Helper()
		r := newRoleRig(t, 10)
		r.items = []stored{roleCopy(15, 10)}
		n := r.sibling
		c15 := r.wantReceipt(r.connect(), 15)
		r.holdReads = true
		r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{
			ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
		}})
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
		reg := one[nativeclient.SendRegistration](t, effects)
		r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
			RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
			Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: r.tail(), TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
		}})
		effects = r.run(r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
			roleProject: {HandledPosition: 10, ExpiryFloor: 10},
		})}))
		none[nativeclient.SendRoleCatchup](t, effects)
		if v, ok := r.m.RoleView(n, roleProject, roleName); !ok || !v.Reading || v.Committed != 10 {
			t.Fatalf("N's role view %+v (held %t), want the hold taken with its read owed from 10", v, ok)
		}
		return r, n, c15, reg
	}
	t.Run("outside the session's end", func(t *testing.T) {
		t.Parallel()
		r, n, c15, reg := heldByBoth(t)
		if effects := r.step(nativeclient.RoleHeld{Now: r.now, Context: r.ctx, Role: heldRole(1, 8, map[string]listenerwire.RoleClaimProject{
			roleProject: {HandledPosition: 10, ExpiryFloor: 10},
		})}); !hasCount(effects, nativeclient.CountInvalidRole) {
			t.Fatalf("a hold in O of the mailbox N holds went as %s, want it refused", show(effects))
		}
		if v := r.roleView(); v.HolderEpoch != 7 || v.Pending != 15 {
			t.Fatalf("O's role view %+v after the refused hold, want (1, 7) with receipt 15 pending", v)
		}
		effects := r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n, RequestID: reg.Request.RequestID,
			Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 8, 3, r.now), MailboxStreamID: streamA},
		})
		none[nativeclient.SendRetirement](t, effects)
		none[nativeclient.SendRoleCatchup](t, effects)
		effects = r.answer(c15, success(15, 15))
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != n || read.Request.Position != 10 {
			t.Fatalf("role read %+v once O's receipt succeeded, want N's from the handled position 10", read)
		}
		if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != r.ctx {
			t.Fatalf("retirement %+v once O handed the mailbox over, want O's", retire)
		}
	})
	t.Run("the session's end", func(t *testing.T) {
		t.Parallel()
		r, n, _, _ := heldByBoth(t)
		var retired []string
		for _, s := range all[nativeclient.SendRetirement](r.step(nativeclient.EndSession{Now: r.now})) {
			retired = append(retired, s.Context)
		}
		if want := []string{r.ctx, n}; !slices.Equal(slices.Sorted(slices.Values(retired)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the session's end retired %v, want O and N at once while O's receipt 15 is pending", retired)
		}
	})
}

func TestANewContextsHoldTakenAfterTheOldContextsRetirementWentReadsOnTheDrop(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.items = []stored{roleCopy(15, 10)}
	o, n := r.ctx, r.sibling
	receipt := r.wantReceipt(r.connect(), 15)
	r.holdReads = true
	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{
		ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: r.tail(), TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n, RequestID: reg.Request.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 8, 3, r.now), MailboxStreamID: streamA},
	}))
	if retire.Context != o {
		t.Fatalf("retirement %+v, want O's while N holds no role mailbox", retire)
	}
	none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
	})}))
	if v, ok := r.m.RoleView(n, roleProject, roleName); !ok || !v.Reading {
		t.Fatalf("N's role view %+v (held %t), want the hold taken with its read owed", v, ok)
	}
	effects = r.retirementAnswer(retire, nil)
	none[nativeclient.Close](t, effects)
	none[nativeclient.SendRoleCatchup](t, effects)
	if v, ok := r.m.RoleView(o, roleProject, roleName); !ok || v.Pending != 15 {
		t.Fatalf("O lost its receipt after retirement: %+v, held %t", v, ok)
	}
	effects = r.fireRole(nativeclient.TimerReceipt, r.now.Add(nativeclient.DefaultRoleAnswer))
	none[nativeclient.Close](t, effects)
	none[nativeclient.SendRoleCatchup](t, effects)
	lease := one[nativeclient.ReadLease](t, effects)
	effects = r.lease(lease, session, 1, 7)
	retried := r.wantReceipt(effects, 15)
	if retried.Context != o || retried.Attempt == receipt.Attempt {
		t.Fatalf("lost receipt retry %+v, want a fresh attempt on O", retried)
	}
	effects = r.answer(retried, success(15, 15))
	if c := one[nativeclient.Close](t, effects); c.Context != o {
		t.Fatalf("closed %+v, want O after its receipt", c)
	}
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != n || read.Request.Position != 10 {
		t.Fatalf("role read %+v after O's receipt, want N's from 10", read)
	}
}
