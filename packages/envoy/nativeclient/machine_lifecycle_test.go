package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The lifecycle cases of each path that writes a piece of a context's state: its activation's
// restore boundary and the identity its registration was captured under, the end of a catch-up
// attempt, the host calls it has outstanding, the tickets that name them, the effects of the
// session's end and the attempts of a change the machine ends.

// restoredStart is a rig whose context starts unactivated under streamB, the identity a restore
// made, at the position (0, 0) of registrationSeq's pair.
func restoredStart(t *testing.T) *rig {
	t.Helper()
	return newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(0, 0)(cc)
		cc.Position.MailboxStreamID = streamB
	})
}

// readThroughTheRestore reads the restored view of read id: the kept registration marker of pair
// registration at 5 activates nothing, the sibling's copy at 11 reaches the host, and the first
// rebuild_complete above the boundary, at 12, is the activation point.
func (r *rig) readThroughTheRestore(id string, registration uint64) {
	r.t.Helper()
	r.restoredMarker(id, registrationMarkerHeader(streamB, registration), 5, 0, false)
	r.restoredSibling(id, 11, 5)
	r.restoredMarker(id, rebuildMarkerHeader(streamB), 12, 11, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 12 {
		r.t.Fatalf("activation = %d, %t; want rebuild_complete 12", point, known)
	}
}

// readPastTheRebuildToItsMarker reads the restored view of read id from 0 for the registration
// whose record is at registration, captured under streamB after the restore, so fan-out stored its
// marker above restored_through 10: the sibling's copy at 11 reaches the host, the
// rebuild_complete marker at 12 activates nothing, the sibling's copy at 13 reaches the host, and
// the registration's marker at 14 is the activation point.
func (r *rig) readPastTheRebuildToItsMarker(id string, registration uint64) {
	r.t.Helper()
	r.restoredSibling(id, 11, 0)
	r.restoredMarker(id, rebuildMarkerHeader(streamB), 12, 11, false)
	r.restoredSibling(id, 13, 12)
	r.restoredMarker(id, registrationMarkerHeader(streamB, registration), 14, 13, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 14 {
		r.t.Fatalf("activation = %d, %t; want the registration's marker at 14", point, known)
	}
}

// A kept registration marker of another pair than the position's sends the pair check; the pair it
// takes (takePair, from pairAnswered), captured under streamA before the restore, keeps the
// restore's boundary, so the marker, read again under that pair, activates nothing. Catches: a
// pair change that drops restored_through and activates at a marker the restore kept, which drops
// the sibling's copies below rebuild_complete.
func TestAPairCheckAfterARestoreKeepsTheRestoreBoundary(t *testing.T) {
	t.Parallel()
	r := restoredStart(t)
	through := uint64(10)
	read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 12, &through)).Request.RequestID
	tail := one[nativeclient.SendTail](t, r.live(serviceFrame(t, registrationMarkerHeader(streamB, 6), r.mailbox, 5, streamB, read, 0, nil))).Request.RequestID
	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: tailRegistrationOf(pair, streamA, r.now)},
	}, RestoredThrough: &through})
	w := one[nativeclient.WritePosition](t, effects)
	if w.Position.RegistrationSeq != 6 || w.Position.ReadSeq != 0 {
		t.Fatalf("write %+v, want the pair at 6 with read_seq 0", w.Position)
	}
	reread := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
	r.readThroughTheRestore(reread, 6)
}

// A context with no position takes the restore boundary of the tail answer that names its
// identity, and its registration's pair (takePair, from admit) keeps it. Catches: a start without
// a position that ignores restored_through, or a registration that drops it.
func TestARegistrationAfterARestoreKeepsTheTailsRestoreBoundary(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	read := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
	r.readThroughTheRestore(read, registrationSeq)
}

// registeredBeforeTheRestore is a rig whose context started with no record, learned
// restored_through 10 for streamB from its connect tail check, and then took its registration's
// answer: registrationSeq's pair, captured under streamA at tail 4 before the restore that made
// streamB, which kept that registration's marker. The tail check that the answer's other identity
// sends names streamB and restored_through 10 again. w is the first write of the position
// registered, in flight.
func registeredBeforeTheRestore(t *testing.T) (r *rig, w nativeclient.WritePosition) {
	t.Helper()
	r = newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, effects).Request
	through := uint64(10)
	none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 4, r.now), MailboxStreamID: streamA}})
	w = one[nativeclient.WritePosition](t, effects)
	none[nativeclient.SendCatchup](t, r.tailRestored(one[nativeclient.SendTail](t, effects).Request.RequestID, streamB, 12, &through))
	return r, w
}

// startedWithNoRecord is a rig whose context started with no record, Activated as activated says,
// whose registration answered under streamB and whose first write w, of the position registered,
// is in flight; tail is its connect tail check, unanswered.
func startedWithNoRecord(t *testing.T, activated bool) (r *rig, tail string, w nativeclient.WritePosition) {
	t.Helper()
	r = newRig(t, func(cc *nativeclient.ContextConfig) { cc.Activated = activated })
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail = one[nativeclient.SendTail](t, effects).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, effects).Request
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamB}})
	return r, tail, one[nativeclient.WritePosition](t, effects)
}

// foundRecord is the record of the rig's context a first write finds under streamB: (0, 0) at
// registrationSeq's pair.
func (r *rig) foundRecord() native.NativePosition {
	p := *positionAt(r.ctx, 0, 0)
	p.MailboxStreamID = streamB
	return p
}

// A first write that meets a record of the identity the restore bounds takes it (PositionFound)
// and keeps the boundary. Catches: a reconciled record that drops restored_through.
func TestAFirstWriteThatFindsARecordKeepsTheRestoreBoundary(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	read := one[nativeclient.SendCatchup](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()})).Request.RequestID
	r.readThroughTheRestore(read, registrationSeq)
}

// A record a first write meets takes the start's activation, which the context keeps from its
// ContextConfig, not from the input. Catches: a found record that loses the start's activation.
func TestAFirstWriteThatFindsARecordTakesTheStartsActivation(t *testing.T) {
	t.Parallel()
	r, tail, w := startedWithNoRecord(t, true)
	r.tailOK(tail, streamB, 0)
	if _, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatal("a start with no record knows its activation point before a record is found")
	}
	r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()})
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 0 || !r.view().Activated {
		t.Fatalf("activation = %d, %t; want the start's activation at 0", point, known)
	}
}

// A context with no record has its registration commit under streamB, the identity a restore
// made, and its connect tail check names restored_through 10 and that registration's triple. Its
// first write then meets a record of the same pair under streamB at (0, 0), which it takes in place
// of its own (PositionFound). The registration's capture under streamB still holds for the found
// record's pair, so the rebuild_complete marker at 12 activates nothing. Catches: a found record
// that drops the identity its registration was captured under, so the rebuild_complete marker at
// 12 activates and the sibling's copy at 13 is dropped as not in the view.
func TestAFirstWriteThatFindsARecordOfTheSamePairKeepsItsCapture(t *testing.T) {
	t.Parallel()
	r, tail, w := startedWithNoRecord(t, false)
	through := uint64(10)
	none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
	read := one[nativeclient.SendCatchup](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()})).Request.RequestID
	r.readPastTheRebuildToItsMarker(read, registrationSeq)
}

// A context with no record has its registration commit under streamB, the identity a restore
// made. Its connect tail check went before that commit and read the registration in force then, an
// earlier pair captured under streamA; its answer, which names restored_through 10, comes after the
// commit's. The earlier pair is not the position's, so its triple tells nothing of the position's
// registration, whose marker fan-out stores above restored_through, and the rebuild_complete
// marker at 12 activates nothing. Catches: a tail answer that takes the triple of another pair as
// the capture of the position's registration, so the rebuild_complete marker at 12 activates and
// the sibling's copy at 13 is dropped as not in the view.
func TestATailAnswerOfAnotherPairKeepsThePositionsCapture(t *testing.T) {
	t.Parallel()
	r, tail, w := startedWithNoRecord(t, false)
	through := uint64(10)
	earlier := tailRegistrationOf(native.ContextRetirementPair{Seq: 1, Stream: registrationStream}, streamA, t0)
	none[nativeclient.SendCatchup](t, r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: earlier},
	}, RestoredThrough: &through}))
	read := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
	r.readPastTheRebuildToItsMarker(read, registrationSeq)
}

// movedToARestoredPosition is a rig whose session moved by a scope change from its context to the
// sibling context, whose key holds a position under streamB, the identity a restore made, at
// mailbox_seq 0 and read_seq 13 of registrationSeq's pair. The rig reads the sibling as its context
// from then on, and the earlier context's mailbox as the one the sibling's merged view reads beside
// its own; effects are those of the sibling's confirmed subscription.
func movedToARestoredPosition(t *testing.T) (r *rig, effects []nativeclient.Effect) {
	t.Helper()
	r = newRig(t, nil)
	o, n := r.ctx, r.sibling
	position := positionAt(n, 0, 13)
	position.MailboxStreamID = streamB
	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}, Position: position}})
	r.ctx, r.sibling, r.mailbox, r.siblingMailbox = n, o, r.siblingMailbox, r.mailbox
	return r, r.step(nativeclient.Subscribed{Now: r.now, Context: n})
}

// A scope change moves the session to a context whose key holds a position under streamB, the
// identity a restore made, at read_seq 13 of registrationSeq's pair, which committed under streamB
// after the restore, so fan-out stored its marker above the restore boundary. The context registers
// with the topics that registration holds and acknowledges no binding, so catch-up answers it with
// the registration in force: the same pair, under that registration's change id and its triple,
// captured under streamB. The connect tail check, answered after it, names restored_through 10 and
// a later registration of another pair, which another instance of the session committed, so it
// tells nothing of the position's registration. The answer's capture under streamB decides: no
// marker of that registration can be at or below restored_through, so the read starts from
// read_seq 13, and the registration's marker at 14 is the activation point. Catches: a same-pair
// admission that takes no capture from its answer, so the read starts again from 0 to learn whether
// the restore kept a marker it cannot have kept.
func TestASamePairRegistrationTakesTheCaptureItsAnswerNames(t *testing.T) {
	t.Parallel()
	r, effects := movedToARestoredPosition(t)
	tail := oneAt[nativeclient.SendTail](t, "the connect tail check", effects).Request.RequestID
	reg := oneAt[nativeclient.SendRegistration](t, "the new context's registration", effects).Request
	if reg.Acknowledges != nil {
		t.Fatalf("precondition: registration %+v acknowledges a binding; want none, which catch-up answers with an equal registration in force", reg)
	}
	equal := tailRegistration(streamB, r.now)
	equal.Watermark.Seq = 13
	commit := commitOf(reg, registrationSeq, equal.Watermark.Seq, equal.Watermark.At)
	commit.Change = equal.Change
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commit, MailboxStreamID: equal.Watermark.MailboxStreamID}})
	none[nativeclient.WritePosition](t, effects)
	if v := r.view(); !v.Registered || v.Activated || v.RegistrationSeq != registrationSeq || v.RegistrationStream != registrationStream || v.ReadSeq != 13 {
		t.Fatalf("precondition: view %+v after the registration answered with pair (%d, %s); want it registered, not activated, the pair kept at read_seq 13", v, registrationSeq, registrationStream)
	}
	through := uint64(10)
	later := tailRegistrationOf(native.ContextRetirementPair{Seq: 9, Stream: registrationStream}, streamB, r.now)
	later.Watermark.Seq = 14
	read := oneAt[nativeclient.SendCatchup](t, "the read the admission starts", r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 14, TailAt: r.now, Registration: later},
	}, RestoredThrough: &through})).Request
	if read.ReadSeq == nil || read.MailboxSeq != nil || read.MailboxStreamID != streamB {
		t.Fatalf("the read after the admission is %+v; want the merged view under %s", read, streamB)
	}
	if *read.ReadSeq != 13 {
		t.Fatalf("the read after the admission starts from read_seq %d; want 13, the position's", *read.ReadSeq)
	}
	r.restoredMarker(read.RequestID, registrationMarkerHeader(streamB, registrationSeq), 14, 13, true)
}

// moveToN moves the role rig's context O to N, whose registration answers; it returns O's
// retirement.
func (r *roleRig) moveToN() nativeclient.SendRetirement {
	r.t.Helper()
	n := r.sibling
	r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](r.t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](r.t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)}}})
	return one[nativeclient.SendRetirement](r.t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n, RequestID: reg.Request.RequestID, Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 8, 3, r.now), MailboxStreamID: streamA}}))
}

// The old context O stays open past its retirement's final answer while a Handle of a role mailbox
// no other context holds yet still runs, so N's later hold of that mailbox waits for it. Catches: a
// close of O mid-Handle, after which N reads the mailbox while O's Handle runs.
func TestARetiredOldContextStaysOpenWhileItsRoleHandleRuns(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	delivery := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	o, n := r.ctx, r.sibling
	none[nativeclient.Close](t, r.retirementAnswer(r.moveToN(), nil))
	none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})}))
	receipt := r.wantReceipt(r.host(delivery.Ticket, nativeclient.HostApplied), 15)
	effects := r.answer(receipt, success(15, 15))
	if c := one[nativeclient.Close](t, effects); c.Context != o {
		t.Fatalf("close %+v, want O's once its Handle returned and its receipt is durable", c)
	}
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != n {
		t.Fatalf("read %+v, want N's after the handover", read)
	}
}

// The old context O stays open past its retirement's final answer while it owes a receipt of a role
// mailbox no other context holds. Catches: a close of O that loses the receipt.
func TestARetiredOldContextStaysOpenWhileItOwesARoleReceipt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	delivery := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	receipt := r.wantReceipt(r.host(delivery.Ticket, nativeclient.HostApplied), 15)
	none[nativeclient.Close](t, r.retirementAnswer(r.moveToN(), nil))
	if c := one[nativeclient.Close](t, r.answer(receipt, success(15, 15))); c.Context != r.ctx {
		t.Fatalf("close %+v, want O's once its receipt is durable", c)
	}
}

// A context the session returns to after it retired and closed is another incarnation of the same
// id: its first host call takes a ticket no earlier call of that id took, so a late answer of the
// earlier incarnation's call is stale. Catches: tickets counted per context, which restart at 1.
func TestAReturnedContextTakesNoTicketOfItsEarlierIncarnation(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	a, b := r.ctx, r.sibling
	r.settle()
	first := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	r.written(one[nativeclient.WritePosition](t, r.host(first.Ticket, nativeclient.HostApplied)).Write)

	r.step(nativeclient.ChangeScope{Now: r.now, From: a, To: nativeclient.ContextConfig{ID: b, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: b})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: b, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 4, TailAt: r.now, Registration: tailRegistration(streamA, r.now)}}})
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: b, RequestID: reg.Request.RequestID, Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 20, 4, r.now), MailboxStreamID: streamA, AccountedSeq: 4, AccountedAt: r.now}})
	retire := one[nativeclient.SendRetirement](t, effects)
	r.step(nativeclient.PositionWritten{Now: r.now, Context: b, Write: one[nativeclient.WritePosition](t, effects).Write})
	if c := one[nativeclient.Close](t, r.retirementAnswer(retire, nil)); c.Context != a {
		t.Fatalf("close %+v, want A's", c)
	}

	r.step(nativeclient.ChangeScope{Now: r.now, From: b, To: nativeclient.ContextConfig{ID: a, Scope: "scope-o", Projects: []string{"INFRA"}, Topics: []string{originTopic}, Position: positionAt(a, 4, 4)}})
	tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: a})).Request.RequestID
	r.tailOK(tail, streamA, 4)
	again := one[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, "operator-1", envelopeBody(t, 4))))
	if again.Ticket == first.Ticket {
		t.Fatalf("the returned context's first host call took ticket %d, the earlier incarnation's", again.Ticket)
	}
	wantCounts(t, r.host(first.Ticket, nativeclient.HostApplied), nativeclient.CountStaleAnswer)
}

// handleUnfollowRefused delivers copy 4 of a rig settled at 3, has its Handle make the unfollow of
// originTopic, refuses that unfollow unknown and answers the tail check with a challenge over a
// lost head; it returns the Deliver and the recovery's report, which runs during the Handle.
func handleUnfollowRefused(t *testing.T, r *rig) (nativeclient.Deliver, nativeclient.ReportGap) {
	t.Helper()
	r.settle()
	deliver := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	unfollow := one[nativeclient.SendUnfollow](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: deliver.Ticket}))
	ref := refusalOf(listenerwire.CatchupRefusalUnknown)
	tail := one[nativeclient.SendTail](t, r.unfollowAnswer(unfollow, ref))
	return deliver, one[nativeclient.ReportGap](t, r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref))
}

// laterChallenge is a challenge of the rig's context over a lost head at a later revision than
// tailChallengedAs's: another state.
func (r *rig) laterChallenge() native.ContextBinding {
	b := bindingOf(r.t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	b.Revision = 9
	return b
}

// Within one Handle, the unfollow refused once recovers and goes again; refused again and met by a
// later challenge, it recovers again, its registration answered before supersedes nothing, and it
// completes. Catches: a registration result that waits behind the Handle and blocks the second
// recovery's report, so the Handle waits for ever.
func TestASecondRefusedUnfollowInOneHandleCompletes(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	deliver, report := handleUnfollowRefused(t, r)
	reg := one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
	again := one[nativeclient.SendUnfollow](t, r.registered(r.ctx, reg, 9))
	tail := one[nativeclient.SendTail](t, r.unfollowAnswer(again, refusalOf(listenerwire.CatchupRefusalUnknown)))
	second := one[nativeclient.ReportGap](t, r.challengeTail(r.ctx, tail.Request.RequestID, r.laterChallenge()))
	if second.Gap.RecordKey != recordKeyOf(t, r.laterChallenge()) {
		t.Fatalf("report %+v, want the later challenge's", second.Gap)
	}
	reg = one[nativeclient.SendRegistration](t, r.host(second.Ticket, nativeclient.HostApplied))
	retry := one[nativeclient.SendUnfollow](t, r.registered(r.ctx, reg, 10))
	if ended := one[nativeclient.TopicsChanged](t, r.unfollowAnswer(retry, nil)); ended.Err != nil {
		t.Fatalf("the unfollow ended %+v, want its commit", ended)
	}
	w := one[nativeclient.WritePosition](t, r.host(deliver.Ticket, nativeclient.HostApplied))
	if w.Position.MailboxSeq != 4 {
		t.Fatalf("write %+v, want copy 4 handled", w.Position)
	}
}

// A tail check sent before a registration result the context took, and answered after it with a
// challenge, goes again: its read may predate that registration. Catches: a context that takes such
// a challenge as a new state and drops the registration answered after the check went.
func TestATailCheckSentBeforeARegistrationResultGoesAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	_, report := handleUnfollowRefused(t, r)
	reg := one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
	stale := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
	r.registered(r.ctx, reg, 9)
	effects := r.challengeTail(r.ctx, stale, r.laterChallenge())
	none[nativeclient.ReportGap](t, effects)
	one[nativeclient.SendTail](t, effects)
}

// While the recovery report that overlaps a Handle runs, the context gives the host nothing else,
// though the Handle has returned and its write is durable: no replay copy and no stream_replaced
// gap. Catches: a busy test that reads only the context's item, so the next host call starts
// beside the report.
func TestAnOverlappingRecoveryReportHoldsTheContextsOtherHostCalls(t *testing.T) {
	t.Parallel()
	for _, other := range []string{"replay", "stream_replaced"} {
		t.Run(other, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			deliver, report := handleUnfollowRefused(t, r)
			r.written(one[nativeclient.WritePosition](t, r.host(deliver.Ticket, nativeclient.HostApplied)).Write)
			if other == "replay" {
				none[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 2), r.mailbox, 2, 1, "operator-1", envelopeBody(t, 2))))
			} else {
				tail := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
				none[nativeclient.ReportGap](t, r.tailOK(tail, streamB, 5))
			}
			effects := r.host(report.Ticket, nativeclient.HostApplied)
			one[nativeclient.SendRegistration](t, effects)
			if other == "replay" {
				one[nativeclient.Deliver](t, effects)
			} else if g := one[nativeclient.ReportGap](t, effects); g.Gap.Kind != native.GapKindStreamReplaced {
				t.Fatalf("report %+v, want the stream_replaced gap once the recovery's report answered", g.Gap)
			}
		})
	}
}

// The overlap report a Handle's recovery gave, answered during the session's end, gives the host
// nothing: the Handle it held back is not given again. Catches: an end that lets the report's
// answer redeliver the copy.
func TestAnOverlapReportAnsweredDuringTheEndGivesTheHostNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	deliver, report := handleUnfollowRefused(t, r)
	effects := r.host(deliver.Ticket, nativeclient.HostWait)
	none[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
	none[nativeclient.Deliver](t, r.host(report.Ticket, nativeclient.HostApplied))
	wantEnd(t, r.retirementAnswer(retire, nil))
}

// The session's end closes only once every position write it lets finish is durable: one in
// flight, one held for its retry, one queued behind another, one a first write's found record
// settles, and the write of a copy whose Handle the end waited for. Catches: an end that closes on
// its retirements' answers alone and loses the write, so a later return shows the copies again.
func TestTheEndClosesOnlyOncePermittedWritesAreDurable(t *testing.T) {
	t.Parallel()
	t.Run("in flight", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		w := one[nativeclient.WritePosition](t, r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))).Ticket, nativeclient.HostApplied))
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		wantEnd(t, r.written(w.Write))
	})
	t.Run("held for its retry", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		w := one[nativeclient.WritePosition](t, r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))).Ticket, nativeclient.HostApplied))
		at := r.armedAt(r.step(nativeclient.PositionWriteFailed{Now: r.now, Context: r.ctx, Write: w.Write}), nativeclient.TimerWrite)
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		again := one[nativeclient.WritePosition](t, r.fire(nativeclient.TimerWrite, at))
		wantEnd(t, r.written(again.Write))
	})
	t.Run("queued behind another", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		w := one[nativeclient.WritePosition](t, r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))).Ticket, nativeclient.HostApplied))
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, t0.Add(2*time.Hour))).Request.RequestID
		none[nativeclient.WritePosition](t, r.tailOK(tail, streamA, 4))
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		queued := one[nativeclient.WritePosition](t, r.written(w.Write))
		if queued.Position.Outcome != native.OutcomeAccounted || queued.Position.AccountedSeq != 4 {
			t.Fatalf("write %+v, want the watermark move queued behind copy 4's", queued.Position)
		}
		wantEnd(t, r.written(queued.Write))
	})
	t.Run("settled by a found record", func(t *testing.T) {
		t.Parallel()
		r, tail, w := startedWithNoRecord(t, false)
		r.tailOK(tail, streamB, 0)
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		wantEnd(t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()}))
	})
	t.Run("after a Handle", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		wantEnd(t, r.written(w.Write))
	})
}

// withheldRead connects a rig activated at 9 and passes a withheld item of its read; it returns the
// read's request id.
func withheldRead(t *testing.T, r *rig) string {
	t.Helper()
	read := r.connect(11).Request.RequestID
	r.written(one[nativeclient.WritePosition](t, r.live(cellWithheld(t, r, read, 10, 9))).Write)
	return read
}

// A catch-up request cut by a challenge, by a new pair or by a suspension tells its withheld count
// as it ends. Catches: an end of the attempt that leaves the count to a later request or event.
func TestARequestCutByAChallengeAPairChangeOrASuspensionTellsItsWithheldCount(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"challenge", "pair", "suspension"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			read := withheldRead(t, r)
			var effects []nativeclient.Effect
			switch cut {
			case "challenge":
				follow := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
				ref := refusalOf(listenerwire.CatchupRefusalUnknown)
				tail := one[nativeclient.SendTail](t, r.followAnswer(follow, ref))
				effects = r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref)
			case "pair":
				tail := one[nativeclient.SendTail](t, r.live(r.catchRegistration(read, r.mailbox, 11, 10, 6))).Request.RequestID
				effects = r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
					RequestID: tail,
					Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 11, TailAt: r.now, Registration: tailRegistrationOf(native.ContextRetirementPair{Seq: 6, Stream: registrationStream}, streamA, r.now)},
				}})
			case "suspension":
				effects = r.step(nativeclient.Suspend{Now: r.now})
			}
			if count := one[nativeclient.WithheldCopies](t, effects); count.Count != 1 {
				t.Fatalf("withheld %+v, want the cut request's one", count)
			}
		})
	}
}

// Each change attempt in flight that the machine ends goes with a DropChange naming it: a follow a
// scope change or the session's end stops, a follow a registration's final failure ends, and a
// registration a challenge or the session's end stops. Catches: an ended change whose driver goes
// on sending its staged bodies.
func TestAnEndedChangeDropsItsAttemptInFlight(t *testing.T) {
	t.Parallel()
	wantDrop := func(t *testing.T, effects []nativeclient.Effect, ctx string, verb listenerwire.CatchupVerb, id string) {
		t.Helper()
		if d := one[nativeclient.DropChange](t, effects); d != (nativeclient.DropChange{Context: ctx, Verb: verb, RequestID: id}) {
			t.Fatalf("drop %+v, want %s attempt %s of %s", d, verb, id, ctx)
		}
	}
	t.Run("scope change", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		follow := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
		effects := r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
		wantDrop(t, effects, r.ctx, listenerwire.CatchupVerbFollow, follow.Request.RequestID)
	})
	t.Run("end", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
		wantDrop(t, r.step(nativeclient.EndSession{Now: r.now}), r.ctx, listenerwire.CatchupVerbRegister, reg.Request.RequestID)
	})
	t.Run("registration failure", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		read := one[nativeclient.SendCatchup](t, r.live(r.liveCopy(5, 4))).Request.RequestID
		follow := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
		tail := one[nativeclient.SendTail](t, r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{RequestID: read, Refusal: refusalOf(listenerwire.CatchupRefusalUnknown)}}))
		report := one[nativeclient.ReportGap](t, r.tailChallengedAs(r.ctx, tail.Request.RequestID, refusalOf(listenerwire.CatchupRefusalUnknown)))
		reg := one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
		effects := r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.Request.RequestID, Err: &nativeclient.ServiceRefused{Code: string(listenerwire.CatchupRefusalBadRequest)}})
		wantDrop(t, effects, r.ctx, listenerwire.CatchupVerbFollow, follow.Request.RequestID)
	})
	t.Run("challenge", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
		reg := one[nativeclient.SendRegistration](t, effects)
		tail := one[nativeclient.SendTail](t, effects).Request.RequestID
		wantDrop(t, r.tailChallengedAs(r.ctx, tail, refusalOf(listenerwire.CatchupRefusalUnknown)), r.ctx, listenerwire.CatchupVerbRegister, reg.Request.RequestID)
	})
	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		follow := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
		none[nativeclient.DropChange](t, r.followAnswer(follow, refusalOf(listenerwire.CatchupRefusalSubjectNotVisible)))
	})
}

// releasedHandle is a role rig whose role copy 15 is with the host when a claim at the held pair
// names no project: the role holds the mailbox no more, and its Handle still runs. It returns the
// rig and that copy's Deliver.
func releasedHandle(t *testing.T) (*roleRig, nativeclient.Deliver) {
	t.Helper()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	delivery := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	r.step(nativeclient.RoleHeld{Now: r.now, Context: r.ctx, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{})})
	return r, delivery
}

// heldAgain is the claim at the role rig's pair that names the mailbox again.
func heldAgain() nativeclient.HeldRole {
	return heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})
}

// A role mailbox a claim no longer names stays busy while its Handle runs: a hold of it again, by
// the same context or by a scope change's new context, reads it only once that Handle returns,
// and neither the session's end nor the old context's close goes before. Catches: a claim that
// drops the mailbox mid-Handle, so a later hold works the mailbox beside that Handle.
func TestARoleMailboxAClaimNoLongerNamesStaysBusyWhileItsHandleRuns(t *testing.T) {
	t.Parallel()
	t.Run("held again", func(t *testing.T) {
		t.Parallel()
		r, delivery := releasedHandle(t)
		none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: r.ctx, Role: heldAgain()}))
		effects := r.host(delivery.Ticket, nativeclient.HostApplied)
		none[nativeclient.SendReceipt](t, effects)
		one[nativeclient.SendRoleCatchup](t, effects)
	})
	t.Run("the end", func(t *testing.T) {
		t.Parallel()
		r, delivery := releasedHandle(t)
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		wantEnd(t, r.host(delivery.Ticket, nativeclient.HostApplied))
	})
	t.Run("a new context", func(t *testing.T) {
		t.Parallel()
		r, delivery := releasedHandle(t)
		o, n := r.ctx, r.sibling
		none[nativeclient.Close](t, r.retirementAnswer(r.moveToN(), nil))
		none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldAgain()}))
		effects := r.host(delivery.Ticket, nativeclient.HostApplied)
		if c := one[nativeclient.Close](t, effects); c.Context != o {
			t.Fatalf("close %+v, want O's once its Handle returned", c)
		}
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != n {
			t.Fatalf("read %+v, want N's once O's Handle returned", read)
		}
	})
}

// The session's end waits for a Handle of a role copy, as for one of its context's own: while the
// host holds a copy of a mailbox the claim still names, the end's retirement answer closes nothing,
// and the host's answer closes the session. Catches: an end that waits only for the context's own
// host calls and for released mailboxes, and closes the connection under a role copy's Handle.
func TestTheEndWaitsForARoleCopyWithTheHost(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	delivery := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
	none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
	wantEnd(t, r.host(delivery.Ticket, nativeclient.HostApplied))
}

// A first write that meets a record of another pair, while a registration is in force, writes
// the pair in force over it (takePair, from reconcilePosition) and keeps the restore boundary.
// Catches: a reconciled pair change that drops restored_through.
func TestAFirstWriteThatFindsARecordOfAnotherPairKeepsTheRestoreBoundary(t *testing.T) {
	t.Parallel()
	r, w := registeredBeforeTheRestore(t)
	found := r.foundRecord()
	found.RegistrationSeq = 4
	again := one[nativeclient.WritePosition](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}))
	if again.Position.RegistrationSeq != registrationSeq {
		t.Fatalf("write %+v, want the pair in force written over the found record", again.Position)
	}
	read := one[nativeclient.SendCatchup](t, r.written(again.Write)).Request.RequestID
	r.readThroughTheRestore(read, registrationSeq)
}

// A first write that meets a record of another mailbox identity drops the restore boundary of the
// identity it held, which bounds no other, and checks the tail: the registration marker in force
// on the found identity activates the context. Catches: a boundary kept across identities.
func TestAFirstWriteThatFindsARecordOfAnotherIdentityDropsItsBoundary(t *testing.T) {
	t.Parallel()
	r, tail, w := startedWithNoRecord(t, false)
	through := uint64(10)
	none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
	found := r.foundRecord()
	found.MailboxStreamID = streamA
	again := one[nativeclient.SendTail](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found})).Request.RequestID
	read := one[nativeclient.SendCatchup](t, r.tailOK(again, streamA, 12)).Request.RequestID
	r.live(serviceFrame(t, registrationMarkerHeader(streamA, registrationSeq), r.mailbox, 5, streamA, read, 0, nil))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 5 {
		t.Fatalf("activation = %d, %t; want the registration marker at 5, with no boundary of %s", point, known, streamB)
	}
}

// A question over a missing head that the host has not answered holds the context's lane: a
// replay copy waits for its answer, though the Handle it came during has returned. Catches: a busy
// test that leaves the question out.
func TestAPendingQuestionHoldsTheContextsOtherHostCalls(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	deliver := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	unfollow := one[nativeclient.SendUnfollow](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: deliver.Ticket}))
	tail := one[nativeclient.SendTail](t, r.unfollowAnswer(unfollow, refusalOf(listenerwire.CatchupRefusalUnknown)))
	ask := one[nativeclient.AskContextIsNew](t, r.challengeTail(r.ctx, tail.Request.RequestID, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)))
	r.written(one[nativeclient.WritePosition](t, r.host(deliver.Ticket, nativeclient.HostApplied)).Write)
	none[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 2), r.mailbox, 2, 1, "operator-1", envelopeBody(t, 2))))
	one[nativeclient.Deliver](t, r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: ask.Ticket}))
}

// A read that completes tells its withheld count as its attempt ends. Catches: an end of the
// attempt that tells nothing.
func TestACompletedReadTellsItsWithheldCount(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	read := withheldRead(t, r)
	if count := one[nativeclient.WithheldCopies](t, r.readDone(read, 11, 10)); count.Count != 1 {
		t.Fatalf("withheld %+v, want the read's one", count)
	}
}

// A copy the host answered wait for still holds the context's lane: no later copy goes to the host
// until it has gone again and been handled. Catches: a held test that takes an item waiting for its
// retry as a free lane.
func TestACopyWaitingForItsRetryHoldsTheNextCopy(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	first := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	at := r.armedAt(r.host(first.Ticket, nativeclient.HostWait), nativeclient.TimerHost)
	none[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 2), r.mailbox, 2, 1, "operator-1", envelopeBody(t, 2))))
	again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, at))
	if again.Copy.MailboxSeq != 4 {
		t.Fatalf("delivered %+v, want copy 4 again", again.Copy)
	}
	none[nativeclient.Deliver](t, r.host(again.Ticket, nativeclient.HostApplied))
}

// A suspension closes only once every permitted position write is durable, as the end does, and
// retires nothing. Catches: a suspension that closes over a write in flight.
func TestASuspensionClosesOnlyOncePermittedWritesAreDurable(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	w := one[nativeclient.WritePosition](t, r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))).Ticket, nativeclient.HostApplied))
	effects := r.step(nativeclient.Suspend{Now: r.now})
	none[nativeclient.Close](t, effects)
	none[nativeclient.SendRetirement](t, effects)
	effects = r.written(w.Write)
	none[nativeclient.EndReport](t, effects)
	if c := one[nativeclient.Close](t, effects); c != (nativeclient.Close{}) {
		t.Fatalf("close %+v, want the session's", c)
	}
}
