package rolemove_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

var sides = []rolelease.Side{rolelease.SideListener, rolelease.SideService}

func other(side rolelease.Side) rolelease.Side {
	if side == rolelease.SideListener {
		return rolelease.SideService
	}
	return rolelease.SideListener
}

// served is a stage where the side from serves the group: a session holds the role, one message was read there, and the
// other ones wait.
func served(t *testing.T, from rolelease.Side, waiting int) *stage {
	t.Helper()
	s := newStage(t)
	if from == rolelease.SideService {
		if d := s.finish(s.start(from)); d.End != rolemove.EndDone {
			t.Fatalf("the first move ended with %q: %s", d.End, d.Cause)
		}
	}
	s.claim(sessionA, from)
	s.send(from)
	s.give(from)
	s.confirm(s.mail[0])
	s.finishEnds(rolelease.SideService)
	for range waiting {
		s.send(from)
	}
	s.check()
	s.opens, s.stopped = 0, 0
	return s
}

func (s *stage) claim(who string, side rolelease.Side) {
	s.now = s.now.Add(time.Millisecond)
	s.beginRole(rolelease.ActClaim, who, side)
	a := s.acts[len(s.acts)-1]
	s.writeRole(a)
	s.look(a)
}

func (s *stage) send(side rolelease.Side) *letter {
	s.now = s.now.Add(time.Millisecond)
	l := s.newLetter()
	s.beginSend(l, side)
	s.writeSend(s.acts[len(s.acts)-1], true)
	return l
}

func (s *stage) waiting(side rolelease.Side) []string {
	var ids []string
	for _, e := range s.w.Side(side).Mail() {
		if side != rolelease.SideListener || !s.group().Place.Done(e.Sequence, e.At, e.StoredID) {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

func TestAMoveTakesTheUnreadMessagesAndTheHolder(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 3)
			s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "the lane", Through: 1, Open: true})
			before, _ := s.w.Side(from).Holder(builder)
			to := other(from)
			began := s.now
			if d := s.finish(s.start(to)); d.End != rolemove.EndDone || d.Alarm || s.stopped != 1 {
				t.Fatalf("the move ended with %q after %d stops: %s", d.End, s.stopped, d.Cause)
			}
			if got := s.waiting(to); !slices.Equal(got, []string{"m2", "m3", "m4"}) {
				t.Errorf("at the side %s wait %v", to, got)
			}
			after, _ := s.w.Side(to).Holder(builder)
			if x, y := before.Lease, after.Lease; x.Epoch != y.Epoch || x.Holder.Session != y.Holder.Session || !x.Holder.ClaimedAt.Equal(y.Holder.ClaimedAt) {
				t.Errorf("the holder %+v became %+v", x, y)
			}
			if left, _ := s.w.Side(from).Holder(builder); left.Lease.Holder != nil || left.Lease.Epoch != before.Lease.Epoch {
				t.Errorf("the side that the group left still says %+v", left.Lease)
			}
			g := s.w.Notes.Group(bus.RoleGroupRest)
			if g.Side != roles.GroupSide(to) || !g.StartedAt.IsZero() || g.Goal != "" || g.Read != nil {
				t.Errorf("the record says %+v", g)
			}
			if took := s.now.Sub(began); took < 10*time.Minute {
				t.Errorf("the second look came after %s", took)
			}
			lane := s.w.Listener.Lane("the lane")
			if from == rolelease.SideListener && (lane.Open || lane.Through <= 1) || from == rolelease.SideService && lane.Through != 1 {
				t.Errorf("the lane says %+v", lane)
			}
			if from == rolelease.SideService && len(s.w.Service.Mail()) > 0 {
				t.Errorf("the mailboxes still hold %v", s.w.Service.Mail())
			}
		})
	}
}

// upTo takes a mover forward until its write number i is decided, and false if the move has fewer.
func (s *stage) upTo(r *runner, i int) bool {
	for range 4000 {
		if s.step(r) {
			return false
		}
		if r.waits && r.sent == i {
			return true
		}
		s.check()
	}
	s.fail("the mover does not come to write %d", i)
	return false
}

func (s *stage) fate(f rolemovetest.Fate) {
	s.w.Fate = func(rolemove.Action) rolemovetest.Fate { return f }
}

var fates = map[string]rolemovetest.Fate{
	"arrives": rolemovetest.Arrives, "has no answer": rolemovetest.Unanswered, "is lost": rolemovetest.Lost, "comes late": rolemovetest.Late,
}

// eachWriteOf runs try once for each write of a move and each fate of it, with the mover about to send that write.
func eachWriteOf(t *testing.T, try func(s *stage, r *runner, to rolelease.Side)) {
	for _, from := range sides {
		for name, fate := range fates {
			t.Run(fmt.Sprintf("from the %s, the write %s", from, name), func(t *testing.T) {
				t.Parallel()
				writes := 0
				for ; ; writes++ {
					s := served(t, from, 3)
					r := s.start(other(from))
					if !s.upTo(r, writes) {
						break
					}
					s.tell("write %d %s", writes, name)
					s.fate(fate)
					s.step(r)
					s.w.Fate = nil
					try(s, r, other(from))
					if s.failed {
						t.Fatalf("at write %d", writes)
					}
				}
				if writes < 20 {
					t.Errorf("only %d writes were tried", writes)
				}
			})
		}
	}
}

func TestAMoverIsKilledAtEachStepAndStartedAgain(t *testing.T) {
	t.Parallel()
	eachWriteOf(t, func(s *stage, _ *runner, to rolelease.Side) {
		for _, goal := range []rolelease.Side{to, other(to)} {
			s.check()
			s.now = s.now.Add(3 * time.Second)
			s.giveUp()
			if side := s.servedBy(); s.note.Side != roles.GroupMoving {
				s.send(side)
			}
			s.settle(goal, rand.New(rand.NewPCG(1, 2)))
		}
	})
}

func TestAMoveGoesOnAfterAnyWriteWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	eachWriteOf(t, func(s *stage, r *runner, to rolelease.Side) {
		d := s.finish(r)
		if d.End != rolemove.EndDone && d.End != rolemove.EndHolderLost && d.End != rolemove.EndStops {
			s.fail("the mover ended with %q: %s", d.End, d.Cause)
		}
		s.settle(to, rand.New(rand.NewPCG(1, 2)))
	})
}

func TestTwoStartsAtOnceMoveTheGroupOnce(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			for apart := range 60 {
				s := served(t, from, 2)
				to := other(from)
				movers := []*runner{s.start(to)}
				for range apart {
					s.step(movers[0])
					s.check()
				}
				movers = append(movers, s.start(to))
				var ends []rolemove.EndReason
				for turn := 0; len(movers) > 0 && turn < 9000 && !s.failed; turn++ {
					i := turn % len(movers)
					if s.step(movers[i]) {
						ends = append(ends, movers[i].last.End)
						movers = slices.Delete(movers, i, i+1)
					}
					s.check()
				}
				slices.Sort(ends)
				if s.opens != 1 || !slices.Contains(ends, rolemove.EndDone) || len(ends) != 2 {
					s.fail("%d steps apart the group moved %d times, and the movers ended with %v", apart, s.opens, ends)
				}
				if s.failed {
					return
				}
			}
		})
	}
}

// wander lets the processes, the movers and the clock do anything in any order.
func (s *stage) wander(random *rand.Rand, acts int) {
	var movers []*runner
	started := 0
	s.w.Listener.ShowsDone = random.IntN(2) == 0
	s.w.Service.Loses = func(rolemove.Message) bool { return random.IntN(20) == 0 }
	pick := func(of []string) string { return of[random.IntN(len(of))] }
	for range acts {
		s.now = s.now.Add(time.Duration(1+random.IntN(8)) * time.Millisecond)
		side := sides[random.IntN(2)]
		switch n := random.IntN(100); {
		case n < 55 && len(movers) > 0:
			i := random.IntN(len(movers))
			s.w.Fate = func(rolemove.Action) rolemovetest.Fate {
				return []rolemovetest.Fate{rolemovetest.Unanswered, rolemovetest.Lost, rolemovetest.Late, rolemovetest.Arrives}[min(3, random.IntN(60))]
			}
			if s.step(movers[i]) {
				movers = slices.Delete(movers, i, i+1)
			}
			s.w.Fate = nil
		case n < 56 && started < 6 && len(movers) < 3:
			movers = append(movers, s.start(other(s.servedBy())))
			started++
		case n < 57 && len(movers) > 0 && random.IntN(2) == 0:
			s.tell("a mover is killed")
			i := random.IntN(len(movers))
			movers = slices.Delete(movers, i, i+1)
		case n < 58:
			s.now = s.now.Add(600 * time.Millisecond)
			s.giveUp()
		case n < 63 && s.w.Late() > 0:
			s.tell("a late write lands: %+v", s.w.Land(random.IntN(s.w.Late())))
		case n < 68:
			l := s.letterToSend(random)
			if l != nil {
				s.beginSend(l, side)
			}
		case n < 73:
			s.beginRole([]rolelease.Act{rolelease.ActClaim, rolelease.ActClaim, rolelease.ActRenewal, rolelease.ActRelease}[random.IntN(4)], pick([]string{sessionA, sessionB}), side)
		case n < 86 && len(s.acts) > 0:
			s.goOn(s.acts[random.IntN(len(s.acts))], random)
		case n < 91:
			s.give(side)
		case n < 94 && len(s.mail) > 0:
			s.confirm(s.mail[random.IntN(len(s.mail))])
		case n < 96:
			if mail := s.w.Side(side).Mail(); len(mail) > 0 {
				s.beginEnd(side, mail[random.IntN(len(mail))])
			}
		case n < 98:
			s.finishEnds(side)
		}
		s.check()
		if s.failed {
			return
		}
	}
}

func (s *stage) letterToSend(random *rand.Rand) *letter {
	if len(s.mail) < 8 && random.IntN(2) == 0 {
		return s.newLetter()
	}
	if len(s.mail) == 0 {
		return nil
	}
	return s.mail[random.IntN(len(s.mail))]
}

func (s *stage) goOn(a *act, random *rand.Rand) {
	switch {
	case a.kind == rolelease.ActMessage:
		s.writeSend(a, random.IntN(5) > 0)
	case a.kind == "end":
		s.moveOnEnd(a)
	case a.phase == "reads":
		s.writeRole(a)
	default:
		s.look(a)
	}
}

func TestNoOrderOfStepsBreaksAMove(t *testing.T) {
	t.Parallel()
	const lanes, schedules = 8, 100
	for lane := range uint64(lanes) {
		t.Run(fmt.Sprint(lane), func(t *testing.T) {
			t.Parallel()
			moved := 0
			for n := range uint64(schedules) {
				s := newStage(t)
				random := rand.New(rand.NewPCG(lane, n))
				s.tell("lane %d, schedule %d", lane, n)
				s.wander(random, 600)
				moved += s.opens
				if !s.failed {
					s.settle(sides[random.IntN(2)], random)
				}
				if s.failed {
					t.Fatalf("lane %d, schedule %d", lane, n)
				}
			}
			if t.Logf("the group moved %d times in %d schedules", moved, schedules); moved < schedules/2 {
				t.Error("too few moves")
			}
		})
	}
}
