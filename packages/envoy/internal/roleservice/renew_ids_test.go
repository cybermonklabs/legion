package roleservice_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestEachCopyStoredAnewTakesItsIdFromTheMessageAndTheReceiptBeforeIt(t *testing.T) {
	s, a, b, c := plainScene(t), agent(sessionA), agent(sessionB), agent("ses_c")
	base := rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerDaemon, Principal: daemon.Principal}, "m-1", acme("reviewer"))
	copyOf := func(by rolelease.Caller, want string) {
		t.Helper()
		if s.read(by); len(s.copies) != 1 || s.copies[0].Copy != want {
			t.Fatalf("%s reads %+v, want copy %s alone", by.Session, s.copies, want)
		}
		if got := s.receipt(by); got.Result != native.RoleEndResultDone {
			t.Fatalf("the receipt of %s = %+v", by.Session, got)
		}
	}
	outcomeOf := func(id string) rolelease.Outcome {
		t.Helper()
		o, err := rolelease.DecodeOutcome(record(t, &s.world.Outcomes, id).Value)
		if err != nil {
			t.Fatalf("the outcome of %s: %v", id, err)
		}
		return o
	}
	s.holds(a)
	s.send(daemon, "m-1", nil)
	copyOf(a, base)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	s.again(daemon)
	forB := rolelease.RenewedCopyID(base, s.epochOf(a).HolderEpoch)
	copyOf(b, forB)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(c)
	s.again(daemon)
	copyOf(c, rolelease.RenewedCopyID(base, s.epochOf(b).HolderEpoch))
	ofA, ofB := s.epochOf(a).HolderEpoch, s.epochOf(b).HolderEpoch
	if o := outcomeOf(base); o.ConfirmedEpoch != ofA || o.ConfirmedBy != a.Session || o.Renewed != ofB || !slices.Equal(o.ReadBefore, []string{a.Session, b.Session}) {
		t.Errorf("the outcome of the first copy = %+v, want it confirmed by %s under epoch %d, stored anew after epoch %d, and read by %s and %s before", o, a.Session, ofA, ofB, a.Session, b.Session)
	}
	if o := outcomeOf(forB); o.ConfirmedEpoch != ofB || o.ConfirmedBy != b.Session || o.Renewed != 0 || o.ReadBefore != nil {
		t.Errorf("the outcome of the copy for %s = %+v, want it confirmed by %s under epoch %d", b.Session, o, b.Session, ofB)
	}
}
