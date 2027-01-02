package rolemove_test

import (
	"context"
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
	"github.com/sjawhar/envoy/topology"
)

// stored has the group's record in each of the two stores.
func (s *stage) stored() [2]roles.Group {
	var all [2]roles.Group
	for i, n := range s.w.Notes.Read(s.t.Context()).Rest {
		all[i] = n.Answer.Group
	}
	return all
}

func (s *stage) cutoffs(side rolelease.Side) []rolemove.CutoffRead {
	return s.w.Side(side).Read(s.t.Context(), rolemove.ReadRequest{}).Cutoffs
}

func atStep(step rolemove.Step) func(rolemove.Decision) bool {
	return func(d rolemove.Decision) bool { return d.State.Step == step && first(d).Kind != rolemove.ActionNote }
}

func looksOnceMore(d rolemove.Decision) bool {
	return d.State.Step == rolemove.StepLook && len(d.Actions) == 0
}

func TestAStepCountsOnceBothStoresHaveIt(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, what := range []string{"arrives", "has no answer", "is lost", "comes after another one"} {
			t.Run("from the "+string(from)+", the second write "+what, func(t *testing.T) {
				t.Parallel()
				s := served(t, from, 2)
				r, tries := s.start(other(from)), map[uint64]int{}
				for !s.step(r) {
					s.check()
					s.w.Fate = nil
					if !r.waits {
						continue
					}
					a, now := first(r.last), s.stored()
					switch {
					case a.Kind != rolemove.ActionNote:
						if !now[0].Equal(now[1]) {
							s.fail("%s comes before both stores agree: %+v", short(a), now)
						}
					case a.Note.Store == 1:
						if !now[0].Equal(a.Note.Record) {
							s.fail("the second store gets %+v before the first one", a.Note.Record)
						}
						if tries[a.Note.Record.Number]++; tries[a.Note.Record.Number] > 3 {
							continue
						}
						if fate, ok := fates[what]; ok {
							s.fate(fate)
						} else {
							s.w.Notes.Put(1, bus.RoleGroupRest, now[1])
						}
					}
				}
				s.check()
				if r.last.End != rolemove.EndDone || s.opens != 1 || len(tries) != 4 {
					s.fail("%q after %d moves and %d records: %s", r.last.End, s.opens, len(tries), r.last.Cause)
				}
			})
		}
	}
}

func TestTheNewerOfTwoRecordsCountsInWhicheverStoreItLies(t *testing.T) {
	t.Parallel()
	for _, goal := range sides {
		for store := range 2 {
			s := served(t, rolelease.SideListener, 2)
			r := s.start(rolelease.SideService)
			s.stops(r)
			stopped := s.group()
			s.until(r, atStep(rolemove.StepClean))
			s.w.Notes.Put(store, bus.RoleGroupRest, stopped)
			s.ends(s.start(goal), rolemove.EndDone)
			if got := s.waiting(goal); !slices.Equal(got, []string{"m2", "m3"}) {
				s.fail("with the store %d set back, %v wait at the %s", store, got, goal)
			}
		}
	}
}

func TestInTheStopNobodyDecidesWithoutTheFirstStore(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, state := range []rolemove.ReadState{rolemove.ReadUnknown, rolemove.ReadMissing} {
			s := served(t, from, 2)
			r := s.start(other(from))
			s.until(r, record(roles.GroupSide(other(from))))
			stopped, names := s.stored(), false
			s.w.Notes.Answer(0, state)
			for range 600 {
				s.step(r)
				names = names || strings.Contains(r.last.Cause, "store 1 of the groups' records")
			}
			s.w.Notes.Answer(0, rolemove.ReadFound)
			if now := s.stored(); !now[0].Equal(stopped[0]) || !now[1].Equal(stopped[1]) || !names {
				s.fail("the records say %+v, and the mover names what it waits for: %v", now, names)
			}
			s.ends(r, rolemove.EndDone)
			s.settle(other(from), nil)
		}
	}
}

func TestAStoreThatAnswersIsNotGone(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.stops(s.start(rolelease.SideService))
	before := s.stored()
	r := s.start(rolelease.SideListener)
	r.State.FirstGone = true
	s.ends(r, rolemove.EndBlocked, "not gone")
	if now := s.stored(); r.sent > 0 || !now[1].Equal(before[1]) {
		s.fail("the start wrote %d times: %+v", r.sent, now)
	}
}

func TestOfTwoPlacesTheLowerOneCountsAndEachVoidCopy(t *testing.T) {
	t.Parallel()
	for _, goal := range sides {
		for lower := range 2 {
			s := newStage(t)
			for _, id := range []string{"read", "unread", "void", "last"} {
				s.put(rolelease.SideListener, builder, id)
			}
			mail := s.w.Listener.Mail()
			place := func(i int) rolelease.Place { return rolelease.Place{Number: mail[i].Sequence, At: mail[i].At} }
			with, without := roles.Group{Side: roles.GroupListener, Number: 9, Place: place(0)}, roles.Group{Side: roles.GroupListener, Number: 9, Place: place(1)}
			with.StartedAt, with.Goal = start, roles.GroupService
			without.Place.Void = []string{mail[2].StoredID}
			s.w.Notes.Put(lower, bus.RoleGroupRest, with)
			s.w.Notes.Put(1-lower, bus.RoleGroupRest, without)
			if asks := rolemove.RequestOf(bus.RoleGroupRest, s.w.Notes.Read(t.Context())); asks.Place.Number != mail[0].Sequence {
				s.fail("with the lower place in the store %d, a side is read by %+v", lower, asks.Place)
			}
			if d := s.runs(s.start(goal)); d.End != rolemove.EndDone {
				s.fail("%q: %s", d.End, d.Cause)
			}
			if got := s.waiting(goal); !slices.Equal(got, []string{"unread", "last"}) {
				s.fail("with the lower place in the store %d, %v wait at the %s", lower, got, goal)
			}
		}
	}
}

func TestARecordKeepsWhatItsStepDoesNotName(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 2)
			was := s.group()
			was.Number++
			was.LeasesLostAt, was.RestoredAt = start.Add(-2*time.Hour), start.Add(-time.Hour)
			for store := range 2 {
				s.w.Notes.Put(store, bus.RoleGroupRest, was)
			}
			r, stops := s.start(other(from)), 0
			for !s.step(r) {
				s.w.Fate = nil
				a := first(r.last)
				if r.State.Own.Side == roles.GroupMoving && stops == 1 && a.Kind != rolemove.ActionNote {
					s.fate(rolemovetest.Lost)
				}
				if !r.waits || a.Kind != rolemove.ActionNote || a.Note.Store > 0 {
					continue
				}
				now := a.Note.Record
				if now.Side == roles.GroupMoving {
					stops++
				}
				isOpen := now.Side == roles.GroupSide(other(from))
				if !now.LeasesLostAt.Equal(was.LeasesLostAt) || !now.RestoredAt.Equal(was.RestoredAt) || !isOpen && !now.Place.Equal(was.Place) {
					s.fail("%+v became %+v", was, now)
				}
				if isMoving := now.Goal != ""; isMoving == now.StartedAt.IsZero() || isMoving && !was.StartedAt.IsZero() && !now.StartedAt.Equal(was.StartedAt) {
					s.fail("the start time of %+v became that of %+v", was, now)
				}
				was = now
			}
			if r.last.End != rolemove.EndDone || stops != 2 {
				s.fail("%q after %d stops: %s", r.last.End, stops, r.last.Cause)
			}
		})
	}
}

func TestALaterReleaseEndsTheMoveAtAnyStep(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, step := range []rolemove.Step{rolemove.StepCutReceiving, rolemove.StepAhead, rolemove.StepRest, rolemove.StepClean, rolemove.StepLook} {
			for store := range 2 {
				s := served(t, from, 1)
				r := s.start(other(from))
				s.until(r, func(d rolemove.Decision) bool { return d.State.Step == step && len(d.Actions) == 0 })
				s.w.Notes.PutText(store, bus.RoleGroupRest, []byte(`{"v":99}`))
				sent := r.sent
				if d := s.runs(r); d.End != rolemove.EndLaterRelease {
					s.fail("at step %d: %q, %s", step, d.End, d.Cause)
				}
				if step != rolemove.StepRest && r.sent != sent {
					s.fail("at step %d the mover writes %d times after the later record", step, r.sent-sent)
				}
				if said := s.w.Notes.Read(t.Context()).Rest[store].Answer.Said; said != roles.GroupNewer {
					s.fail("at step %d the later record is written over", step)
				}
			}
		}
	}
}

// TestAMoverDoesNotGoOnByTheRecordOfAnotherOne has numbers ahead of the clock. So a second start takes the number that the
// first mover's stop has.
func TestAMoverDoesNotGoOnByTheRecordOfAnotherOne(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		g := s.group()
		g.Number = uint64(s.now.Unix()) + 5000
		for store := range 2 {
			s.w.Notes.Put(store, bus.RoleGroupRest, g)
		}
		one := s.start(other(from))
		stop := first(s.until(one, record(roles.GroupMoving))).Note.Record
		s.until(s.start(other(from)), atStep(rolemove.StepCutReceiving))
		was := s.stored()
		if was[0].Number != stop.Number {
			s.fail("the second start has the number %d, and the stop %d", was[0].Number, stop.Number)
		}
		d := s.runs(one)
		if now := s.stored(); d.End != rolemove.EndSuperseded || !now[0].Equal(was[0]) || !now[1].Equal(was[1]) {
			s.fail("%q: %s, and the records say %+v", d.End, d.Cause, now)
		}
	}
}

// guarded says whether each cutoff of a side has this number, in each value that the store keeps.
func (s *stage) guarded(side rolelease.Side, number uint64) {
	s.t.Helper()
	all := s.cutoffs(side)
	for _, c := range all {
		if len(c.Values) != c.Keeps || slices.ContainsFunc(c.Values, func(v rolemove.CutoffValue) bool { return v.Number != number }) {
			s.fail("the cutoff of %s has the values %+v, and not %d times %d", c.Store, c.Values, c.Keeps, number)
		}
	}
	if len(all) != 5 {
		s.fail("the %s has %d cutoffs", side, len(all))
	}
}

func TestEachCutoffStandsBeforeAStepRestsOnIt(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, fate := range fates {
			t.Run("from the "+string(from)+", each first write "+name, func(t *testing.T) {
				t.Parallel()
				s := served(t, from, 0)
				before := map[rolemove.Store]uint64{}
				for _, side := range sides {
					for _, c := range s.cutoffs(side) {
						before[c.Store] = s.w.Side(side).Cutoff(c.Store).Revision
					}
				}
				isRefused := func(side rolelease.Side) {
					for _, role := range fourRoles() {
						to := s.w.Side(side)
						if to.Send(rolemovetest.NewMessage(role, sender, "late", s.now), before[to.MailStore(role)]).State != rolemove.WriteRefused {
							s.fail("the %s takes a late message for %s", side, role.Key())
						}
					}
				}
				r, tried, ahead, rest := s.start(other(from)), map[rolemove.CutoffWrite]bool{}, false, false
				for !s.step(r) {
					s.w.Fate = nil
					for _, c := range s.cutoffs(rolelease.SideService)[:4] {
						if before[c.Store] > 0 && len(c.Values) == 0 {
							s.fail("for a moment no cutoff stands in %s", c.Store)
						}
					}
					kind := first(r.last).Kind
					if kind == rolemove.ActionCutoff {
						cut := first(r.last).Cutoff
						cut.Over = 0
						if r.waits && !tried[cut] {
							tried[cut] = true
							s.fate(fate)
						}
						continue
					}
					switch {
					case r.State.Step == rolemove.StepAhead && !ahead:
						ahead = true
						s.guarded(other(from), r.State.Number)
						isRefused(other(from))
					case r.State.Step == rolemove.StepRest && !rest && len(r.last.Actions) > 0 && kind != rolemove.ActionDelete:
						rest = true
						s.guarded(from, r.State.Number+1)
						isRefused(from)
					}
				}
				if r.last.End != rolemove.EndDone || !ahead || !rest {
					s.fail("%q: %s", r.last.End, r.last.Cause)
				}
			})
		}
	}
}

func TestACutoffAboveTheMoversNumberEndsIt(t *testing.T) {
	t.Parallel()
	for _, goal := range sides {
		for _, side := range sides {
			for _, c := range newStage(t).cutoffs(side) {
				s := served(t, other(goal), 1)
				high := uint64(s.now.Unix()) + 5000
				s.w.Side(side).WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: c.Store, Number: high, Over: s.w.Side(side).Cutoff(c.Store).Revision})
				r := s.start(goal)
				s.ends(r, rolemove.EndSuperseded, c.Store.String(), fmt.Sprint(high))
				if got := s.w.Side(side).Cutoff(c.Store).Number; got != high || r.sent > 0 {
					s.fail("the cutoff of %s has the number %d, after %d writes", c.Store, got, r.sent)
				}
			}
		}
	}
}

func TestALateHolderNeverLandsAfterTheMove(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, inTheStop := range []bool{false, true} {
			s := served(t, from, 1)
			r, next := s.start(other(from)), sessionB
			if inTheStop {
				s.until(r, record(roles.GroupMoving))
				s.claim(sessionB, from)
				s.act(r)
				next = sessionA
			}
			s.until(r, writes(rolemove.ActionHolder))
			s.fate(rolemovetest.Late)
			s.act(r)
			s.w.Fate = nil
			s.ends(r, rolemove.EndDone)
			s.claim(next, other(from))
			if r := s.w.Land(0); r.State != rolemove.WriteRefused {
				s.fail("the late holder: %+v", r)
			}
			s.check()
		}
	}
}

func deletesACopy(d rolemove.Decision) bool {
	return first(d).Kind == rolemove.ActionDelete && !strings.HasPrefix(first(d).Delete.Subject, "cutoff")
}

func TestALateDeleteTakesNoCopyOfALaterMover(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.until(s.start(rolelease.SideService), writes(rolemove.ActionHolder))
	r := s.start(rolelease.SideService)
	s.until(r, deletesACopy)
	s.fate(rolemovetest.Late)
	s.act(r)
	s.w.Fate = nil
	s.ends(s.start(rolelease.SideService), rolemove.EndDone)
	s.w.Land(0)
	s.check()
	if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"m2", "m3"}) {
		s.fail("there wait %v", got)
	}
}

func TestStepThreeTakesEachCopyOfAnEarlierTry(t *testing.T) {
	t.Parallel()
	for name, fate := range fates {
		for i := range 2 {
			s := served(t, rolelease.SideListener, 2)
			s.stops(s.start(rolelease.SideService))
			r := s.start(rolelease.SideService)
			s.until(r, deletesACopy)
			if i > 0 {
				s.act(r)
				s.step(r)
			}
			s.give(rolelease.SideListener)
			s.confirm(s.mail[1])
			s.fate(fate)
			s.act(r)
			s.w.Fate = nil
			s.ends(r, rolemove.EndDone)
			if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"m3"}) {
				s.fail("the delete %d %s, and %v wait", i, name, got)
			}
		}
	}
}

func TestStepNineTakesNoMoreThanTheMoveHasRead(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		lane := func(subject string, through uint64) {
			s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: subject, Through: through, Open: true})
		}
		lane("a lane", 1)
		lane("a lane that goes on", 1)
		r := s.start(other(from))
		s.until(r, atStep(rolemove.StepClean))
		s.put(from, builder, "late")
		read := s.group().Read[0]
		if from == rolelease.SideListener {
			lane("a lane with an end that has begun", read)
			s.until(r, writes(rolemove.ActionLane))
			lane("a lane", 2)
			lane("a lane that goes on", read+1000)
		}
		s.until(r, looksOnceMore)
		if got := s.w.Side(from).Mail(); got[len(got)-1].ID != "late" {
			s.fail("at the %s lie %v", from, got)
		}
		for subject, want := range map[string]uint64{"a lane": read, "a lane with an end that has begun": read, "a lane that goes on": read + 1000} {
			if lane := s.w.Listener.Lane(subject); from == rolelease.SideListener && (lane.Through != want || lane.Open != (want > read)) {
				s.fail("%s says %+v, and the move has read up to %d", subject, lane, read)
			}
		}
		s.ends(r, rolemove.EndDone)
		if got := s.waiting(other(from)); !slices.Equal(got, []string{"m2", "late"}) {
			s.fail("there wait %v", got)
		}
	}
}

func TestTheSecondLookTakesUnreadMessagesAlone(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		r, here := s.start(other(from)), s.w.Side(from)
		s.until(r, looksOnceMore)
		s.now = s.now.Add(3 * time.Minute)
		s.put(from, builder, "m2")
		h, revision := here.Holder(builder)
		h.Lease.Epoch, h.Lease.Holder, h.Lease.ReleasedAt = h.Lease.Epoch+9, &rolelease.Holder{Session: sessionB, ClaimedAt: s.now}, time.Time{}
		here.SetHolder(h, revision)
		if from == rolelease.SideService {
			s.put(from, builder, "ended")
			here.Change(isID("ended"), func(e *rolemove.Message, _ uint64) {
				e.Outcome = outcome(*e, rolelease.EndExpired, s.now)
			})
		}
		for ended := false; !ended; {
			if ended = s.step(r); r.last.Alarm {
				s.fail("from the %s, a repeat that was carried already gives an alarm: %s", from, r.last.Cause)
			}
		}
		if got := s.waiting(other(from)); r.last.End != rolemove.EndDone || !slices.Equal(got, []string{"m2"}) {
			s.fail("at the %s wait %v", other(from), got)
		}
		if h, _ := s.w.Side(other(from)).Holder(builder); holderOf(h) != sessionA {
			s.fail("%s holds the role at the %s", holderOf(h), other(from))
		}
		if left := here.Mail(); from == rolelease.SideService && (len(left) != 1 || left[0].ID != "ended") {
			s.fail("at the service lie %v", left)
		}
	}
}

func TestTheSecondLookTakesAMessageOnceItsCopyStands(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, fate := range fates {
			s := served(t, from, 1)
			r := s.start(other(from))
			s.until(r, looksOnceMore)
			s.put(from, builder, "late")
			s.until(r, writes(rolemove.ActionCopy))
			s.fate(fate)
			s.act(r)
			s.w.Fate = nil
			s.ends(r, rolemove.EndDone)
			for s.w.Late() > 0 {
				s.w.Land(0)
			}
			if got := s.waiting(other(from)); !slices.Equal(got, []string{"m2", "late"}) {
				s.fail("from the %s, the copy %s, and there wait %v", from, name, got)
			}
		}
	}
}

// TestARecordThatSaysNotHowFarTheMoveHasReadTakesNothing has a start that finishes such a move. Step 9 leaves all to
// step 10 then, which copies what has no copy.
func TestARecordThatSaysNotHowFarTheMoveHasReadTakesNothing(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "a lane", Through: 1})
		s.until(s.start(other(from)), atStep(rolemove.StepClean))
		g := s.group()
		g.Read = nil
		for store := range 2 {
			s.w.Notes.Put(store, bus.RoleGroupRest, g)
		}
		s.put(from, builder, "late")
		r := s.start(other(from))
		s.until(r, looksOnceMore)
		if got := s.w.Side(from).Mail(); len(got) != 2 || got[1].ID != "late" {
			s.fail("at the %s lie %v", from, got)
		}
		if lane := s.w.Listener.Lane("a lane"); from == rolelease.SideListener && lane.Through != 1 {
			s.fail("the lane says %+v", lane)
		}
		s.ends(r, rolemove.EndDone)
		if got := s.waiting(other(from)); !slices.Equal(got, []string{"m2", "late"}) {
			s.fail("at the %s wait %v", other(from), got)
		}
	}
}

func TestAMessageThatComesLateAndThatNobodyCanReadIsNamed(t *testing.T) {
	t.Parallel()
	for from, words := range map[rolelease.Side][]string{
		rolelease.SideService:  {"no server can read", "late", sender},
		rolelease.SideListener: {"lists 1", "gives 0"},
	} {
		s := served(t, from, 1)
		r := s.start(other(from))
		s.until(r, atStep(rolemove.StepClean))
		s.put(from, builder, "late")
		s.w.Side(from).Break(isID("late"), true)
		s.ends(r, rolemove.EndDone, words...)
		if mail := s.w.Side(from).Mail(); !r.last.Alarm || mail[len(mail)-1].ID != "late" {
			s.fail("alarm %v, and at the %s lie %v", r.last.Alarm, from, mail)
		}
		if got := s.status(); !strings.Contains(got.Difference, words[0]) {
			s.fail("the status says %+v", got)
		}
		s.stays(other(from))
	}
}

// TestACutoffThatIsWrittenAnewCoversNoCopy loses a cutoff of the log on a way back, after the copies and before the stop.
// The new one lies behind the copies, and the place stays before them.
func TestACutoffThatIsWrittenAnewCoversNoCopy(t *testing.T) {
	t.Parallel()
	for number := range uint8(topology.RoleMailStreams) {
		s := served(t, rolelease.SideService, manyUnread)
		r := s.start(rolelease.SideListener)
		s.until(r, writes(rolemove.ActionHolder))
		store := s.w.Listener.MailStore(builder)
		store.Number = number
		s.w.Listener.LoseCutoff(store)
		s.ends(r, rolemove.EndDone)
		if got := s.waiting(rolelease.SideListener); len(got) != manyUnread || s.stopped != 1 {
			s.fail("after the loss of the cutoff %d and %d stops wait %v", number, s.stopped, got)
		}
	}
}

func TestTheNextStartFinishesTheSecondLook(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, fate := range fates {
			t.Run("from the "+string(from)+", the write "+name, func(t *testing.T) {
				t.Parallel()
				for i := 0; ; i++ {
					s := served(t, from, 1)
					r := s.start(other(from))
					s.until(r, looksOnceMore)
					s.put(from, builder, "late")
					writes := r.sent
					for !(r.waits && r.sent == writes+i) && !s.step(r) {
					}
					if !r.waits {
						if i < 3 {
							s.fail("the second look has %d writes", i)
						}
						return
					}
					s.fate(fate)
					s.act(r)
					s.w.Fate = nil
					s.ends(s.start(other(from)), rolemove.EndDone)
					for s.w.Late() > 0 {
						s.w.Land(0)
					}
					got, want := s.waiting(other(from)), []string{"m2", "late"}
					if fate == rolemovetest.Late && i == 0 {
						// This copy lands beside the one of the next start, under the same message id.
						want = append(want, "late")
					}
					if !slices.Equal(got, want) {
						s.fail("killed at write %d, %v wait at the %s", i, got, other(from))
					}
					if s.failed {
						return
					}
				}
			})
		}
	}
}

// TestTheNextStartWaitsForTheRestOfTheTime has a start that takes over when the last one found the side clean, as after a
// lost connection. It waits for the whole time again once it finds another move, or something left to do on that side.
func TestTheNextStartWaitsForTheRestOfTheTime(t *testing.T) {
	t.Parallel()
	const before = 6 * time.Minute
	for _, from := range sides {
		for name, row := range map[string]struct {
			change func(s *stage, next *rolemove.State)
			waits  time.Duration
		}{
			"the same move": {func(*stage, *rolemove.State) {}, 10*time.Minute - before},
			"another move":  {func(_ *stage, next *rolemove.State) { next.CleanOf-- }, 10 * time.Minute},
			"a holder on the side that was left": {func(s *stage, _ *rolemove.State) {
				_, revision := s.w.Side(from).Holder(builder)
				if !s.w.Side(from).SetHolder(rolemove.Holder{Lease: rolelease.Lease{Role: builder, Epoch: 9, Holder: &rolelease.Holder{Session: "late", ClaimedAt: s.now}}}, revision) {
					s.fail("nobody holds the role")
				}
			}, 10 * time.Minute},
			"a cutoff that is gone": {func(s *stage, _ *rolemove.State) {
				s.w.Side(from).LoseCutoff(s.w.Side(from).HolderStore())
			}, 10 * time.Minute},
		} {
			s := served(t, from, 1)
			last := s.start(other(from))
			s.until(last, looksOnceMore)
			s.now = s.now.Add(before)
			next := s.start(other(from))
			next.State.CleanAt, next.State.CleanOf = last.State.CleanAt, last.State.CleanOf
			row.change(s, &next.State)
			began := s.now
			s.until(next, record(roles.GroupSide(other(from))))
			if took := s.now.Sub(began); took < row.waits-time.Second || took > row.waits+time.Second {
				s.fail("%s, from the %s: the second look comes after %s, want %s", name, from, took, row.waits)
			}
		}
	}
}

func TestTheLastPlaceCoversOnlyWhatWasFound(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	s.until(r, looksOnceMore)
	s.now = r.last.Until.Add(-time.Second)
	s.put(rolelease.SideListener, builder, "late")
	s.until(r, writes(rolemove.ActionNote))
	mail := s.w.Listener.Mail()
	late := mail[len(mail)-1]
	s.put(rolelease.SideListener, builder, "later")
	s.ends(r, rolemove.EndDone)
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"later"}) {
		s.fail("the place leaves %v open", got)
	}
	if got, want := s.group().Place, (rolelease.Place{Number: late.Sequence, At: late.At.Truncate(time.Millisecond)}); !got.Equal(want) {
		s.fail("the place is %+v, and the last message that was found has %+v", got, want)
	}
	s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "late", "later"}) {
		s.fail("after the way back wait %v", got)
	}
}

func TestTheNumberStandsAboveEachRecord(t *testing.T) {
	t.Parallel()
	for store := range 2 {
		s := served(t, rolelease.SideListener, 1)
		g := s.group()
		g.Number = uint64(s.now.Unix()) + 5000
		s.w.Notes.Put(store, bus.RoleGroupRest, g)
		r := s.start(rolelease.SideService)
		s.until(r, writes(rolemove.ActionCopy))
		if r.State.Number != g.Number+1 {
			s.fail("after the number %d in the store %d comes %d", g.Number, store, r.State.Number)
		}
		s.ends(r, rolemove.EndDone)

		r = s.start(rolelease.SideListener)
		s.until(r, atStep(rolemove.StepAhead))
		highest := s.group().Number
		s.w.Notes.Answer(0, rolemove.ReadMissing)
		r = s.start(rolelease.SideListener)
		r.State.FirstGone = true
		if d := s.runs(r); d.End != rolemove.EndDone || s.group().Number != highest+1 {
			s.fail("%q: after the number %d in the second store alone comes %+v", d.End, highest, s.group())
		}
	}
}

func TestTheSecondLookLeavesNoStoreOut(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 0)
		r := s.start(other(from))
		s.until(r, looksOnceMore)
		want := map[string]bool{}
		for _, role := range fourRoles() {
			s.put(from, role, "late for "+role.Name)
			want["late for "+role.Name] = true
		}
		s.ends(r, rolemove.EndDone)
		for _, id := range s.waiting(other(from)) {
			delete(want, id)
		}
		if len(want) > 0 {
			s.fail("from the %s nobody carried %v", from, want)
		}
	}
}

func TestTheSecondLookEndsOnceAnotherMoveHasBegun(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, is := range map[string]func(rolemove.Decision) bool{
			"has copied": writes(rolemove.ActionHolder), "has stopped the group": atStep(rolemove.StepRest), "has ended": nil,
		} {
			s := served(t, from, 1)
			r, second := s.start(other(from)), s.start(from)
			s.until(r, looksOnceMore)
			if is != nil {
				s.until(second, is)
			} else {
				s.ends(second, rolemove.EndDone)
			}
			now, sent := s.stored(), r.sent
			for !s.step(r) {
			}
			if after := s.stored(); r.last.End != rolemove.EndSuperseded || r.sent != sent || !after[0].Equal(now[0]) || !after[1].Equal(now[1]) {
				s.fail("the second mover %s: %q after %d writes, the records say %+v", name, r.last.End, r.sent-sent, after)
			}
		}
	}
}

func TestEachReadingComesAfterTheMoversOwnCutoffs(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		r, looked := s.start(other(from)), 0
		for !s.step(r) {
			for i, side := range sides {
				asks := r.last.Sides[i]
				if asks == nil || side == from && r.State.Step != rolemove.StepRest || r.State.Step != rolemove.StepRest && r.State.Step != rolemove.StepAhead {
					continue
				}
				looked++
				for _, c := range s.cutoffs(side) {
					own := rolemove.OwnCutoff{Store: c.Store, Number: c.Values[0].Number, Revision: s.w.Side(side).Cutoff(c.Store).Revision}
					if !slices.Contains(asks.After, own) {
						s.fail("the reading of the %s at step %d does not ask for %+v: %+v", side, r.State.Step, own, asks.After)
					}
				}
			}
		}
		if looked < 4 {
			s.fail("only %d readings", looked)
		}
	}
}

func TestAHolderThatChangesAfterItsCopyIsCopiedAgain(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, change := range map[string]func(h *rolemove.Holder, to *rolelease.Holder){
			"epoch":   func(h *rolemove.Holder, _ *rolelease.Holder) { h.Lease.Epoch++ },
			"process": func(_ *rolemove.Holder, to *rolelease.Holder) { to.Process = "another" },
			"claim":   func(_ *rolemove.Holder, to *rolelease.Holder) { to.ClaimedAt = start.Add(time.Minute) },
			"session": func(_ *rolemove.Holder, to *rolelease.Holder) { to.Session = sessionB },
			"person":  func(_ *rolemove.Holder, to *rolelease.Holder) { to.Principal = "digest" },
			"view": func(_ *rolemove.Holder, to *rolelease.Holder) {
				to.Sees = rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
			},
			"handed back": func(_ *rolemove.Holder, to *rolelease.Holder) { to.HandedBackAt = start.Add(time.Minute) },
		} {
			s := served(t, from, 1)
			r := s.start(other(from))
			s.until(r, record(roles.GroupMoving))
			h, revision := s.w.Side(from).Holder(builder)
			holder := *h.Lease.Holder
			change(&h, &holder)
			h.Lease.Holder = &holder
			s.w.Side(from).SetHolder(h, revision)
			s.heard[from] = false
			s.ends(r, rolemove.EndDone)
			got, _ := s.w.Side(other(from)).Holder(builder)
			x, y := got.Lease.Holder, h.Lease.Holder
			if x == nil || x.Session != y.Session || x.Process != y.Process || !x.ClaimedAt.Equal(y.ClaimedAt) || !x.HandedBackAt.Equal(y.HandedBackAt) || got.Lease.Epoch != h.Lease.Epoch {
				s.fail("from the %s, %s: there stands %+v, %+v", from, name, got.Lease, x)
			}
			if from == rolelease.SideListener && x != nil && (x.Principal != y.Principal || x.Sees.Known != y.Sees.Known) {
				s.fail("%s: the service has the person %q and the view %+v", name, x.Principal, x.Sees)
			}
		}
	}
}

// TestWhatTheListenersLearnOfAHolderGoesOver has a holder that keeps its claim while the group moves. What the listeners do
// not know of it takes nothing from the service. The next holder gets nothing of what the service knew of the one before.
func TestWhatTheListenersLearnOfAHolderGoesOver(t *testing.T) {
	t.Parallel()
	sees := func(projects ...string) rolelease.Visibility {
		return rolelease.Visibility{Known: true, Projects: projects}
	}
	limited := sees("ACME")
	limited.Limited = true
	for name, c := range map[string]struct {
		person     string
		sees       rolelease.Visibility
		handsBack  bool
		wantPerson string
		want       rolelease.Visibility
		session    string
	}{
		"another project":               {person: "digest", sees: sees("BETA"), wantPerson: "digest", want: sees("BETA")},
		"no project":                    {person: "digest", sees: sees(), wantPerson: "digest", want: sees()},
		"limited":                       {person: "digest", sees: limited, wantPerson: "digest", want: limited},
		"no view known":                 {person: "digest", wantPerson: "digest", want: sees("ACME")},
		"another view and no person":    {sees: sees("BETA"), wantPerson: "digest", want: sees("BETA")},
		"another person and no view":    {person: "another", wantPerson: "another", want: sees("ACME")},
		"handed back and nothing known": {handsBack: true, wantPerson: "digest", want: sees("ACME")},
		"another session, not known":    {session: sessionB},
	} {
		s := served(t, rolelease.SideListener, 1)
		has := func(side *rolemovetest.Side, change func(*rolelease.Holder)) {
			h, revision := side.Holder(builder)
			holder := *h.Lease.Holder
			change(&holder)
			h.Lease.Holder = &holder
			side.SetHolder(h, revision)
		}
		has(s.w.Listener, func(h *rolelease.Holder) { h.Principal, h.Sees = "digest", sees("ACME") })
		r := s.start(rolelease.SideService)
		s.until(r, record(roles.GroupMoving))
		if got, _ := s.w.Service.Holder(builder); got.Lease.Holder == nil || !slices.Equal(got.Lease.Holder.Sees.Projects, []string{"ACME"}) {
			s.fail("%s: before the stop there stands %+v", name, got.Lease.Holder)
		}
		context := strings.Repeat("ab", 32)
		has(s.w.Service, func(h *rolelease.Holder) { h.Context = context })
		has(s.w.Listener, func(h *rolelease.Holder) {
			h.Principal, h.Sees = c.person, c.sees
			if c.handsBack {
				h.HandedBackAt = start.Add(time.Minute)
			}
			if c.session != "" {
				h.Session, h.ClaimedAt, context = c.session, start.Add(time.Minute), ""
				s.heard[rolelease.SideListener] = false
			}
		})
		s.ends(r, rolemove.EndDone)
		h, _ := s.w.Service.Holder(builder)
		got := h.Lease.Holder
		if got == nil || c.session != "" && got.Session != c.session || got.Context != context || got.Principal != c.wantPerson || got.Sees.Known != c.want.Known || got.Sees.Limited != c.want.Limited || !slices.Equal(got.Sees.Projects, c.want.Projects) || got.HandedBackAt.IsZero() == c.handsBack {
			s.fail("%s: there stands %+v", name, got)
		}
	}
}

func TestASenderHearsOfAnEndInOneMoveAlone(t *testing.T) {
	t.Parallel()
	for name, fate := range fates {
		t.Run("the first notice "+name, func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideListener, 2)
			s.mark("m2")
			for i, to := range []rolelease.Side{rolelease.SideService, rolelease.SideListener, rolelease.SideService} {
				r, notices := s.start(to), 0
				for !s.step(r) {
					s.w.Fate = nil
					if first(r.last).Kind != rolemove.ActionNotice {
						continue
					}
					if notices++; notices == 1 {
						s.fate(fate)
					}
				}
				s.check()
				if r.last.End != rolemove.EndDone || len(s.w.Listener.Told()) != 1 || (notices > 0) != (i == 0) {
					s.fail("move %d ends with %q after %d notices, and the senders heard %v", i+1, r.last.End, notices, s.w.Listener.Told())
				}
			}
			if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"m3"}) {
				s.fail("at the service wait %v", got)
			}
		})
	}
}

// TestASenderHearsNoMoreThanTheServiceStillHasToTell has a way back, with a copy in the mailbox of which the role service
// has noted an end and that it has not deleted yet.
func TestASenderHearsNoMoreThanTheServiceStillHasToTell(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ended string
		copy  int
		lost  bool
		tells string
	}{
		"its age":                       {ended: rolelease.EndExpired, tells: rolelease.EndExpired},
		"a refusal":                     {ended: rolelease.EndRefused, tells: rolelease.EndRefused},
		"a receipt":                     {ended: rolelease.EndConfirmed},
		"the age of an earlier copy":    {ended: rolelease.EndExpired, copy: -1},
		"a refusal of an earlier copy":  {ended: rolelease.EndRefused, copy: -1},
		"a receipt for an earlier copy": {ended: rolelease.EndConfirmed, copy: -1},
		"the age of a later copy":       {ended: rolelease.EndExpired, copy: 1},
		"a receipt in a lost mailbox":   {ended: rolelease.EndConfirmed, lost: true},
	} {
		for _, inTheStop := range []bool{false, true} {
			s := served(t, rolelease.SideService, 2)
			r := s.start(rolelease.SideListener)
			if inTheStop {
				s.until(r, record(roles.GroupMoving))
			}
			s.w.Service.Change(isID("m3"), func(e *rolemove.Message, _ uint64) {
				e.Outcome = outcome(*e, c.ended, s.now)
				e.Outcome.Sequence += uint64(c.copy)
				if c.lost {
					e.Outcome.Mailbox = "a mailbox before this one"
				}
			})
			s.letterOf("m3").read = c.tells == "" && !c.lost
			var told []string
			for !s.step(r) {
				for _, a := range r.last.Actions {
					if r.waits && a.Kind == rolemove.ActionNotice {
						told = append(told, a.Notice.Notice.Reason)
					}
				}
			}
			s.check()
			tells, waits := []string{c.tells}, []string{"m2"}
			if c.tells == "" {
				tells = nil
			}
			if c.lost {
				waits = append(waits, "m3")
			}
			if got := s.waiting(rolelease.SideListener); r.last.End != rolemove.EndDone || !slices.Equal(told, tells) || !slices.Equal(got, waits) {
				s.fail("%s, in the stop: %v: the end is %q, the sender hears %q, and there wait %v", name, inTheStop, r.last.End, told, got)
			}
		}
	}
}

// changedOnce is a side whose next reading a test changes.
type changedOnce struct {
	rolemove.Side
	change func(*rolemove.SideRead)
}

func (c *changedOnce) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	read := c.Side.Read(ctx, request)
	if change := c.change; change != nil {
		c.change = nil
		change(&read)
	}
	return read
}

// changed puts such a side into a mover.
func changed(r *runner, side rolelease.Side) *changedOnce {
	if side == rolelease.SideService {
		c := &changedOnce{Side: r.Service}
		r.Service = c
		return c
	}
	c := &changedOnce{Side: r.Listener}
	r.Listener = c
	return c
}

// TestThePlaceCoversNoMoreThanTheShortestList has a message that lands in the stop, after the list of its number and before
// the other lists of the log. The mover that cleans up is another one, which reads the log by the new place alone.
func TestThePlaceCoversNoMoreThanTheShortestList(t *testing.T) {
	t.Parallel()
	for _, role := range fourRoles() {
		s := served(t, rolelease.SideListener, 1)
		r := s.start(rolelease.SideService)
		log := changed(r, rolelease.SideListener)
		store := s.w.Listener.MailStore(role)
		landed := false
		s.until(r, func(d rolemove.Decision) bool {
			if d.State.Step == rolemove.StepRest && !landed {
				log.change = func(read *rolemove.SideRead) {
					if landed = !slices.ContainsFunc(s.w.Listener.Mail(), isID("late")); landed {
						s.put(rolelease.SideListener, role, "late")
					}
					mail := s.w.Listener.Mail()
					for i := range read.Positions {
						if p := &read.Positions[i]; p.Store != store {
							p.Sequence, p.At = mail[len(mail)-1].Sequence+uint64(i), s.now
						}
					}
				}
			}
			return d.State.Step == rolemove.StepClean
		})
		s.ends(s.start(rolelease.SideService), rolemove.EndDone)
		if got := s.waiting(rolelease.SideService); !landed || !slices.Equal(slices.Sorted(slices.Values(got)), []string{"late", "m2"}) {
			s.fail("at the service wait %v", got)
		}
	}
}

func TestARecordThatNoStoreCanHoldEndsTheMove(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 1)
	r := s.start(rolelease.SideListener)
	mail := changed(r, rolelease.SideService)
	for !s.step(r) {
		s.observe()
		mail.change = func(read *rolemove.SideRead) { read.Positions = read.Positions[:3] }
	}
	if r.last.End != rolemove.EndBlocked || !strings.Contains(r.last.Cause, "has read 3 stores of messages, not 4") || s.stopped != 1 {
		s.fail("%q after %d stops: %s", r.last.End, s.stopped, r.last.Cause)
	}
	s.stays(rolelease.SideService)
}

func TestAReadingThatIsShortIsTakenOnceMore(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, step := range []rolemove.Step{rolemove.StepAhead, rolemove.StepRest, rolemove.StepStart} {
			s := served(t, from, 0)
			r, stops := s.start(other(from)), 0
			short := changed(r, from)
			s.until(r, func(d rolemove.Decision) bool {
				if record(roles.GroupMoving)(d) && first(d).Note.Store == 0 {
					stops++
				}
				return d.State.Step == step && len(d.Actions) == 0 && (step != rolemove.StepStart || d.State.Own.Side == roles.GroupSide(other(from)))
			})
			s.now = s.now.Add(map[rolemove.Step]time.Duration{rolemove.StepAhead: time.Hour}[step])
			short.change = func(read *rolemove.SideRead) { read.Positions[0].Listed++ }
			for !s.step(r) {
				if r.waits && record(roles.GroupMoving)(r.last) && first(r.last).Note.Store == 0 {
					stops++
				}
			}
			if r.last.End != rolemove.EndDone || r.last.Alarm || short.change != nil || stops != 1 {
				s.fail("short at step %d: %q after %d stops, %s", step, r.last.End, stops, r.last.Cause)
			}
		}
	}
}

// TestAShortReadingInTheCleanUpIsTakenOnceMore has the first reading after each write short.
func TestAShortReadingInTheCleanUpIsTakenOnceMore(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		r := s.start(other(from))
		short := changed(r, from)
		s.until(r, atStep(rolemove.StepClean))
		lists := func(read *rolemove.SideRead) { read.Positions[0].Listed++ }
		for short.change = lists; r.State.Step == rolemove.StepClean; {
			if r.waits {
				short.change = lists
			}
			if s.step(r); r.last.Alarm {
				s.fail("from the %s: %s", from, r.last.Cause)
			}
		}
		s.quietly(r)
	}
}

func TestTheTimesOfAMove(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		r := s.start(other(from))
		lasts := func(what string, since time.Time, want time.Duration) {
			if took := s.now.Sub(since); took < want || took > want+100*time.Millisecond {
				s.fail("%s comes after %s, and not after %s", what, took, want)
			}
		}
		s.until(r, writes(rolemove.ActionNote))
		s.act(r)
		lost := s.now
		s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionNote && s.now.Sub(lost) < 3*time.Second {
				return rolemovetest.Lost
			}
			return rolemovetest.Arrives
		}
		s.until(r, writes(rolemove.ActionCutoff))
		began := s.now
		for !writes(rolemove.ActionCopy)(r.last) && !record(roles.GroupMoving)(r.last) {
			if s.step(r); first(r.last).Kind == rolemove.ActionCutoff {
				lost = s.now
			}
		}
		if from == rolelease.SideService {
			lasts("the first step after the cutoffs", lost, 2*time.Minute)
		} else {
			s.until(r, record(roles.GroupMoving))
			lasts("the stop", began, 10*time.Second)
		}
		s.until(r, atStep(rolemove.StepClean))
		for !looksOnceMore(r.last) {
			s.step(r)
		}
		again := s.start(other(from))
		s.until(again, looksOnceMore)
		cleaned := s.now
		s.until(again, writes(rolemove.ActionNote))
		lasts("the second look", cleaned, 10*time.Minute)
	}
}
