package rolelease_test

import (
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const newerEpoch = oldEpoch + 5

// confirmedBy is the outcome of a message that was delivered to s1 and whose copy 4 a receipt of s1 under
// epoch confirmed. An epoch of 0 is a receipt written before the epoch and the session were kept.
func confirmedBy(epoch uint64, change ...func(*rolelease.Outcome)) rolelease.Outcome {
	o := rolelease.Outcome{
		Answer:  rolelease.SendAnswer{Result: rolelease.SendDelivered, Holder: &rolelease.AnswerHolder{Session: "s1", Process: "p1", State: native.HolderLive, Epoch: oldEpoch}},
		Mailbox: "stream-1", Ended: rolelease.EndConfirmed, Sequence: 4, EndedAt: endedAt, ConfirmedEpoch: epoch,
	}
	if epoch != 0 {
		o.ConfirmedBy = "s1"
	}
	for _, c := range change {
		c(&o)
	}
	return o
}

func readBy(session string) func(*rolelease.Outcome) {
	return func(o *rolelease.Outcome) { o.ConfirmedBy = session }
}

// after is a send for the new copy that the outcome of the first copy names, after the receipts of these
// sessions. The first copy is the one that s1 confirmed under oldEpoch.
func after(readers ...string) func(*rolelease.SendInput) {
	return func(in *rolelease.SendInput) {
		first := confirmedBy(oldEpoch, func(o *rolelease.Outcome) { o.Renewed, o.ReadBefore = oldEpoch, readers })
		in.First = &first
	}
}

// claimedAgain is a lease that gives the role to its session under a newer epoch, as a claim after a release
// or a hand-back does.
func claimedAgain(l *rolelease.Lease) { l.Epoch = newerEpoch + 5 }

func outcome(o rolelease.Outcome) func(*rolelease.SendInput) {
	return func(in *rolelease.SendInput) { in.Recorded = &o }
}

// renewed is a send for the new copy that follows the receipt of s1.
var renewed = after("s1")

// heldByS2 is the lease of the holder that claimed the role after s1.
func heldByS2(change ...func(*rolelease.Lease)) rolelease.Lease {
	return heldBy(append([]func(*rolelease.Lease){func(l *rolelease.Lease) {
		l.Epoch, l.Holder.Session, l.Holder.Context = newerEpoch, "s2", ctxB
	}}, change...)...)
}

func TestARepeatAfterTheReceiptOfAFormerHolderIsDecidedAnew(t *testing.T) {
	first := confirmedBy(oldEpoch).Answer
	open := confirmedBy(0, func(o *rolelease.Outcome) { o.Ended, o.Sequence, o.EndedAt = "", 0, time.Time{} })
	expired := confirmedBy(0, func(o *rolelease.Outcome) { o.Ended = rolelease.EndExpired })
	for _, row := range []struct {
		what           string
		in             rolelease.SendInput
		renew          uint64
		result, reason string
		store, record  bool
	}{
		{"the holder whose receipt confirmed it holds the role", sending(t, facts(heldBy(), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"that holder holds it and is away", sending(t, facts(heldBy(), seen(time.Hour)), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"that holder keeps it by the key of its suspended role", sending(t, facts(leaseless(), keyOfS1, suspended), fromDaemon, outcome(confirmedBy(oldEpoch+3))), 0, first.Result, "", false, false},
		{"that holder handed it back, and nobody can say whether its mark stands", sending(t, facts(heldBy(handedBack(time.Hour)), markUnknown, seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"another holder holds the role", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"another holder holds it and is away", sending(t, facts(heldByS2(), seen(time.Hour)), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"another holder holds it, and nobody can say whether its mark stands", sending(t, facts(heldByS2(handedBack(time.Hour)), markUnknown, seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"nobody holds the role", sending(t, facts(leaseless()), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"the role was released", sending(t, facts(released(ago(minute), time.Time{})), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"nobody holds it, and the sender is a session", sending(t, facts(leaseless()), fromSession, outcome(confirmedBy(oldEpoch))), oldEpoch, "", "", false, false},
		{"its copy is still in the mailbox", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(open)), 0, first.Result, "", false, false},
		{"its copy ended by its age", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(expired)), 0, rolelease.SendEnded, rolelease.EndExpired, false, false},
		{"the session whose receipt confirmed it gave the role back and claimed it again", sending(t, facts(heldBy(claimedAgain), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"that session claimed it again and is away", sending(t, facts(heldBy(claimedAgain), seen(time.Hour)), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"that session keeps it by the key of its suspended role under another epoch", sending(t, facts(leaseless(), keyOfS1, suspended), fromDaemon, outcome(confirmedBy(oldEpoch))), 0, first.Result, "", false, false},
		{"its receipt names an epoch and no session", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch, readBy("")))), 0, first.Result, "", false, false},
		{"its receipt was written before the epoch was kept", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(0))), 0, first.Result, "", false, false},
		{"its outcome is for a mailbox that is gone", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch, func(o *rolelease.Outcome) { o.Mailbox = "stream-0" }))), 0, rolelease.SendDelivered, "", true, true},
		{"the sender does not see the role's project", sending(t, facts(heldByS2(), seen(0)), fromSession, outcome(confirmedBy(oldEpoch)), func(in *rolelease.SendInput) { in.By.Projects = nil }), 0, rolelease.SendRefused, rolelease.SendNotInProject, false, false},
		{"nobody can say whether the sender sees it", sending(t, facts(heldByS2(), seen(0)), fromSession, outcome(confirmedBy(oldEpoch)), func(in *rolelease.SendInput) { in.By.Projects, in.Public = nil, nobodyKnows }), 0, rolelease.SendUnavailable, "", false, false},
	} {
		d := rolelease.Send(row.in)
		if d.Renew != row.renew || d.Answer.Result != row.result || d.Answer.Reason != row.reason || d.Store != row.store || (d.Record != nil) != row.record {
			t.Errorf("%s: renews after %d, %+v, stores %v, records %+v; want renewal after %d, %s %q", row.what, d.Renew, d.Answer, d.Store, d.Record, row.renew, row.result, row.reason)
		}
		if d.Renew != 0 && (d.Answer != rolelease.SendAnswer{} || d.Store || d.Record != nil) {
			t.Errorf("%s: a decision anew also decides %+v", row.what, d)
		}
	}
}

func TestADecisionAnewRecordsOnlyACopyThatWasTaken(t *testing.T) {
	newer := &rolelease.AnswerHolder{Session: "s2", Process: "p1", State: native.HolderLive, Epoch: newerEpoch}
	delivered := rolelease.SendAnswer{Result: rolelease.SendDelivered, Holder: newer}
	for _, row := range []struct {
		what           string
		in             rolelease.SendInput
		result, reason string
		store, record  bool
		renew          uint64
	}{
		{"a holder that runs", sending(t, facts(heldByS2(), seen(0)), fromDaemon, renewed), rolelease.SendDelivered, "", true, true, 0},
		{"a holder that is away", sending(t, facts(heldByS2(), seen(time.Hour)), fromDaemon, renewed), rolelease.SendRefused, rolelease.SendHolderLapsed, false, false, 0},
		{"nobody holds the role", sending(t, facts(leaseless()), fromDaemon, renewed), rolelease.SendRefused, rolelease.SendUnclaimed, false, false, 0},
		{"nobody holds it, and the sender is a session", sending(t, facts(leaseless()), fromSession, renewed), rolelease.SendStored, "", true, true, 0},
		{"a suspended holder, for a daemon that knows stored", sending(t, facts(heldByS2(), suspended), fromDaemon, knowsStored, renewed), rolelease.SendStored, "", true, true, 0},
		{"the copy is stored already, and the holder is away", sending(t, facts(heldByS2(), seen(time.Hour)), fromDaemon, alreadyThere, renewed), rolelease.SendStored, "", false, true, 0},
		{"a mode that the holder does not take", sending(t, facts(heldByS2(), seen(0), takes("aside")), fromDaemon, asks("steer"), renewed), rolelease.SendRefused, rolelease.SendForbiddenMode, false, false, 0},
		{"it is too large", sending(t, facts(heldByS2(), seen(0)), fromDaemon, func(in *rolelease.SendInput) { in.TooLarge = true }, renewed), rolelease.SendRefused, rolelease.SendTooLarge, false, false, 0},
		{"the sender does not see the role's project", sending(t, facts(heldByS2(), seen(0)), fromSession, func(in *rolelease.SendInput) { in.By.Projects = nil }, renewed), rolelease.SendRefused, rolelease.SendNotInProject, false, false, 0},
		{"its own outcome is there", sending(t, facts(heldByS2(), seen(time.Hour)), fromDaemon, outcome(rolelease.Outcome{Answer: delivered, Mailbox: "stream-1"}), renewed), rolelease.SendDelivered, "", false, false, 0},
		{"the holder that it was stored for confirmed it", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(newerEpoch, readBy("s2"))), renewed), rolelease.SendDelivered, "", false, false, 0},
		{"a holder confirmed it and left", sending(t, facts(leaseless()), fromDaemon, outcome(confirmedBy(newerEpoch)), renewed), "", "", false, false, newerEpoch},
	} {
		d := rolelease.Send(row.in)
		if d.Answer.Result != row.result || d.Answer.Reason != row.reason || d.Store != row.store || (d.Record != nil) != row.record || d.Renew != row.renew {
			t.Errorf("%s: %+v, stores %v, records %+v, renews after %d; want %s %q", row.what, d.Answer, d.Store, d.Record, d.Renew, row.result, row.reason)
		}
		if d.Record != nil && (!reflect.DeepEqual(d.Record.Answer, d.Answer) || d.Record.Mailbox != "stream-1" || d.Record.Ended != "") {
			t.Errorf("%s: records %+v for %+v", row.what, d.Record, d.Answer)
		}
	}
	if d := rolelease.Send(sending(t, facts(heldByS2(), seen(0)), fromDaemon, renewed)); !reflect.DeepEqual(d.Answer, delivered) || d.FromFirst {
		t.Errorf("a copy stored anew is delivered as %+v, from the first copy %v, want %+v", d.Answer, d.FromFirst, delivered)
	}
}

func TestANewCopyThatNoOutcomeNamesWaitsWhileAReaderHoldsTheRole(t *testing.T) {
	first := confirmedBy(oldEpoch).Answer
	for what, in := range map[string]rolelease.SendInput{
		"the session that confirmed the first copy claimed the role again": sending(t, facts(heldBy(claimedAgain), seen(0)), fromDaemon, renewed),
		"that session is away": sending(t, facts(heldBy(claimedAgain), seen(time.Hour)), fromDaemon, renewed),
		"that session keeps it by the key of its suspended role": sending(t, facts(leaseless(), keyOfS1, suspended), fromDaemon, renewed),
		"the new copy is stored already":                         sending(t, facts(heldBy(claimedAgain), seen(0)), fromDaemon, alreadyThere, renewed),
		"a session that confirmed a later copy holds it":         sending(t, facts(heldByS2(claimedAgain), seen(0)), fromDaemon, after("s1", "s2")),
	} {
		if d := rolelease.Send(in); !reflect.DeepEqual(d.Answer, first) || !d.FromFirst || d.Store || d.Record != nil || d.Renew != 0 {
			t.Errorf("%s: %+v, from the first copy %v, stores %v, records %+v, renews after %d; want the answer %+v of the first copy alone", what, d.Answer, d.FromFirst, d.Store, d.Record, d.Renew, first)
		}
	}
	if d := rolelease.Send(sending(t, facts(heldByS2(), seen(0)), fromDaemon, after("s1"))); d.FromFirst || !d.Store || d.Record == nil {
		t.Errorf("the new copy while a session that confirmed no copy holds the role: %+v, stores %v, records %+v; want it stored and recorded", d.Answer, d.Store, d.Record)
	}
}

func TestARepeatDecidedAnewNamesEachSessionThatConfirmedACopy(t *testing.T) {
	heldByS3 := heldBy(func(l *rolelease.Lease) { l.Epoch, l.Holder.Session = newerEpoch+5, "s3" })
	byS2 := outcome(confirmedBy(newerEpoch, readBy("s2")))
	for _, row := range []struct {
		what    string
		in      rolelease.SendInput
		renew   uint64
		readers []string
	}{
		{"the first copy, which s1 confirmed, while s2 holds the role", sending(t, facts(heldByS2(), seen(0)), fromDaemon, outcome(confirmedBy(oldEpoch))), oldEpoch, []string{"s1"}},
		{"a new copy that s2 confirmed after s1, while s3 holds the role", sending(t, facts(heldByS3, seen(0)), fromDaemon, after("s1"), byS2), newerEpoch, []string{"s1", "s2"}},
		{"that copy, while nobody holds the role", sending(t, facts(leaseless()), fromDaemon, after("s1"), byS2), newerEpoch, []string{"s1", "s2"}},
		{"that copy, after s1 claimed the role again", sending(t, facts(heldBy(claimedAgain), seen(0)), fromDaemon, after("s1"), byS2), 0, nil},
		{"that copy, after s2 claimed the role again", sending(t, facts(heldByS2(claimedAgain), seen(0)), fromDaemon, after("s1"), byS2), 0, nil},
		{"a new copy that s1 confirmed after s2, while s3 holds the role", sending(t, facts(heldByS3, seen(0)), fromDaemon, after("s1", "s2"), outcome(confirmedBy(newerEpoch+1))), newerEpoch + 1, []string{"s1", "s2"}},
	} {
		d := rolelease.Send(row.in)
		if d.Renew != row.renew || !reflect.DeepEqual(d.ReadBefore, row.readers) {
			t.Errorf("%s: renews after %d for the readers %q; want %d and %q", row.what, d.Renew, d.ReadBefore, row.renew, row.readers)
		}
		if d.Renew == 0 && d.Answer.Result != rolelease.SendDelivered {
			t.Errorf("%s: %+v, want the answer of its outcome", row.what, d.Answer)
		}
	}
}

func TestACopyStoredAnewHasAnIdOfItsOwn(t *testing.T) {
	base := rolelease.CopyID(fromDaemon, "m1", architect)
	id := rolelease.RenewedCopyID(base, oldEpoch)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(id) || id != rolelease.RenewedCopyID(base, oldEpoch) {
		t.Fatalf("the id is %q", id)
	}
	ids := map[string]string{id: "the copy after epoch 1"}
	for what, other := range map[string]string{
		"the first copy":                                 base,
		"the copy after another epoch":                   rolelease.RenewedCopyID(base, oldEpoch+1),
		"that copy of another message":                   rolelease.RenewedCopyID(rolelease.CopyID(fromDaemon, "m2", architect), oldEpoch),
		"a copy of the message with the id of this copy": rolelease.CopyID(fromDaemon, id, architect),
	} {
		if first, twice := ids[other]; twice {
			t.Errorf("%s and %s have one id", what, first)
		}
		ids[other] = what
	}
}
