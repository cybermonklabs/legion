package rolemove_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// apart is a stage where the two stores hold different records under one number, and where each side has served by one of
// them: "here" waits at the listener and "there" at the service, and each side names another holder.
func apart(t *testing.T, atListener, atService uint64) *stage {
	t.Helper()
	s := newStage(t)
	s.put(rolelease.SideListener, builder, "here")
	s.put(rolelease.SideService, builder, "there")
	hold := func(side rolelease.Side, who string, epoch uint64) {
		s.w.Side(side).SetHolder(rolemove.Holder{RenewedAt: s.now, Lease: rolelease.Lease{
			Role: builder, Epoch: epoch, Holder: &rolelease.Holder{Session: who, ClaimedAt: s.now},
		}}, 0)
	}
	hold(rolelease.SideListener, sessionA, atListener)
	hold(rolelease.SideService, sessionB, atService)
	s.w.Notes.Put(0, bus.RoleGroupRest, roles.Group{Side: roles.GroupListener, Number: 9})
	s.w.Notes.Put(1, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 9, StartedAt: start, Goal: roles.GroupService, Read: []uint64{1}})
	return s
}

// isWhole says whether the group is on the side to with everything that lay unread on either one, and with this holder.
func (s *stage) isWhole(to rolelease.Side, who string) {
	s.t.Helper()
	s.stays(to)
	mail := s.w.Side(to).Mail()
	var ids []string
	for _, e := range mail {
		if to != rolelease.SideListener || !s.group().Place.Done(e.Sequence, e.At, e.StoredID) {
			ids = append(ids, e.ID)
		}
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"here", "there"}) {
		s.fail("at the %s wait %v", to, ids)
	}
	if h, _ := s.w.Side(to).Holder(builder); holderOf(h) != who {
		s.fail("%q holds the role at the %s, and not %q", holderOf(h), to, who)
	}
}

var epochs = []struct {
	atListener, atService uint64
	holder                string
}{{5, 4, sessionA}, {4, 5, sessionB}, {5, 5, ""}}

func (s *stage) runs(r *runner) rolemove.Decision {
	for range 4000 {
		if s.step(r) {
			return r.last
		}
	}
	s.fail("the mover does not end")
	return r.last
}

func TestTwoDifferentRecordsAreMendedByAMove(t *testing.T) {
	t.Parallel()
	for _, to := range sides {
		for _, c := range epochs {
			s := apart(t, c.atListener, c.atService)
			before := [2]rolemove.CutoffValue{}
			for i, side := range sides {
				before[i] = s.w.Side(side).Cutoff(s.w.Side(side).MailStore(builder))
			}
			r := s.start(to)
			s.until(r, record(roles.GroupSide(other(to))))
			for i, side := range sides {
				if e := rolemovetest.NewMessage(builder, sender, "a late one", s.now); s.w.Side(side).Send(e, before[i].Revision).State != rolemove.WriteRefused {
					s.fail("the %s takes a late write before step 1", side)
				}
			}
			s.until(r, atStep(rolemove.StepClean))
			opened := s.waiting(to)
			if slices.Sort(opened); !slices.Equal(opened, []string{"here", "there"}) {
				s.fail("the %s opens with %v", to, opened)
			}
			if d := s.runs(r); d.End != rolemove.EndDone {
				s.fail("to the %s: %q, %s", to, d.End, d.Cause)
			}
			s.isWhole(to, c.holder)
			if h, _ := s.w.Side(to).Holder(builder); h.Lease.Epoch != max(c.atListener, c.atService) {
				s.fail("the epoch is %d", h.Lease.Epoch)
			}
		}
	}
}

// TestNobodyHoldsARoleThatOneSideReleased has one epoch on both sides, and the holder at the service has released the role.
// Nobody can say what came last, so the session at the listener keeps nothing. It hears that at its next call, and can
// claim the role again under a higher epoch.
func TestNobodyHoldsARoleThatOneSideReleased(t *testing.T) {
	t.Parallel()
	for _, to := range sides {
		s := apart(t, 5, 5)
		_, revision := s.w.Service.Holder(builder)
		s.w.Service.SetHolder(rolemove.Holder{Lease: rolelease.Lease{Role: builder, Epoch: 5, ReleasedAt: s.now}}, revision)
		if d := s.runs(s.start(to)); d.End != rolemove.EndDone {
			s.fail("to the %s: %q, %s", to, d.End, d.Cause)
		}
		s.isWhole(to, "")
		for _, side := range sides {
			if h, _ := s.w.Side(side).Holder(builder); holderOf(h) != "" {
				s.fail("after the move to the %s, %q holds the role at the %s", to, holderOf(h), side)
			}
		}
		s.observe()
		s.claim(sessionA, to)
		if h, _ := s.w.Side(to).Holder(builder); holderOf(h) != sessionA || h.Lease.Epoch <= 5 {
			s.fail("after its claim at the %s, %q holds the role under the epoch %d", to, holderOf(h), h.Lease.Epoch)
		}
	}
}

// TestTwoRecordsOfTheSmallGroupHoldNoMoveBack has two different records of the small group under one number. As long as
// both name the same roles, each group moves to either side.
func TestTwoRecordsOfTheSmallGroupHoldNoMoveBack(t *testing.T) {
	t.Parallel()
	small := rolelease.Role{Project: "ACME", Name: "of-the-small-group"}
	for group, moves := range map[string]rolelease.Role{bus.RoleGroupRest: builder, bus.RoleGroupSmall: small} {
		for _, to := range sides {
			for _, second := range [][]string{{small.Key()}, {}} {
				s := newStage(t)
				s.w.Group = group
				for store := range 2 {
					s.w.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupSide(other(to)), Number: 1})
				}
				s.w.Notes.Put(0, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 9, Roles: []string{small.Key()}})
				s.w.Notes.Put(1, bus.RoleGroupSmall, roles.Group{
					Side: roles.GroupService, Number: 9, Roles: second, StartedAt: start, Goal: roles.GroupService, Read: []uint64{1},
				})
				s.put(other(to), moves, "one")
				d := s.runs(s.start(to))
				if len(second) == 0 {
					if d.End != rolemove.EndBlocked || !strings.Contains(d.Cause, fmt.Sprintf("%q and []", []string{small.Key()})) {
						s.fail("the group %s to the %s with two lists: %q, %s", group, to, d.End, d.Cause)
					}
					continue
				}
				if got := s.w.Notes.Group(group); d.End != rolemove.EndDone || got.Side != roles.GroupSide(to) {
					s.fail("the group %s to the %s: %q, %s, and the record says %+v", group, to, d.End, d.Cause, got)
				}
				if got := s.waiting(to); !slices.Equal(got, []string{"one"}) {
					s.fail("the group %s is at the %s, and there wait %v", group, to, got)
				}
			}
		}
	}
}

func TestAMoverIsKilledWhileItMendsTwoDifferentRecords(t *testing.T) {
	t.Parallel()
	for _, to := range sides {
		for name, fate := range fates {
			t.Run(fmt.Sprintf("to the %s, the write %s", to, name), func(t *testing.T) {
				t.Parallel()
				for _, goal := range sides {
					for _, c := range epochs {
						for i := 0; ; i++ {
							s := apart(t, c.atListener, c.atService)
							r := s.start(to)
							for !(r.waits && r.sent == i) && !s.step(r) {
							}
							if !r.waits {
								break
							}
							s.fate(fate)
							s.step(r)
							s.w.Fate = nil
							for s.w.Late() > 0 {
								s.w.Land(0)
							}
							s.now = s.now.Add(3 * time.Second)
							for range 2 {
								if d := s.runs(s.start(goal)); d.End != rolemove.EndDone {
									s.fail("killed at write %d, the start to the %s ends with %q: %s", i, goal, d.End, d.Cause)
								}
							}
							if d := s.runs(s.start(other(goal))); d.End != rolemove.EndDone {
								s.fail("the last start: %q, %s", d.End, d.Cause)
							}
							s.isWhole(other(goal), c.holder)
							if s.failed {
								return
							}
						}
					}
				}
			})
		}
	}
}

func TestTwoStartsMendTwoDifferentRecordsOnce(t *testing.T) {
	t.Parallel()
	for _, goals := range [][2]rolelease.Side{{sides[0], sides[0]}, {sides[0], sides[1]}, {sides[1], sides[0]}, {sides[1], sides[1]}} {
		t.Run(fmt.Sprintf("to the %s and the %s", goals[0], goals[1]), func(t *testing.T) {
			t.Parallel()
			for apartBy := range 80 {
				for _, c := range epochs {
					s := apart(t, c.atListener, c.atService)
					movers := []*runner{s.start(goals[0])}
					for range apartBy {
						s.step(movers[0])
					}
					movers = append(movers, s.start(goals[1]))
					late := 0
					s.w.Fate = func(rolemove.Action) rolemovetest.Fate {
						if late++; late%17 == 0 {
							return rolemovetest.Late
						}
						return rolemovetest.Arrives
					}
					for turn := 0; len(movers) > 0 && turn < 9000; turn++ {
						if i := turn % len(movers); s.step(movers[i]) {
							movers = slices.Delete(movers, i, i+1)
						}
					}
					s.w.Fate = nil
					for s.w.Late() > 0 {
						s.w.Land(0)
					}
					s.now = s.now.Add(3 * time.Second)
					d := s.runs(s.start(goals[1]))
					if d.End != rolemove.EndDone || len(movers) > 0 {
						s.fail("%d steps apart: %q, %s", apartBy, d.End, d.Cause)
					}
					if d.Alarm {
						s.runs(s.start(other(goals[1])))
						d = s.runs(s.start(goals[1]))
					}
					if d.Alarm {
						s.fail("after a move there and back: %s", d.Cause)
					}
					s.isWhole(goals[1], c.holder)
					if s.failed {
						return
					}
				}
			}
		})
	}
}

// TestAStopGivenUpAfterTwoRecordsLeavesAMoveToDo kills the mover of two different records in its stop. The side that it
// left serves again then, and what senders stored on the other one waits there for a move that opens it.
func TestAStopGivenUpAfterTwoRecordsLeavesAMoveToDo(t *testing.T) {
	t.Parallel()
	for _, to := range sides {
		s := apart(t, 10, 20)
		s.stops(s.start(to))
		s.check()
		s.now = s.now.Add(2 * time.Second)
		s.giveUp()
		s.stays(other(to))
		says := "1 messages wait unread on the side " + string(to)
		if got := s.status(); !strings.Contains(got.Difference, says) {
			s.fail("the status says %+v", got)
		}
		if d := s.runs(s.start(other(to))); d.End != rolemove.EndDone || !d.Alarm || !strings.Contains(d.Cause, says) {
			s.fail("a start to the %s: %q, %s", other(to), d.End, d.Cause)
		}
		if d := s.runs(s.start(to)); d.End != rolemove.EndDone || d.Alarm {
			s.fail("a start to the %s: %q, %s", to, d.End, d.Cause)
		}
		s.isWhole(to, sessionB)
		if got := s.status(); got.Difference != "" {
			s.fail("after the move the status says %+v", got)
		}
	}
}

func TestWhatASideTookBeforeTheFirstStoreWasLostStays(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	s.until(r, func(d rolemove.Decision) bool {
		return record(roles.GroupService)(d) && first(d).Note.Store == 1
	})
	s.put(rolelease.SideService, builder, "new")
	s.w.Notes.Answer(0, rolemove.ReadMissing)
	r = s.start(rolelease.SideService)
	r.State.FirstGone = true
	if d := s.runs(r); d.End != rolemove.EndDone || !d.Alarm || !strings.Contains(d.Cause, "1 messages wait unread on the side service") {
		s.fail("%q: %s", d.End, d.Cause)
	}
	for _, group := range []string{bus.RoleGroupRest, bus.RoleGroupSmall} {
		s.w.Notes.PutText(0, group, nil)
	}
	if d := s.runs(s.start(rolelease.SideService)); d.End != rolemove.EndDone || d.Alarm {
		s.fail("%q: %s", d.End, d.Cause)
	}
	got := s.waiting(rolelease.SideService)
	if slices.Sort(got); !slices.Equal(got, []string{"m2", "new"}) {
		s.fail("at the service wait %v", got)
	}
}

// TestThePersonOfANewerHolderStaysAtTheService has the newer holder at the service. Its record goes to the listener first,
// which does not learn the person from it.
func TestThePersonOfANewerHolderStaysAtTheService(t *testing.T) {
	t.Parallel()
	s := apart(t, 4, 5)
	h, revision := s.w.Service.Holder(builder)
	holder := *h.Lease.Holder
	holder.Principal = "digest"
	h.Lease.Holder = &holder
	s.w.Service.SetHolder(h, revision)
	if d := s.runs(s.start(rolelease.SideService)); d.End != rolemove.EndDone {
		s.fail("%q: %s", d.End, d.Cause)
	}
	if got, _ := s.w.Service.Holder(builder); holderOf(got) != sessionB || got.Lease.Holder.Principal != "digest" {
		s.fail("there stands %+v", got.Lease.Holder)
	}
}

func TestALateWriteOfAHolderDoesNotOutliveItsStart(t *testing.T) {
	t.Parallel()
	for _, goal := range sides {
		s := apart(t, 4, 5)
		first, second := s.start(rolelease.SideService), s.start(goal)
		s.until(first, writes(rolemove.ActionHolder))
		s.fate(rolemovetest.Late)
		s.act(first)
		s.w.Fate = nil
		if d := s.runs(second); d.End != rolemove.EndDone {
			s.fail("%q: %s", d.End, d.Cause)
		}
		if r := s.w.Land(0); r.State != rolemove.WriteRefused {
			s.fail("the late holder: %+v", r)
		}
	}
}

func TestAnEndInTheLogIsToldWhereTheOtherSideIsLeft(t *testing.T) {
	t.Parallel()
	s := apart(t, 4, 5)
	s.mark("here")
	if d := s.runs(s.start(rolelease.SideListener)); d.End != rolemove.EndDone {
		t.Fatalf("%q: %s", d.End, d.Cause)
	}
	told := s.w.Listener.Told()
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"there"}) || len(told) != 1 {
		t.Fatalf("there wait %v, and the senders heard %v", got, told)
	}
}

func TestANumberNeverGoesOverALostCutoffOfTheHolders(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	late := s.start(rolelease.SideService)
	s.until(late, func(d rolemove.Decision) bool {
		return first(d).Kind == rolemove.ActionCutoff && first(d).Cutoff.Store == s.w.Service.HolderStore()
	})
	if d := s.runs(s.start(rolelease.SideService)); d.End != rolemove.EndDone {
		t.Fatalf("%q: %s", d.End, d.Cause)
	}
	for range 3 {
		s.w.Service.LoseCutoff(s.w.Service.HolderStore())
	}
	if d := s.runs(late); d.End != rolemove.EndSuperseded {
		s.fail("the late mover ends with %q: %s", d.End, d.Cause)
	}
	if c := s.w.Service.Cutoff(s.w.Service.HolderStore()); c.Number != 0 {
		s.fail("the late mover has written its number: %+v", c)
	}
}
