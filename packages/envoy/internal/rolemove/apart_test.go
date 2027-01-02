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
	s.has(to, "here", "there")
	if h, _ := s.w.Side(to).Holder(builder); holderOf(h) != who {
		s.fail("%q holds the role at the %s, and not %q", holderOf(h), to, who)
	}
}

// has says whether the group is on the side to, and these messages alone wait there. A copy lies in the log twice if its
// first write comes once the log has forgotten its id.
func (s *stage) has(to rolelease.Side, want ...string) {
	s.t.Helper()
	s.stays(to)
	got := s.waiting(to)
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		s.fail("at the %s wait %v, and not %v", to, got, want)
	}
}

// afterAMove is a stage where a move to the side at is finished, and m2 and m3 wait there as its copies. Then the two
// stores hold different records under one number. Both name that side, and one shows the start of a way back.
func afterAMove(t *testing.T, at rolelease.Side) *stage {
	t.Helper()
	s := served(t, other(at), 2)
	if d := s.finish(s.start(at)); d.End != rolemove.EndDone {
		t.Fatalf("the first move ended with %q: %s", d.End, d.Cause)
	}
	s.differ(at)
	return s
}

// differ puts two different records under one number into the stores. Both name the side that serves, and one shows the
// start of a way back.
func (s *stage) differ(at rolelease.Side) {
	s.now = s.now.Add(time.Hour)
	g := s.group()
	g.Number++
	s.w.Notes.Put(0, bus.RoleGroupRest, g)
	g.StartedAt, g.Goal = s.now.UTC().Truncate(time.Millisecond), roles.GroupSide(other(at))
	s.w.Notes.Put(1, bus.RoleGroupRest, g)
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

// TestAStartAfterTwoRecordsNamesEachRoleThatOneSideReleased has a role that a session holds on one side. The mover names
// it with that session where the other side says that it was released since. A claim that came after the release, or that a
// release under a higher epoch answers, leaves nothing to ask.
func TestAStartAfterTwoRecordsNamesEachRoleThatOneSideReleased(t *testing.T) {
	t.Parallel()
	role := rolelease.Role{Project: "ACME", Name: "reviewer"}
	held := func(epoch uint64) *rolelease.Lease {
		return &rolelease.Lease{Role: role, Epoch: epoch, Holder: &rolelease.Holder{Session: sessionB, ClaimedAt: start}}
	}
	released := func(epoch uint64, after time.Duration) *rolelease.Lease {
		return &rolelease.Lease{Role: role, Epoch: epoch, ReleasedAt: start.Add(after)}
	}
	for name, c := range map[string]struct {
		listener, service *rolelease.Lease
		want              string
	}{
		"released at the listener": {released(1, time.Minute), held(2), "the session " + sessionB +
			" holds the role ACME.reviewer by its claim at the side service, and the side listener has its release of " + start.Add(time.Minute).Format(time.RFC3339)},
		"released at the service": {held(2), released(1, time.Minute), "the session " + sessionB +
			" holds the role ACME.reviewer by its claim at the side listener, and the side service has its release of " + start.Add(time.Minute).Format(time.RFC3339)},
		"unknown to the listener": {nil, held(2), "the session " + sessionB +
			" holds the role ACME.reviewer by its claim at the side service, and the side listener has nothing of the role"},
		"released while the clocks differ": {released(1, -9*time.Second), held(2), "the session " + sessionB +
			" holds the role ACME.reviewer by its claim at the side service, and the side listener has its release of " + start.Add(-9*time.Second).Format(time.RFC3339)},
		"unknown to the service":             {held(2), nil, ""},
		"claimed after the release":          {released(1, -time.Minute), held(2), ""},
		"released under the higher epoch":    {released(2, time.Minute), held(1), ""},
		"released under the same epoch":      {released(2, time.Minute), held(2), ""},
		"held on both sides":                 {held(1), held(2), ""},
		"released on both sides":             {released(1, time.Minute), released(2, time.Minute), ""},
		"released at the listener by a move": {released(2, time.Hour), held(2), ""},
	} {
		for _, to := range sides {
			s := apart(t, 5, 5)
			for i, lease := range []*rolelease.Lease{c.listener, c.service} {
				if lease != nil {
					s.w.Side(sides[i]).SetHolder(rolemove.Holder{RenewedAt: s.now, Lease: *lease}, 0)
				}
			}
			d := s.runs(s.start(to))
			if d.End != rolemove.EndDone {
				s.fail("%s, to the %s: %q, %s", name, to, d.End, d.Cause)
			}
			var got []string
			for _, disputed := range d.State.Disputed {
				got = append(got, disputed.String())
			}
			if strings.Join(got, "\n") != c.want {
				s.fail("%s, to the %s: the mover names %q, and not %q", name, to, got, c.want)
			}
			if h, _ := s.w.Side(to).Holder(role); c.want != "" && holderOf(h) != sessionB {
				s.fail("%s, to the %s: %q holds the role", name, to, holderOf(h))
			}
		}
	}
}

// TestTwoRecordsOfTheSmallGroup has two different records of the small group under one number. The list of the one that a
// move wrote counts. A role that only the other one names belongs to the rest, and its mail stays with the rest.
func TestTwoRecordsOfTheSmallGroup(t *testing.T) {
	t.Parallel()
	small, late := rolelease.Role{Project: "ACME", Name: "of-the-small-group"}, rolelease.Role{Project: "ACME", Name: "of-the-other-list"}
	try := func(group string, to rolelease.Side, store int, list []string, isMove bool) {
		s := newStage(t)
		s.w.Group = group
		record := roles.Group{Side: roles.GroupService, Number: 9, Roles: []string{small.Key()}}
		if isMove {
			record.StartedAt, record.Goal, record.Read = start, roles.GroupService, []uint64{1}
		}
		for store := range 2 {
			s.w.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupSide(other(to)), Number: 1})
		}
		s.w.Notes.Put(store, bus.RoleGroupSmall, record)
		beside := roles.Group{Side: roles.GroupListener, Number: 9, Roles: list, LeasesLostAt: start.Add(-time.Hour), RestoredAt: start.Add(-time.Minute)}
		s.w.Notes.Put(1-store, bus.RoleGroupSmall, beside)
		moves := builder
		if group == bus.RoleGroupSmall {
			moves = small
		}
		s.put(other(to), moves, "one")
		s.put(other(to), late, "two")
		d, isSame := s.runs(s.start(to)), slices.Equal(list, record.Roles)
		name := fmt.Sprintf("the group %s to the %s, with %v beside the list in the store %d, a move: %v", group, to, list, store, isMove)
		switch {
		case !isMove && !isSame:
			if d.End != rolemove.EndBlocked || !strings.Contains(d.Cause, fmt.Sprintf("%q", record.Roles)) || !strings.Contains(d.Cause, fmt.Sprintf("%q", list)) {
				s.fail("%s: %q, %s", name, d.End, d.Cause)
			}
			return
		case !isMove && group == bus.RoleGroupSmall:
			if d.End != rolemove.EndOperator {
				s.fail("%s: %q, %s", name, d.End, d.Cause)
			}
			return
		}
		if got := s.w.Notes.Group(group); d.End != rolemove.EndDone || got.Side != roles.GroupSide(to) || group == bus.RoleGroupSmall && !slices.Equal(got.Roles, record.Roles) {
			s.fail("%s: %q, %s, and the record says %+v", name, d.End, d.Cause, got)
		}
		if got := s.w.Notes.Group(group); group == bus.RoleGroupSmall && (!got.LeasesLostAt.Equal(beside.LeasesLostAt) || !got.RestoredAt.Equal(beside.RestoredAt)) {
			s.fail("%s: the later loss is gone: %+v", name, got)
		}
		says := strings.Contains(d.Cause, fmt.Sprintf("%q", record.Roles)) && strings.Contains(d.Cause, fmt.Sprintf("%q", list)) && strings.Contains(d.Cause, "change-group has to run again")
		if d.Alarm == isSame || says == isSame || isSame && d.Cause != "" {
			s.fail("%s: the end says %q", name, d.Cause)
		}
		if got := s.waiting(to); !slices.Contains(got, "one") {
			s.fail("%s: at the %s wait %v", name, to, got)
		}
		if rest := rolelease.Side(s.group().Side); !slices.Contains(s.waiting(rest), "two") {
			s.fail("%s: the rest is at the %s, and there wait %v", name, rest, s.waiting(rest))
		}
	}
	for _, group := range []string{bus.RoleGroupRest, bus.RoleGroupSmall} {
		for _, to := range sides {
			for store := range 2 {
				for _, list := range [][]string{{small.Key()}, {late.Key()}, {small.Key(), late.Key()}} {
					try(group, to, store, list, true)
					try(group, to, store, list, false)
				}
			}
		}
	}
}

func TestAMoverIsKilledWhileItMendsTwoDifferentRecords(t *testing.T) {
	t.Parallel()
	killedInEachWrite(t, func(t *testing.T, i int) *stage {
		c := epochs[i%len(epochs)]
		return apart(t, c.atListener, c.atService)
	}, func(s *stage, i int, to rolelease.Side) { s.isWhole(to, epochs[i%len(epochs)].holder) })
}

func TestAMoverIsKilledWhileItMendsTheRecordsAfterAFinishedMove(t *testing.T) {
	t.Parallel()
	killedInEachWrite(t, func(t *testing.T, i int) *stage {
		return afterAMove(t, sides[i%len(sides)])
	}, func(s *stage, _ int, to rolelease.Side) { s.has(to, "m2", "m3") })
}

// killedInEachWrite has a mover killed in each of its writes, and then starts towards either side, one after the other.
func killedInEachWrite(t *testing.T, stageOf func(t *testing.T, i int) *stage, isWhole func(s *stage, i int, to rolelease.Side)) {
	for _, to := range sides {
		for name, fate := range fates {
			t.Run(fmt.Sprintf("to the %s, the write %s", to, name), func(t *testing.T) {
				t.Parallel()
				for g, goal := range sides {
					for i := 0; ; i++ {
						s := stageOf(t, i+g)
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
						isWhole(s, i+g, other(goal))
						if s.failed {
							return
						}
					}
				}
			})
		}
	}
}

func TestTheCopiesOfAFinishedMoveOutliveTwoRecords(t *testing.T) {
	t.Parallel()
	for _, at := range sides {
		for _, to := range sides {
			s := afterAMove(t, at)
			if d := s.runs(s.start(to)); d.End != rolemove.EndDone {
				s.fail("to the %s: %q, %s", to, d.End, d.Cause)
			}
			if got := s.waiting(to); len(got) != 2 {
				s.fail("a copy lies there twice: %v", got)
			}
			s.has(to, "m2", "m3")
		}
	}
}

// TestTheMailOfAFinishedMoveOutlivesRecordsOfAnySide has records that were written by hand, so each can name either side,
// whichever one has the mail. One of them shows a start, and the other one can have lost the place.
func TestTheMailOfAFinishedMoveOutlivesRecordsOfAnySide(t *testing.T) {
	t.Parallel()
	for _, at := range sides {
		for _, named := range [][2]rolelease.Side{
			{rolelease.SideListener, rolelease.SideListener}, {rolelease.SideListener, rolelease.SideService},
			{rolelease.SideService, rolelease.SideListener}, {rolelease.SideService, rolelease.SideService},
		} {
			for started := range named {
				for i, to := range slices.Concat(sides, sides) {
					s := served(t, other(at), manyUnread)
					want := s.waiting(other(at))
					if d := s.finish(s.start(at)); d.End != rolemove.EndDone {
						t.Fatalf("the first move ended with %q: %s", d.End, d.Cause)
					}
					s.now = s.now.Add(time.Hour)
					was, hasPlaces := s.group(), i < len(sides)
					for store, side := range named {
						g := was
						g.Number, g.Side = was.Number+1, roles.GroupSide(side)
						if store == started {
							g.StartedAt, g.Goal = s.now.UTC().Truncate(time.Millisecond), roles.GroupSide(other(side))
						} else if !hasPlaces {
							g.Place = rolelease.Place{}
						}
						s.w.Notes.Put(store, bus.RoleGroupRest, g)
					}
					if d := s.runs(s.start(to)); d.End != rolemove.EndDone {
						s.fail("%s: %q, %s", to, d.End, d.Cause)
					}
					if got := s.waiting(to); !slices.Equal(got, want) {
						s.fail("the mail lay at the %s, the records name %v, store %d shows a start, both have the place: %v, at the %s wait %v", at, named, started, hasPlaces, to, got)
					}
					s.stays(to)
				}
			}
		}
	}
}

// TestACopyThatHasEndedComesNotBackAfterTwoRecords has an end of m2 that the side has noted and not told yet. The sender
// hears of it once, from the side or from the mover. Of a receipt nobody hears.
func TestACopyThatHasEndedComesNotBackAfterTwoRecords(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at    rolelease.Side
		ends  func(*stage)
		hears int
	}{
		"at the service": {rolelease.SideService, func(s *stage) {
			s.w.Service.Change(isID("m2"), func(e *rolemove.Message, _ uint64) { e.Outcome = outcome(*e, rolelease.EndExpired, s.now) })
		}, 1},
		"read at the service": {rolelease.SideService, func(s *stage) {
			s.w.Service.Change(isID("m2"), func(e *rolemove.Message, _ uint64) { e.Outcome = outcome(*e, rolelease.EndConfirmed, s.now) })
		}, 0},
		"at the listener": {rolelease.SideListener, func(s *stage) { s.mark("m2") }, 1},
	} {
		s := afterAMove(t, c.at)
		c.ends(s)
		if d := s.runs(s.start(c.at)); d.End != rolemove.EndDone {
			s.fail("%s: %q, %s", name, d.End, d.Cause)
		}
		s.finishEnds(rolelease.SideService)
		s.has(c.at, "m3")
		if told := s.w.Listener.Told(); len(told) != c.hears {
			s.fail("%s: the senders heard %+v", name, told)
		}
	}
}

// TestAVoidCopyStaysVoidAfterTwoRecords has m2 read at the service once its copy for the way back stood. The service knows
// that end under the id of its own copy alone, so only the place in the records says that the copy in the log is void.
func TestAVoidCopyStaysVoidAfterTwoRecords(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, manyUnread)
	s.ends(s.start(rolelease.SideService), rolemove.EndDone)
	r := s.start(rolelease.SideListener)
	s.until(r, writes(rolemove.ActionHolder))
	s.give(rolelease.SideService)
	s.confirm(s.mail[1])
	s.finishEnds(rolelease.SideService)
	s.ends(r, rolemove.EndDone)
	if void := s.group().Place.Void; len(void) != 1 {
		s.fail("the record names %v as void", void)
	}
	s.differ(rolelease.SideListener)
	if d := s.runs(s.start(rolelease.SideListener)); d.End != rolemove.EndDone {
		s.fail("%q, %s", d.End, d.Cause)
	}
	if got := s.waiting(rolelease.SideListener); len(got) != manyUnread-1 || slices.Contains(got, "m2") {
		s.fail("what was read waits again: %v", got)
	}
}

// TestTheCopiesOfAnUnfinishedMoveGoWhereBothRecordsNameTheOtherSide has a try that was killed after its copies. The side
// that both records name goes on, and m2 is read there. What the listeners are done with can also have moved, so from there
// it comes a second time.
func TestTheCopiesOfAnUnfinishedMoveGoWhereBothRecordsNameTheOtherSide(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 2)
		r := s.start(other(from))
		for copied := ""; copied != "m3"; {
			s.step(r)
			s.check()
			if got := s.w.Side(other(from)).Mail(); len(got) > 0 {
				copied = got[len(got)-1].ID
			}
		}
		s.now = s.now.Add(time.Minute)
		s.giveUp()
		s.check()
		s.give(from)
		s.confirm(s.mail[1])
		s.finishEnds(rolelease.SideService)
		g := s.group()
		g.Number++
		g.StartedAt, g.Goal = s.now.UTC().Truncate(time.Millisecond), roles.GroupSide(other(from))
		s.w.Notes.Put(0, bus.RoleGroupRest, g)
		g.StartedAt, g.Goal = time.Time{}, ""
		s.w.Notes.Put(1, bus.RoleGroupRest, g)
		if d := s.runs(s.start(other(from))); d.End != rolemove.EndDone {
			s.fail("from the %s: %q, %s", from, d.End, d.Cause)
		}
		s.has(other(from), map[rolelease.Side][]string{rolelease.SideListener: {"m2", "m3"}, rolelease.SideService: {"m3"}}[from]...)
	}
}

// TestALateCopyOfARepairNeverLands has a copy for the side that then serves, whose write has no answer. Its message can be
// read there before that write arrives.
func TestALateCopyOfARepairNeverLands(t *testing.T) {
	t.Parallel()
	for _, at := range sides {
		s := afterAMove(t, at)
		r := s.start(at)
		s.until(r, writes(rolemove.ActionCopy))
		s.fate(rolemovetest.Late)
		s.act(r)
		s.w.Fate = nil
		s.until(r, atStep(rolemove.StepCutReceiving))
		for s.w.Late() > 0 {
			if got := s.w.Land(0); got.State != rolemove.WriteRefused {
				s.fail("the late copy for the %s: %+v", other(at), got)
			}
		}
		if d := s.runs(r); d.End != rolemove.EndDone {
			s.fail("%q: %s", d.End, d.Cause)
		}
		s.has(at, "m2", "m3")
	}
}

func TestARepairWaitsForAWholeReadingOfTheSideThatServed(t *testing.T) {
	t.Parallel()
	for _, at := range sides {
		for _, isShort := range []bool{true, false} {
			s := afterAMove(t, at)
			r := s.start(at)
			s.until(r, writes(rolemove.ActionCutoff))
			for side, asked := changed(r, at), false; !s.step(r); {
				if isShort || !asked {
					asked = true
					side.change = func(read *rolemove.SideRead) { read.Positions[0].Listed++ }
				}
			}
			if isShort {
				if r.last.End != rolemove.EndBlocked || !strings.Contains(r.last.Cause, "the leader lists") {
					s.fail("%q: %s", r.last.End, r.last.Cause)
				}
				continue
			}
			if r.last.End != rolemove.EndDone {
				s.fail("%q: %s", r.last.End, r.last.Cause)
			}
			s.has(at, "m2", "m3")
		}
	}
}

func TestTwoStartsMendTwoDifferentRecordsOnce(t *testing.T) {
	t.Parallel()
	for _, goals := range [][2]rolelease.Side{{sides[0], sides[0]}, {sides[0], sides[1]}, {sides[1], sides[0]}, {sides[1], sides[1]}} {
		t.Run(fmt.Sprintf("to the %s and the %s", goals[0], goals[1]), func(t *testing.T) {
			t.Parallel()
			for apartBy := range 80 {
				c := epochs[apartBy%len(epochs)]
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

// TestWhatTheServiceKnowsOfANewerHolderStays has the newer holder at the service. Its record goes to the listener first,
// which learns neither the person from it nor the context, and can learn by itself what the holder sees.
func TestWhatTheServiceKnowsOfANewerHolderStays(t *testing.T) {
	t.Parallel()
	for _, learns := range []bool{false, true} {
		s, project, context := apart(t, 4, 5), "ACME", strings.Repeat("ab", 32)
		sees := func(side rolelease.Side, context string) {
			h, revision := s.w.Side(side).Holder(builder)
			holder := *h.Lease.Holder
			holder.Context, holder.Sees = context, rolelease.Visibility{Known: true, Projects: []string{project}}
			if side == rolelease.SideService {
				holder.Principal = "digest"
			}
			h.Lease.Holder = &holder
			s.w.Side(side).SetHolder(h, revision)
		}
		sees(rolelease.SideService, context)
		r := s.start(rolelease.SideService)
		s.until(r, atStep(rolemove.StepCutReceiving))
		if learns {
			project = "BETA"
			sees(rolelease.SideListener, "")
		}
		if d := s.runs(r); d.End != rolemove.EndDone {
			s.fail("%q: %s", d.End, d.Cause)
		}
		got, _ := s.w.Service.Holder(builder)
		if h := got.Lease.Holder; holderOf(got) != sessionB || h.Principal != "digest" || h.Context != context || !slices.Equal(h.Sees.Projects, []string{project}) {
			s.fail("there stands %+v", h)
		}
	}
}

// TestALateWriteOfAHolderDoesNotOutliveItsStart has two starts that chose the same number in the same second. The holder
// that the first one writes arrives once the second one has written step 1 and another session has claimed the role.
func TestALateWriteOfAHolderDoesNotOutliveItsStart(t *testing.T) {
	t.Parallel()
	for _, goal := range sides {
		s, claims := apart(t, 4, 5), sessionA
		if goal == rolelease.SideListener {
			s, claims = apart(t, 5, 4), sessionB
		}
		one, two := s.start(goal), s.start(goal)
		s.until(two, writes(rolemove.ActionCutoff))
		s.until(one, writes(rolemove.ActionCutoff))
		if one.State.Number != two.State.Number {
			s.fail("the starts have the numbers %d and %d", one.State.Number, two.State.Number)
		}
		s.until(one, writes(rolemove.ActionHolder))
		s.fate(rolemovetest.Late)
		s.act(one)
		s.w.Fate = nil
		s.until(two, atStep(rolemove.StepCutReceiving))
		s.observe()
		s.claim(claims, other(goal))
		if r := s.w.Land(0); r.State != rolemove.WriteRefused {
			s.fail("the late holder: %+v", r)
		}
		if d := s.runs(two); d.End != rolemove.EndDone {
			s.fail("%q: %s", d.End, d.Cause)
		}
		s.isWhole(goal, claims)
	}
}

func TestOfTwoRecordsTheLaterLossCounts(t *testing.T) {
	t.Parallel()
	for later := range 2 {
		s := apart(t, 4, 5)
		for store, g := range s.stored() {
			age := time.Hour
			if store == later {
				age = time.Minute
			}
			g.LeasesLostAt, g.RestoredAt = start.Add(-2*age), start.Add(-age)
			s.w.Notes.Put(store, bus.RoleGroupRest, g)
		}
		s.until(s.start(rolelease.SideService), atStep(rolemove.StepCutReceiving))
		for store, g := range s.stored() {
			if !g.LeasesLostAt.Equal(start.Add(-2*time.Minute)) || !g.RestoredAt.Equal(start.Add(-time.Minute)) {
				s.fail("with the later loss in the store %d, the store %d says %+v", later, store, g)
			}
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
