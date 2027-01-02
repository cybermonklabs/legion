package roleservice_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The hourly clean-up deletes a lease and a link that are over. Each of its store calls meets each fault.
func TestZZAFaultAtEachCallOfTheCleanUp(t *testing.T) {
	const day = 24 * time.Hour
	pass := func(s *scene) any {
		s.world.Pass(time.Hour + time.Second)
		if err := s.engine.Pass(s.Context()); err != nil {
			return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable}
		}
		return native.RoleEndAnswer{Result: native.RoleEndResultDone}
	}
	over := rolelease.Link{Session: sessionB, Replaced: "ses_x", Principal: "person-1"}
	old := func(s *scene) {
		l := over
		l.At = s.world.Now()
		linkAt(s.T, s.world, l)
	}
	gone := func(s *scene) {
		if got := pass(s); resultOf(got) != "done" {
			s.fails("the clean-up an hour later = %+v", got)
		}
		if record(s.T, s.world.Stores().Leases, "ACME.reviewer").Found {
			s.fails("the lease that is over stands after the next clean-up")
		}
		if record(s.T, s.world.Stores().Links, over.Key()).Found {
			s.fails("the link that is over stands after the next clean-up")
		}
	}
	noted := func(s *scene) {
		if got := pass(s); resultOf(got) != "done" {
			s.fails("the clean-up an hour later = %+v", got)
		}
		s.world.Pass(30 * day)
		gone(s)
	}
	for _, row := range []struct {
		actRow
		leases, writes int
	}{
		{actRow{name: "a released lease", before: func(s *scene) {
			s.holds(agent(sessionA))
			if got := s.release(agent(sessionA), native.RoleReleaseModeRelease); got.Result != native.RoleEndResultDone {
				s.fails("the release = %+v", got)
			}
			old(s)
			s.world.Pass(30 * day)
		}, act: pass, want: "done", after: gone}, 1, 0},
		{actRow{name: "a lease whose holder went", before: func(s *scene) {
			s.holds(agent(sessionA))
			old(s)
			s.world.Gone(sessionA, "p")
			if got := pass(s); resultOf(got) != "done" {
				s.fails("the clean-up that notes that the holder went = %+v", got)
			}
			s.world.Pass(30 * day)
		}, act: pass, want: "done", after: gone}, 1, 0},
		{actRow{name: "the note that a holder went", before: func(s *scene) {
			s.holds(agent(sessionA))
			old(s)
			s.world.Gone(sessionA, "p")
			s.world.Pass(30 * day)
		}, act: pass, want: "done", after: noted}, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole := row.actRow.scene(t, "without a fault")
			calls := whole.world.Break(-1, "")
			whole.engine = whole.world.EngineOn(calls.Stores())
			want := row.act(whole)
			if got := resultOf(want); got != row.want {
				t.Fatalf("without a fault the act = %+v, want %s", want, row.want)
			}
			made := calls.Calls()
			deletes := map[string]int{}
			for _, call := range made {
				deletes[call.Name]++
			}
			if deletes["Leases.Delete"] != row.leases || deletes["Leases.Write"] != row.writes || deletes["Links.Delete"] != 1 {
				t.Fatalf("the clean-up makes the calls %v, want %d deletes and %d writes of a lease and one delete of a link", deletes, row.leases, row.writes)
			}
			whole.goOn(row.actRow, want, want, true)
			faults, atDeletes := 0, 0
			for nth, call := range made {
				for _, fault := range storetest.FaultsOf(call) {
					faults++
					what := fmt.Sprintf("call %d of %d, %s %s, %s", nth+1, len(made), call.Name, call.Key, fault)
					whole := breakCall(row.actRow.scene(t, what), row.actRow, want, nth, call, fault, true)
					if call.Writes() && call.Name != "Groups.MakeWhole" {
						atDeletes++
						// Refused is another write that came first: the clean-up rightly leaves the new record.
						if whole && fault != storetest.Refused {
							t.Errorf("%s: the pass says that it is whole", what)
						}
					}
					breakCall(row.actRow.scene(t, what+", and no repeat"), row.actRow, want, nth, call, fault, false)
				}
			}
			t.Logf("FACT the clean-up of %s: %d store calls, %d faults, %d of them at the writes of the clean-up", row.name, len(made), faults, atDeletes)
		})
	}
}
