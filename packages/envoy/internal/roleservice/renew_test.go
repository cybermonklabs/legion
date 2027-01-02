package roleservice_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// again sends m-1 once more, as a repeat whose answer may differ from the one before it. A send after it
// without again has to hear the same answer as it.
func (s *scene) again(by rolelease.Caller) roleservice.SendAnswer {
	s.Helper()
	delete(s.sent, "m-1")
	return s.send(by, "m-1", nil)
}

// readsOnly reads the whole mailbox as by, and wants exactly the copies of these events.
func (s *scene) readsOnly(by rolelease.Caller, events ...string) {
	s.Helper()
	s.read(by)
	got := []string{}
	for _, c := range s.copies {
		got = append(got, eventOf(s.T, c.Body))
	}
	if !slices.Equal(got, append([]string{}, events...)) {
		s.fails("%s reads the events %q, want %q", by.Session, got, events)
	}
}

// handles reads exactly the copy of event as by, and sends the receipt for it.
func (s *scene) handles(by rolelease.Caller, event string) {
	s.Helper()
	s.readsOnly(by, event)
	if got := s.receipt(by); got.Result != native.RoleEndResultDone {
		s.Fatalf("%s: the receipt of %s = %+v, want done", s.what, by.Session, got)
	}
}

func (s *scene) stored(want int) {
	s.Helper()
	if got := waiting(s.T, s); got != want {
		s.fails("%d copies wait in the mailbox, want %d", got, want)
	}
}

func (s *scene) outcomes(want int) {
	s.Helper()
	keys, err := s.world.Outcomes.Keys(s.Context(), ">")
	if err != nil || len(keys) != want {
		s.fails("the outcomes %q are recorded (%v), want %d", keys, err, want)
	}
}

func deliveredTo(s *scene, got roleservice.SendAnswer, session string, not ...string) {
	s.Helper()
	if got.Result != rolelease.SendDelivered || got.Holder == nil || got.Holder.Session != session || got.EventID == "" || slices.Contains(not, got.EventID) {
		s.fails("the send = %+v, want it delivered to %s with an event other than %q", got, session, not)
	}
}

func TestARepeatAfterAFormerHoldersReceiptReachesTheNextHolderOnce(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	renewed := s.again(daemon)
	deliveredTo(s, renewed, sessionB, first.EventID)
	s.stored(1)
	s.send(daemon, "m-1", nil)
	s.stored(1)
	s.readsOnly(b, renewed.EventID)
	s.outcomes(2)
}

func TestARepeatOfACopyThatNobodyReadStoresNothing(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	s.send(daemon, "m-1", nil)
	s.stored(1)
	s.readsOnly(b, first.EventID)
}

func TestARepeatOfACopyThatTheHolderConfirmedStoresNothing(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	s.handles(b, first.EventID)
	s.send(daemon, "m-1", nil)
	s.stored(0)
	s.readsOnly(b)
}

func TestARepeatForAHolderThatIsAwayIsRefusedUntilItRuns(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	s.world.Gone(sessionB, "p")
	if got := s.again(daemon); got.Result != rolelease.SendRefused || got.Reason != rolelease.SendHolderLapsed {
		s.fails("the repeat for a holder that is away = %+v, want it refused as lapsed", got)
	}
	s.stored(0)
	s.outcomes(1)
	s.world.Seen(sessionB, "p")
	renewed := s.again(daemon)
	deliveredTo(s, renewed, sessionB, first.EventID)
	s.stored(1)
	s.readsOnly(b, renewed.EventID)
}

func TestEachNewHolderAfterAReceiptGetsOneCopy(t *testing.T) {
	s, a, b, c := plainScene(t), agent(sessionA), agent(sessionB), agent("ses_c")
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	forB := s.again(daemon)
	deliveredTo(s, forB, sessionB, first.EventID)
	s.handles(b, forB.EventID)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(c)
	forC := s.again(daemon)
	deliveredTo(s, forC, c.Session, first.EventID, forB.EventID)
	s.send(daemon, "m-1", nil)
	s.stored(1)
	s.readsOnly(c, forC.EventID)
}

func TestARepeatWhileNobodyHoldsTheRoleIsRefusedUntilAHolderClaimsIt(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	if got := s.again(daemon); got.Result != rolelease.SendRefused || got.Reason != rolelease.SendUnclaimed {
		s.fails("the repeat while nobody holds the role = %+v, want it refused as unclaimed", got)
	}
	s.stored(0)
	s.outcomes(1)
	s.holds(b)
	renewed := s.again(daemon)
	deliveredTo(s, renewed, sessionB, first.EventID)
	s.stored(1)
	s.readsOnly(b, renewed.EventID)
}

func TestARepeatOfANewCopyThatNobodyReadStoresNothing(t *testing.T) {
	s, a, b, c := plainScene(t), agent(sessionA), agent(sessionB), agent("ses_c")
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	forB := s.again(daemon)
	deliveredTo(s, forB, sessionB, first.EventID)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(c)
	s.send(daemon, "m-1", nil)
	s.stored(1)
	s.readsOnly(c, forB.EventID)
}

func TestARepeatOfANewCopyThatTheNextHolderConfirmedStoresNothing(t *testing.T) {
	s, a, b, c := plainScene(t), agent(sessionA), agent(sessionB), agent("ses_c")
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	forB := s.again(daemon)
	deliveredTo(s, forB, sessionB, first.EventID)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(c)
	s.handles(c, forB.EventID)
	s.send(daemon, "m-1", nil)
	s.stored(0)
	s.readsOnly(c)
}

func TestASessionsRepeatWhileNobodyHoldsTheRoleWaitsForTheNextHolder(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(sender, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	stored := s.again(sender)
	if stored.Result != rolelease.SendStored || stored.EventID == "" || stored.EventID == first.EventID {
		s.fails("the repeat while nobody holds the role = %+v, want it stored with an event other than %s", stored, first.EventID)
	}
	s.stored(1)
	s.holds(b)
	s.handles(b, stored.EventID)
	s.send(sender, "m-1", nil)
	s.stored(0)
}

func TestARepeatAfterItsReaderClaimedTheRoleAgainStoresNothing(t *testing.T) {
	for _, mode := range []string{native.RoleReleaseModeHandBack, native.RoleReleaseModeRelease} {
		t.Run(mode, func(t *testing.T) {
			s, a := plainScene(t), agent(sessionA)
			s.holds(a)
			first := s.send(daemon, "m-1", nil)
			s.handles(a, first.EventID)
			read := s.epochOf(a).HolderEpoch
			s.release(a, mode)
			s.holds(a)
			if again := s.epochOf(a).HolderEpoch; again == read {
				s.fails("%s holds the role again under epoch %d, the one of its receipt", a.Session, again)
			}
			s.send(daemon, "m-1", nil)
			s.stored(0)
			s.readsOnly(a)
			s.outcomes(1)
		})
	}
}

func TestARepeatStoresNothingForAnEarlierReaderThatHoldsTheRoleAgain(t *testing.T) {
	s, a, b := plainScene(t), agent(sessionA), agent(sessionB)
	s.holds(a)
	first := s.send(daemon, "m-1", nil)
	s.handles(a, first.EventID)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(b)
	forB := s.again(daemon)
	deliveredTo(s, forB, sessionB, first.EventID)
	s.handles(b, forB.EventID)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(a)
	s.send(daemon, "m-1", nil)
	s.stored(0)
	s.readsOnly(a)
	s.outcomes(2)
}

func TestANewCopyWhoseStoreWasLostWaitsWhileItsReaderHoldsTheRole(t *testing.T) {
	a, b, c := agent(sessionA), agent(sessionB), agent("ses_c")
	readByA := func(t *testing.T) (*scene, roleservice.SendAnswer) {
		s := plainScene(t)
		s.holds(a)
		first := s.send(daemon, "m-1", nil)
		s.handles(a, first.EventID)
		s.release(a, native.RoleReleaseModeRelease)
		s.holds(b)
		return s, first
	}
	probe, _ := readByA(t)
	calls := probe.world.Break(-1, "")
	probe.engine = probe.world.EngineOn(calls.Stores())
	probe.again(daemon)
	put := slices.IndexFunc(calls.Calls(), func(call storetest.Call) bool { return call.Name == "Mail.Put" })
	if put < 0 {
		t.Fatalf("the repeat for %s stores no copy: %+v", b.Session, calls.Calls())
	}
	s, first := readByA(t)
	s.breaks(put, storetest.NothingLanded)
	if got := s.again(daemon); got.Result != rolelease.SendUnavailable {
		s.fails("the repeat whose store is lost = %+v, want unavailable", got)
	}
	s.stored(0)
	s.release(b, native.RoleReleaseModeRelease)
	s.holds(a)
	if got := s.again(daemon); !reflect.DeepEqual(got, first) {
		s.fails("the repeat while %s holds the role again = %+v, want the first answer %+v", a.Session, got, first)
	}
	s.stored(0)
	s.readsOnly(a)
	s.release(a, native.RoleReleaseModeRelease)
	s.holds(c)
	forC := s.again(daemon)
	deliveredTo(s, forC, c.Session, first.EventID)
	s.stored(1)
	s.readsOnly(c, forC.EventID)
}
