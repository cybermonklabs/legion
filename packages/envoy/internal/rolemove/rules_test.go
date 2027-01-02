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

// manyUnread are so many messages that a mover copies them before the stop also where its first reading comes late.
const manyUnread = 22

// until takes a mover forward until it has taken a decision of a kind, or has ended.
func (s *stage) until(r *runner, is func(rolemove.Decision) bool) rolemove.Decision {
	s.t.Helper()
	for range 9000 {
		acts := r.waits
		if s.step(r) || !acts && is(r.last) {
			return r.last
		}
	}
	s.t.Fatal("the mover never comes there")
	return r.last
}

func (s *stage) act(r *runner) {
	s.t.Helper()
	if !r.waits {
		s.t.Fatalf("the mover writes nothing: %+v", r.last)
	}
	s.step(r)
}

func writes(kind rolemove.ActionKind) func(rolemove.Decision) bool {
	return func(d rolemove.Decision) bool { return first(d).Kind == kind }
}

func record(side roles.GroupSide) func(rolemove.Decision) bool {
	return func(d rolemove.Decision) bool {
		return first(d).Kind == rolemove.ActionNote && first(d).Note.Record.Side == side
	}
}

func (s *stage) stops(r *runner) {
	s.t.Helper()
	if d := s.until(r, record(roles.GroupMoving)); d.End != "" {
		s.t.Fatalf("the mover ends before the stop: %q, %s", d.End, d.Cause)
	}
	s.act(r)
}

func (s *stage) put(side rolelease.Side, role rolelease.Role, id string) rolemove.Message {
	s.now = s.now.Add(time.Millisecond)
	to := s.w.Side(side)
	e := rolemovetest.NewMessage(role, sender, id, s.now)
	if r := to.Send(e, to.Cutoff(to.MailStore(role)).Revision); r.State != rolemove.WriteDone {
		s.t.Fatalf("%s: %+v", id, r)
	}
	return e
}

func (s *stage) group() roles.Group { return s.w.Notes.Group(bus.RoleGroupRest) }

func isID(id string) func(rolemove.Message) bool {
	return func(e rolemove.Message) bool { return e.ID == id }
}

func (s *stage) ends(r *runner, want rolemove.EndReason, words ...string) {
	s.t.Helper()
	d := s.finish(r)
	if d.End != want {
		s.fail("the mover ended with %q and not with %q: %s", d.End, want, d.Cause)
	}
	for _, word := range words {
		if !strings.Contains(d.Cause, word) {
			s.fail("the cause %q does not say %q", d.Cause, word)
		}
	}
}

// stays says that the group is where it was, and that its record shows no move.
func (s *stage) stays(side rolelease.Side) {
	s.t.Helper()
	if g := s.group(); g.Side != roles.GroupSide(side) || !g.StartedAt.IsZero() || g.Goal != "" {
		s.fail("the record says %+v", g)
	}
}

type mayNotWrite struct{ rolemove.Notes }

func (mayNotWrite) Write(context.Context, rolemove.NoteWrite) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureNoRight, Cause: "permissions violation"}
}

func TestALoginThatMayNotWriteTheRecordIsToldWhatIsMissing(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		r := s.start(other(from))
		r.Notes = mayNotWrite{r.Notes}
		s.ends(r, rolemove.EndBlocked, "may not write the group's record", bus.RoleGroupsBucket, "role-move", "permissions violation")
		if !r.last.Alarm || s.stopped > 0 {
			s.fail("from the %s, an alarm %v and %d stops", from, r.last.Alarm, s.stopped)
		}
		s.stays(from)
	}
}

func TestACopyWithoutAnAnswerWhoseMessageIsReadIsShutOut(t *testing.T) {
	t.Parallel()
	for name, inTheStop := range map[string]bool{"before the stop": false, "in the stop": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideListener, 1)
			s.give(rolelease.SideListener)
			r := s.start(rolelease.SideService)
			s.until(r, writes(rolemove.ActionCopy))
			tried := r.State.Number
			s.fate(rolemovetest.Late)
			s.act(r)
			s.w.Fate = nil
			if inTheStop {
				s.stops(r)
			} else {
				s.until(r, writes(rolemove.ActionHolder))
			}
			s.confirm(s.mail[1])
			if d := s.until(r, func(d rolemove.Decision) bool { return d.Cause != "" }); !strings.Contains(d.Cause, "without an answer") {
				s.fail("the cause is %q", d.Cause)
			}
			if inTheStop != (r.State.Own.Number > tried) {
				s.fail("the record has the number %d after the try %d", r.State.Own.Number, tried)
			}
			s.ends(r, rolemove.EndDone)
			if r := s.w.Land(0); r.State != rolemove.WriteRefused {
				s.fail("the late copy: %+v", r)
			}
			if mail := s.w.Service.Mail(); len(mail) > 0 {
				s.fail("what was read lies there again: %v", mail)
			}
		})
	}
}

// TestTheRecordNamesACopyInTheLogThatCanStillArrive lets the first write of a copy arrive once the log has forgotten its
// id, before the listeners serve or after it.
func TestTheRecordNamesACopyInTheLogThatCanStillArrive(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		s := served(t, rolelease.SideService, manyUnread)
		s.give(rolelease.SideService)
		r := s.start(rolelease.SideListener)
		s.until(r, writes(rolemove.ActionCopy))
		copied := first(r.last).Copy.Message.StoredID
		s.fate(rolemovetest.Late)
		s.act(r)
		s.w.Fate = nil
		s.confirm(s.mail[1])
		if before {
			s.until(r, writes(rolemove.ActionHolder))
			s.now = s.now.Add(3 * time.Minute)
			s.w.Land(0)
		}
		s.ends(r, rolemove.EndDone)
		if !before {
			s.w.Land(0)
		}
		if lie := s.w.Listener.Mail(); len(lie) != manyUnread+1 || s.stopped != 1 {
			s.fail("in the log lie %d messages after %d stops", len(lie), s.stopped)
		}
		if void := s.group().Place.Void; !slices.Equal(void, []string{copied}) {
			s.fail("the record names %v and not %s", void, copied)
		}
		if got := s.waiting(rolelease.SideListener); len(got) != manyUnread-1 || slices.Contains(got, "m2") {
			s.fail("what was read waits again: %v", got)
		}
	}
}

func TestMoreThanFiveHundredVoidCopiesBeginTheMoveAnew(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		messages           int
		inTheStop          bool
		tries, stops, void int
	}{{500, false, 1, 1, 500}, {501, false, 2, 1, 0}, {500, true, 1, 0, 500}, {501, true, 2, 1, 0}} {
		t.Run(fmt.Sprintf("%d, in the stop %v", c.messages, c.inTheStop), func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideService, 0)
			for i := range c.messages {
				s.put(rolelease.SideService, builder, fmt.Sprintf("void-%d", i))
			}
			r := s.start(rolelease.SideListener)
			s.until(r, writes(rolemove.ActionHolder))
			if c.inTheStop {
				s.stops(r)
			}
			s.w.Service.Take(func(rolemove.Message) bool { return true })
			stops, tries := 0, map[uint64]bool{}
			for !s.step(r) {
				if r.waits && record(roles.GroupMoving)(r.last) && first(r.last).Note.Store == 0 {
					stops++
				}
				tries[r.State.Number] = true
			}
			if r.last.End != rolemove.EndDone || len(tries) != c.tries || stops != c.stops {
				s.fail("%q after %d tries and %d further stops: %s", r.last.End, len(tries), stops, r.last.Cause)
			}
			if n := len(s.group().Place.Void); n != c.void {
				s.fail("the record names %d void copies", n)
			}
		})
	}
}

// TestAThirdStopWhoseRecordCannotBeWrittenSaysSo gives up two stops for their time. The third one ends since no store
// could hold the record that opens the other side, and a person has to hear that.
func TestAThirdStopWhoseRecordCannotBeWrittenSaysSo(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 1)
	r := s.start(rolelease.SideListener)
	for range 2 {
		s.stops(r)
		s.fate(rolemovetest.Lost)
		s.until(r, record(roles.GroupService))
		s.w.Fate = nil
		s.act(r)
	}
	s.stops(r)
	mail := changed(r, rolelease.SideService)
	for !s.step(r) {
		mail.change = func(read *rolemove.SideRead) { read.Positions = read.Positions[:3] }
	}
	if r.last.End != rolemove.EndBlocked || !strings.Contains(r.last.Cause, "has read 3 stores of messages, not 4") || r.State.Stops != 3 {
		s.fail("%q after %d stops: %s", r.last.End, r.State.Stops, r.last.Cause)
	}
	s.stays(rolelease.SideService)
}

func TestAStopEndsAfterOneSecondAndTheThirdOneEndsTheMover(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 2)
			r := s.start(other(from))
			var stopped, gaveUp time.Time
			for stop := range 3 {
				s.stops(r)
				if stop > 0 && s.now.Sub(gaveUp) < time.Minute {
					s.fail("only %s lie between two stops", s.now.Sub(gaveUp))
				}
				stopped = s.now
				s.fate(rolemovetest.Lost)
				s.until(r, record(roles.GroupSide(from)))
				s.w.Fate = nil
				if took, sent := s.now.Sub(stopped), s.now.Sub(r.State.StopAt); sent < time.Second || took > 1100*time.Millisecond {
					s.fail("the stop was given up %s after its record stood, and %s after the mover sent it", took, sent)
				}
				s.act(r)
				gaveUp = s.now
				s.check()
				s.stays(from)
			}
			s.ends(r, rolemove.EndStops, "too long")
			if !r.last.Alarm {
				s.fail("no alarm")
			}
			s.settle(other(from), nil)
		})
	}
}

func TestEachReadingOfAStopSaysSoAndNoOther(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 2)
			r := s.start(other(from))
			stops, stands, asked := 0, false, map[bool]int{}
			s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
				switch {
				case a.Kind == rolemove.ActionNote && a.Note.Store == 0 && a.Note.Record.Side == roles.GroupMoving:
					stops++
				case a.Kind != rolemove.ActionNote && stops == 1 && stands:
					return rolemovetest.Lost
				}
				return rolemovetest.Arrives
			}
			for !s.step(r) {
				stands = s.group().Side == roles.GroupMoving
				for side, request := range r.last.Sides {
					if request == nil {
						continue
					}
					asked[stands]++
					if request.Stopped != stands {
						s.fail("the group stands still: %t, and the reading of side %d says %t", stands, side, request.Stopped)
					}
				}
			}
			if r.last.End != rolemove.EndDone || stops != 2 || asked[true] == 0 || asked[false] == 0 {
				s.fail("the mover ends with %q after %d stops, %d readings in them and %d others", r.last.End, stops, asked[true], asked[false])
			}
		})
	}
}

func TestAWriteThatGoesOutOnceMoreEndsWithTheStop(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	s.stops(r)
	s.put(rolelease.SideListener, builder, "late")
	s.until(r, writes(rolemove.ActionCopy))
	ends := r.State.StopAt.Add(time.Second)
	s.now = ends.Add(-50 * time.Millisecond)
	s.fate(rolemovetest.Lost)
	s.act(r)
	if s.step(r); first(r.last).Kind != rolemove.ActionCopy || !r.last.Until.Equal(ends) || !r.last.CallsEnd.Equal(ends) {
		s.fail("the stop ends at %s, and the next decision is %+v", ends, r.last)
	}
}

// TestAStartReadsOnlyTheRecordsAtTheEndOfAnotherStop has a side that could take longer than the stop has left.
func TestAStartReadsOnlyTheRecordsAtTheEndOfAnotherStop(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 1)
		s.stops(s.start(other(from)))
		d := s.until(s.start(other(from)), func(d rolemove.Decision) bool { return d.State.Own.Side == roles.GroupMoving })
		if !d.Notes || d.Sides != [2]*rolemove.ReadRequest{} || !d.CallsEnd.IsZero() || !d.Until.Equal(d.State.StopAt.Add(time.Second)) {
			s.fail("from the %s: %+v", from, d)
		}
	}
}

func TestAMoverTakesAStopThatAReplicaGaveUpForOver(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			for i := range 200 {
				s := served(t, from, 2)
				r := s.start(other(from))
				s.stops(r)
				for range i / 2 {
					s.step(r)
				}
				if i%2 > 0 {
					s.fate(rolemovetest.Lost)
					s.step(r)
					s.w.Fate = nil
				}
				s.check()
				if s.note.Side != roles.GroupMoving {
					if i < 30 {
						s.fail("the stop has %d steps", i/2)
					}
					return
				}
				g := s.note
				next, _ := rolelease.GiveUpStop(g.Note(true), true, time.Second)
				g.Side, g.From, g.Number, g.StartedAt, g.Goal = roles.GroupSide(next.Side), "", next.Number, time.Time{}, ""
				s.writeNote(g)
				s.check()
				s.send(from)
				s.ends(r, rolemove.EndDone)
				s.settle(other(from), nil)
				if s.failed {
					t.Fatalf("after %d steps in the stop, the last one lost: %v", i/2, i%2 > 0)
				}
			}
			t.Fatal("the stop never ends")
		})
	}
}

func TestTheWayBackCopiesNothingForTwoMinutes(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 1)
	r := s.start(rolelease.SideListener)
	s.until(r, writes(rolemove.ActionCopy))
	for _, c := range sideCutoffs(s.w.Listener) {
		if s.now.Sub(c.At) < 2*time.Minute {
			s.fail("the first copy comes %s after a cutoff", s.now.Sub(c.At))
		}
	}
}

func sideCutoffs(side *rolemovetest.Side) []rolemove.CutoffValue {
	var all []rolemove.CutoffValue
	for k := range uint8(topology.RoleMailStreams) {
		store := side.MailStore(builder)
		store.Number = k
		all = append(all, side.Cutoff(store))
	}
	return all
}

func TestNoHolderComesToTheListenerWithAnOldRenewal(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, manyUnread)
	r := s.start(rolelease.SideListener)
	s.until(r, writes(rolemove.ActionHolder))
	s.act(r)
	if s.observe(); s.stopped > 0 {
		s.fail("the holder comes in the stop")
	}
	s.now = s.now.Add(31 * time.Second)
	s.stops(r)
	if h, _ := s.w.Listener.Holder(builder); s.now.Sub(h.RenewedAt) > time.Second {
		s.fail("the last renewal is %s old", s.now.Sub(h.RenewedAt))
	}
	s.ends(r, rolemove.EndDone)
}

func TestAMessageThatTheStoreCannotGiveHoldsTheMoveBack(t *testing.T) {
	t.Parallel()
	for _, inTheStop := range []bool{false, true} {
		s := served(t, rolelease.SideListener, 2)
		r := s.start(rolelease.SideService)
		if inTheStop {
			s.stops(r)
		}
		s.w.Listener.Break(isID("m2"), true)
		s.ends(r, rolemove.EndBlocked, "lists 2", "gives 1")
		s.stays(rolelease.SideListener)
		if moved := s.opens; moved > 0 {
			s.fail("the group moved")
		}
	}
}

func TestAMessageThatIsTooLargeHoldsTheMoveBack(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.w.Service.Limit = 1
	s.ends(s.start(rolelease.SideService), rolemove.EndBlocked, "exceeds")
	s.stays(rolelease.SideListener)
}

func TestANativeHolderHoldsAWayBackAlsoAfterItHasBegun(t *testing.T) {
	t.Parallel()
	for stops := range 2 {
		s := served(t, rolelease.SideService, 1)
		r := s.start(rolelease.SideListener)
		s.until(r, atStep(rolemove.StepAhead))
		if stops > 0 {
			s.stops(r)
		}
		h, revision := s.w.Service.Holder(builder)
		native := *h.Lease.Holder
		native.Context = "a context"
		h.Lease.Holder = &native
		s.w.Service.SetHolder(h, revision)
		s.ends(r, rolemove.EndBlocked, "native")
		s.stays(rolelease.SideService)
		if s.stopped != stops {
			s.fail("the group was stopped %d times, and not %d times", s.stopped, stops)
		}
	}
}

func TestAChangedListOfTheSmallGroupEndsTheMove(t *testing.T) {
	t.Parallel()
	for _, when := range []rolemove.ActionKind{rolemove.ActionNote, rolemove.ActionCopy} {
		s := served(t, rolelease.SideListener, 1)
		r := s.start(rolelease.SideService)
		s.until(r, writes(when))
		for store := range 2 {
			s.w.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 2, Roles: []string{"ACME.builder"}})
		}
		s.ends(r, rolemove.EndBlocked, "small group")
		s.stays(rolelease.SideListener)
	}
}

func (s *stage) mark(id string) {
	s.endsAt(rolelease.SideListener, id, rolelease.EndExpired, false)
}

func TestOnlyAnEndThatBeganBeforeTheCutoffCounts(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.mark("m2")
	r := s.start(rolelease.SideService)
	s.stops(r)
	s.until(r, func(rolemove.Decision) bool { return r.State.Step == rolemove.StepRest })
	s.mark("m3")
	s.ends(r, rolemove.EndDone)
	if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"m3"}) {
		s.fail("at the service wait %v", got)
	}
	if told := s.w.Listener.Told(); len(told) != 1 || told[0].ID != s.mail[1].noticeID {
		s.fail("the senders heard %+v", told)
	}
}

func TestWhatComesAfterTheSwitchIsCopiedWithAnAlarm(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 1)
			r := s.start(other(from))
			s.until(r, func(d rolemove.Decision) bool { return d.State.Step == rolemove.StepLook && d.Until.After(s.now) })
			s.put(from, builder, "late")
			at := s.w.Side(from).Mail()
			alarm := s.until(r, func(d rolemove.Decision) bool { return d.Alarm })
			s.ends(r, rolemove.EndDone)
			if alarm.End != "" || !strings.Contains(alarm.Cause, "has left") {
				s.fail("the alarm: %+v", alarm)
			}
			if got := s.waiting(other(from)); !slices.Equal(got, []string{"m2", "late"}) {
				s.fail("there wait %v", got)
			}
			if from == rolelease.SideService && len(s.w.Service.Mail()) > 0 {
				s.fail("the mailboxes still have %v", s.w.Service.Mail())
			}
			if place := s.group().Place.Number; from == rolelease.SideListener && place < at[len(at)-1].Sequence {
				s.fail("the place %d leaves the late message open", place)
			}
		})
	}
}

// TestAStopIsGivenUpWithTheRecordThatAReplicaWrites has a mover that gives a stop up later than each replica of the role
// service may. Both write the same record then, so that the two stores never hold different ones under one number.
func TestAStopIsGivenUpWithTheRecordThatAReplicaWrites(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.until(s.start(rolelease.SideService), atStep(rolemove.StepRest))
	want, _ := rolelease.GiveUpStop(s.group().Note(true), true, time.Hour)
	s.now = s.now.Add(time.Minute)
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionNote))
	if got := first(r.last).Note.Record; got.Number != want.Number || got.Side != roles.GroupSide(want.Side) || !got.Place.Equal(want.Place) {
		s.fail("the mover writes %+v, and a replica %+v", got, want)
	}
}

// TestAFirstStoreThatComesBackHasTheOlderRecord has a first store that takes one more record alone, and is then given up.
// The mover ends the move in the second one.
func TestAFirstStoreThatComesBackHasTheOlderRecord(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]func(rolemove.Decision) bool{
		"before the stop": atStep(rolemove.StepAhead),
		"in the stop":     atStep(rolemove.StepRest),
		"after it":        atStep(rolemove.StepLook),
	} {
		s := served(t, rolelease.SideListener, 1)
		s.until(s.start(rolelease.SideService), to)
		alone := s.stored()[0]
		alone.Number, alone.RestoredAt = alone.Number+1, start
		s.w.Notes.Put(0, bus.RoleGroupRest, alone)
		s.w.Notes.Answer(0, rolemove.ReadMissing)
		s.now = s.now.Add(time.Minute)
		r := s.start(rolelease.SideService)
		r.State.FirstGone = true
		if d := s.runs(r); d.End != rolemove.EndDone {
			s.fail("%s: %q: %s", name, d.End, d.Cause)
		}
		s.w.Notes.Answer(0, rolemove.ReadFound)
		read := s.w.Notes.Read(t.Context()).Rest
		got, second := roles.JoinGroup(read[0].Answer, read[1].Answer), read[1].Answer.Group
		if got.Stop != "" || !got.Group.Equal(second) || !second.StartedAt.IsZero() || read[0].Answer.Group.Number != alone.Number {
			s.fail("%s: the first store says %+v, the second one %+v, and nobody serves: %q", name, read[0].Answer.Group, second, got.Stop)
		}
	}
}

func TestWithoutTheFirstStoreAStartOnlyEndsTheMove(t *testing.T) {
	t.Parallel()
	gone := func(s *stage, goal rolelease.Side) *runner {
		s.w.Notes.Answer(0, rolemove.ReadMissing)
		r := s.start(goal)
		r.State.FirstGone = true
		return r
	}
	for name, c := range map[string]struct {
		to    func(rolemove.Decision) bool
		stays rolelease.Side
	}{
		"before the stop": {writes(rolemove.ActionCopy), rolelease.SideListener},
		"in the stop":     {func(d rolemove.Decision) bool { return d.State.Step == rolemove.StepRest }, rolelease.SideListener},
		"after it": {func(d rolemove.Decision) bool {
			return d.State.Step == rolemove.StepClean && first(d).Kind != rolemove.ActionNote
		}, rolelease.SideService},
		"before a move": {nil, rolelease.SideListener},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideListener, 2)
			if c.to != nil {
				s.until(s.start(rolelease.SideService), c.to)
			}
			s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
				if a.Kind == rolemove.ActionNote && a.Note.Store == 0 {
					s.fail("the store that is gone gets a write")
				}
				return rolemovetest.Arrives
			}
			r := gone(s, rolelease.SideService)
			for !s.step(r) {
			}
			if r.last.End != rolemove.EndDone {
				s.fail("%q: %s", r.last.End, r.last.Cause)
			}
			if n := s.w.Notes.Read(t.Context()).Rest[1].Answer.Group; n.Side != roles.GroupSide(c.stays) || !n.StartedAt.IsZero() {
				s.fail("the second store says %+v", n)
			}
			if c.stays == rolelease.SideService && !slices.Equal(s.waiting(c.stays), []string{"m2", "m3"}) {
				s.fail("there wait %v", s.waiting(c.stays))
			}
		})
	}
}

func TestAMessageGoesOverWithAllThatItsSenderGave(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 0)
		to := s.w.Side(from)
		e := rolemovetest.NewMessage(builder, sender, "no projects", s.now.Add(-time.Hour))
		e.Record.Mentions = rolelease.Mentions{}
		to.Send(e, to.Cutoff(to.MailStore(builder)).Revision)
		s.ends(s.start(other(from)), rolemove.EndDone)
		mail := s.w.Side(other(from)).Mail()
		got := mail[len(mail)-1]
		if got.ID != e.ID || !got.First.Equal(e.First) || string(got.Frame) != string(e.Frame) || got.Record.From != e.Record.From || got.Record.Move == 0 || got.StoredID == e.StoredID {
			s.fail("from the %s comes %+v", from, got)
		}
	}
}

func TestAHolderGoesOverWithWhatTheOtherSideNeeds(t *testing.T) {
	t.Parallel()
	claimed := start.Add(-time.Hour)
	for _, c := range []struct {
		name string
		from rolelease.Side
		has  rolemove.Holder
		want func(rolemove.Holder) bool
	}{
		{"a principal", rolelease.SideListener, rolemove.Holder{Lease: rolelease.Lease{Holder: &rolelease.Holder{Session: sessionA, Process: "p", Principal: "digest", ClaimedAt: claimed}}},
			func(h rolemove.Holder) bool {
				return h.Lease.Holder.Principal == "digest" && h.Lease.Holder.Process == "p"
			}},
		{"what the holder sees", rolelease.SideListener, rolemove.Holder{Lease: rolelease.Lease{Holder: &rolelease.Holder{Session: sessionA, Process: "p", ClaimedAt: claimed, Sees: rolelease.Visibility{Known: true, Projects: []string{"ACME"}, Limited: true}}}},
			func(h rolemove.Holder) bool {
				sees := h.Lease.Holder.Sees
				return sees.Known && sees.Limited && slices.Equal(sees.Projects, []string{"ACME"})
			}},
		{"handed back without a time", rolelease.SideListener, rolemove.Holder{HandedBack: true, Lease: rolelease.Lease{Holder: &rolelease.Holder{Session: sessionA, ClaimedAt: claimed}}},
			func(h rolemove.Holder) bool { return h.Lease.Holder.HandedBackAt.After(start) }},
		{"no process", rolelease.SideService, rolemove.Holder{Lease: rolelease.Lease{Holder: &rolelease.Holder{Session: sessionA, ClaimedAt: claimed}}},
			func(h rolemove.Holder) bool { return h.NoProcess && !h.HandedBack && h.RenewedAt.After(start) }},
		{"handed back with a time", rolelease.SideService, rolemove.Holder{Lease: rolelease.Lease{Holder: &rolelease.Holder{Session: sessionA, Process: "p", ClaimedAt: claimed, HandedBackAt: claimed}}},
			func(h rolemove.Holder) bool {
				return h.HandedBack && !h.NoProcess && h.Lease.Holder.HandedBackAt.Equal(claimed)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := served(t, c.from, 0)
			c.has.Lease.Role, c.has.Lease.Epoch = builder, 77
			_, revision := s.w.Side(c.from).Holder(builder)
			s.w.Side(c.from).SetHolder(c.has, revision)
			s.heard[c.from] = false
			s.ends(s.start(other(c.from)), rolemove.EndDone)
			got, _ := s.w.Side(other(c.from)).Holder(builder)
			if got.Lease.Epoch != 77 || got.Lease.Holder == nil || got.Lease.Holder.Session != sessionA || !got.Lease.Holder.ClaimedAt.Equal(claimed) || !c.want(got) {
				s.fail("there stands %+v, %+v", got, got.Lease.Holder)
			}
		})
	}
}

func TestARoleWithoutAHolderHasNoneAfterTheMove(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 0)
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionHolder))
	s.act(r)
	h, revision := s.w.Listener.Holder(builder)
	s.w.Listener.SetHolder(rolemove.Holder{Lease: rolelease.Lease{Role: builder, Epoch: h.Lease.Epoch, ReleasedAt: s.now}}, revision)
	s.told, s.heard[rolelease.SideListener] = "", true
	s.ends(r, rolemove.EndDone)
	if got, _ := s.w.Service.Holder(builder); got.Lease.Holder != nil || got.Lease.Epoch != h.Lease.Epoch || got.Lease.ReleasedAt.IsZero() {
		s.fail("there stands %+v", got.Lease)
	}
}

func TestAHolderThatTheLeavingSideDoesNotKnowIsReleased(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, role := served(t, from, 0), fourRoles()[1]
		there := s.w.Side(other(from))
		there.SetHolder(rolemove.Holder{Lease: rolelease.Lease{Role: role, Epoch: 7, Holder: &rolelease.Holder{Session: sessionB, ClaimedAt: start}}}, 0)
		s.ends(s.start(other(from)), rolemove.EndDone)
		if got, _ := there.Holder(role); got.Lease.Holder != nil || got.Lease.Epoch != 7 || got.Lease.ReleasedAt.IsZero() {
			s.fail("from the %s: there stands %+v", from, got.Lease)
		}
	}
}

func TestTheStopWaitsUntilFewThingsDiffer(t *testing.T) {
	t.Parallel()
	for messages, want := range map[int]rolemove.ActionKind{20: rolemove.ActionNote, 21: rolemove.ActionCopy} {
		s := served(t, rolelease.SideListener, 0)
		r := s.start(rolelease.SideService)
		s.until(r, writes(rolemove.ActionHolder))
		s.act(r)
		s.until(r, func(d rolemove.Decision) bool { return d.Until.After(s.now) })
		s.now = s.now.Add(time.Minute)
		for i := range messages {
			s.put(rolelease.SideListener, builder, fmt.Sprintf("new-%d", i))
		}
		if d := s.until(r, func(d rolemove.Decision) bool { return len(d.Actions) > 0 }); first(d).Kind != want {
			s.fail("with %d messages the mover first does %v", messages, short(first(d)))
		}
	}
}

func TestTheGroupServesForTenSecondsBeforeTheStop(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 0)
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionNote))
	s.act(r)
	began := s.now
	s.stops(r)
	if took := s.now.Sub(began); took < 9990*time.Millisecond {
		s.fail("the stop comes after %s", took)
	}
}

func TestCopiesInAnotherOrderGiveTheStopUp(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionHolder))
	s.stops(r)
	old := rolemovetest.NewMessage(builder, sender, "from a gap", s.now.Add(-time.Hour))
	s.w.Listener.Send(old, s.w.Listener.Cutoff(s.w.Listener.MailStore(builder)).Revision)
	if d := s.until(r, func(d rolemove.Decision) bool { return d.Cause != "" }); !strings.Contains(d.Cause, "another order") {
		s.fail("the cause is %q", d.Cause)
	}
	s.ends(r, rolemove.EndDone)
	if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"from a gap", "m2", "m3"}) {
		s.fail("there wait %v", got)
	}
}

// fourRoles are roles whose messages are under four different cutoffs.
func fourRoles() []rolelease.Role {
	var all []rolelease.Role
	for i := 0; len(all) < int(topology.RoleMailStreams); i++ {
		role := rolelease.Role{Project: "ACME", Name: fmt.Sprintf("role-%d", i)}
		if int(topology.RoleMailStreamOf(role.Project, role.Name)) == len(all) {
			all = append(all, role)
		}
	}
	return all
}

func TestCopiesForDifferentCutoffsGoOutTogether(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		t.Run("from the "+string(from), func(t *testing.T) {
			t.Parallel()
			s := served(t, from, 0)
			want := map[rolelease.Role][]string{}
			for i := range 15 {
				role := fourRoles()[i%5%4]
				id := fmt.Sprintf("x%d", i)
				s.put(from, role, id)
				want[role] = append(want[role], id)
			}
			r, most, lost := s.start(other(from)), 0, 0
			for ended := false; !ended; ended = s.step(r) {
				if !r.waits || first(r.last).Kind != rolemove.ActionCopy {
					continue
				}
				under := map[rolemove.Store]bool{}
				for _, a := range r.last.Actions {
					if a.Kind != rolemove.ActionCopy || under[a.Copy.Cutoff.Store] {
						s.fail("these go out together: %v", r.last.Actions)
					}
					under[a.Copy.Cutoff.Store] = true
				}
				most = max(most, len(r.last.Actions))
				s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
					if lost++; a.Kind == rolemove.ActionCopy && lost%3 == 0 {
						return rolemovetest.Lost
					}
					return rolemovetest.Arrives
				}
			}
			if r.last.End != rolemove.EndDone || most != 4 {
				s.fail("%q, at the most %d at once: %s", r.last.End, most, r.last.Cause)
			}
			got := map[rolelease.Role][]string{}
			for _, e := range s.w.Side(other(from)).Mail() {
				if e.Record.Move > 0 {
					got[e.Role] = append(got[e.Role], e.ID)
				}
			}
			for role, ids := range want {
				if !slices.Equal(got[role], ids) {
					s.fail("for %s there wait %v and not %v", role.Key(), got[role], ids)
				}
			}
		})
	}
}

func TestAWriteBehindAnotherOneGoesOutAgainAndNoOther(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		busy, tries int
		end         rolemove.EndReason
	}{"for a while": {7, 8, rolemove.EndDone}, "for ever": {1 << 30, 21, rolemove.EndBlocked}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideListener, 1)
			r, tries := s.start(rolelease.SideService), 0
			s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
				if a.Kind != rolemove.ActionCopy {
					return rolemovetest.Arrives
				}
				if tries++; tries <= c.busy {
					return rolemovetest.Busy
				}
				return rolemovetest.Arrives
			}
			s.ends(r, c.end)
			if tries != c.tries {
				s.fail("the copy went out %d times", tries)
			}
		})
	}
	t.Run("not after another cutoff", func(t *testing.T) {
		t.Parallel()
		s := served(t, rolelease.SideListener, 1)
		r := s.start(rolelease.SideService)
		s.until(r, writes(rolemove.ActionCopy))
		store := s.w.Service.MailStore(builder)
		s.w.Service.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: store, Number: r.State.Number + 7, Over: s.w.Service.Cutoff(store).Revision})
		tries := 0
		s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionCopy {
				tries++
			}
			return rolemovetest.Arrives
		}
		s.ends(r, rolemove.EndSuperseded)
		if tries != 1 {
			s.fail("the copy went out %d times", tries)
		}
	})
}

func TestTheChecksAreAskedBeforeTheMoveAndBeforeTheStop(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		to         rolelease.Side
		stopsAt    int
		asked      int
		end        rolemove.EndReason
		stillMoves bool
	}{
		{rolelease.SideService, 0, 2, rolemove.EndDone, true},
		{rolelease.SideService, 1, 1, rolemove.EndBlocked, false},
		{rolelease.SideService, 2, 2, rolemove.EndBlocked, false},
		{rolelease.SideListener, 1, 0, rolemove.EndDone, true},
	} {
		t.Run(fmt.Sprintf("to the %s, no at %d", c.to, c.stopsAt), func(t *testing.T) {
			t.Parallel()
			s := served(t, other(c.to), 1)
			r, asked := s.start(c.to), 0
			r.Check = func(context.Context) []string {
				if asked++; asked == c.stopsAt {
					return []string{"an old listener runs", "a store is there twice"}
				}
				return nil
			}
			s.ends(r, c.end)
			if c.end == rolemove.EndBlocked && r.last.Cause != "an old listener runs; a store is there twice" {
				s.fail("the cause is %q", r.last.Cause)
			}
			if asked != c.asked || c.stillMoves != (s.opens == 1) {
				s.fail("asked %d times, moved %d times", asked, s.opens)
			}
			if !c.stillMoves {
				s.stays(other(c.to))
			}
		})
	}
}

// TestTheAnswerToTheChecksHoldsForAMinute has a reading with many new messages after the checks. The mover copies those
// first, and asks again only if that took a minute.
func TestTheAnswerToTheChecksHoldsForAMinute(t *testing.T) {
	t.Parallel()
	for copies, want := range map[time.Duration]int{0: 2, time.Minute: 3} {
		s := served(t, rolelease.SideListener, 0)
		r, asked := s.start(rolelease.SideService), 0
		r.Check = func(context.Context) []string {
			asked++
			return nil
		}
		s.until(r, func(d rolemove.Decision) bool { return d.Check && d.State.Step == rolemove.StepAhead })
		for i := range 21 {
			s.put(rolelease.SideListener, builder, fmt.Sprintf("new-%d", i))
		}
		s.until(r, writes(rolemove.ActionCopy))
		s.now = s.now.Add(copies)
		s.stops(r)
		if asked != want {
			s.fail("the copies take %s, and the checks were asked %d times", copies, asked)
		}
		s.ends(r, rolemove.EndDone)
	}
}

func TestAStartWithoutAKeyWritesNothing(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	r.State.Key = nil
	s.ends(r, rolemove.EndBlocked, "no key")
	if r.sent > 0 {
		s.fail("the mover wrote %d times", r.sent)
	}
	s.stays(rolelease.SideListener)
}

func TestAStartNamesAllThatHoldsItBack(t *testing.T) {
	t.Parallel()
	s, r := toService()
	r.sides[0].Holders = []rolemove.Holder{
		{Lease: rolelease.Lease{Role: rolelease.Role{Project: "ACME", Name: "one"}, Holder: &rolelease.Holder{Session: sessionA, ClaimedAt: start}}},
		{Lease: rolelease.Lease{Role: rolelease.Role{Project: "ACME", Name: "two"}, Epoch: 4, Holder: &rolelease.Holder{Session: sessionA}}},
	}
	r.sides[0].Gaps = []rolemove.Gap{{Role: builder, Stream: "the-log", First: 4, Last: 8}}
	r.notes.Rest[1].State = rolemove.ReadUnknown
	all := rolemove.Hindrances(s, r.input())
	if len(all) != 4 {
		t.Fatalf("%q", all)
	}
	for i, word := range []string{"second store", "ACME.one", "ACME.two", "the-log"} {
		if !strings.Contains(all[i], word) {
			t.Errorf("%q does not name %s", all[i], word)
		}
	}
	r.notes.Rest[1].State = rolemove.ReadFound
	s.Goal = rolelease.SideListener
	if all := rolemove.Hindrances(s, r.input()); len(all) > 0 {
		t.Errorf("a start that moves nothing is held back by %q", all)
	}
}

func TestAWayBackLeavesACopyThatNobodyCanRead(t *testing.T) {
	t.Parallel()
	broken := func(t *testing.T) (*stage, string) {
		s := served(t, rolelease.SideService, 3)
		s.w.Service.Break(isID("m3"), true)
		return s, s.w.Service.Mail()[1].StoredID
	}
	ended := func(s *stage) (ids []string) {
		for _, e := range s.w.Service.Mail() {
			if e.Outcome.EndedIn(e.Mailbox) {
				ids = append(ids, e.StoredID)
			}
		}
		return ids
	}
	t.Run("without a word", func(t *testing.T) {
		t.Parallel()
		s, id := broken(t)
		s.ends(s.start(rolelease.SideListener), rolemove.EndBlocked, id, "m3", sender, "ACME.builder")
		s.stays(rolelease.SideService)
	})
	t.Run("with the word", func(t *testing.T) {
		t.Parallel()
		s, id := broken(t)
		r := s.start(rolelease.SideListener)
		r.State.Leave = []string{id}
		s.ends(r, rolemove.EndDone)
		if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "m4"}) || r.last.Cause != "" {
			s.fail("there wait %v, and the end says %q", got, r.last.Cause)
		}
		if told := s.w.Listener.Told(); len(told) != 1 || told[0].ID != s.mail[2].noticeID {
			s.fail("the senders heard %+v", told)
		}
		if mail := s.w.Service.Mail(); len(mail) != 1 || mail[0].StoredID != id {
			s.fail("the mailboxes have %v, and no server can delete the copy %s", mail, id)
		}
		s.ends(s.start(rolelease.SideService), rolemove.EndDone)
		s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
		if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "m4"}) {
			s.fail("after a move there and back wait %v", got)
		}
	})
	t.Run("with the word, and only the leader was asked", func(t *testing.T) {
		t.Parallel()
		s, id := broken(t)
		s.w.Service.LeaderAlone = []string{id}
		r := s.start(rolelease.SideListener)
		r.State.Leave = []string{id}
		s.ends(r, rolemove.EndBlocked, id, "m3", sender, "not each other server was asked")
		s.stays(rolelease.SideService)
		if got := ended(s); len(got) > 0 {
			s.fail("%q have ended", got)
		}
	})
	t.Run("one more in the stop, where only the leader was asked", func(t *testing.T) {
		t.Parallel()
		s, id := broken(t)
		later := s.w.Service.Mail()[2].StoredID
		s.w.Service.LeaderAlone = []string{later}
		r := s.start(rolelease.SideListener)
		r.State.Leave = []string{id, later}
		s.stops(r)
		s.w.Service.Break(isID("m4"), true)
		if d := s.until(r, record(roles.GroupService)); !strings.Contains(d.Cause, later) || !strings.Contains(d.Cause, "not each other server was asked") {
			s.fail("the stop is given up with %q", d.Cause)
		}
		s.ends(r, rolemove.EndBlocked, later, "not each other server was asked")
		s.stays(rolelease.SideService)
		if got, told := ended(s), s.w.Listener.Told(); len(got)+len(told) > 0 {
			s.fail("%q have ended, and the senders heard %+v, though the stop was given up", got, told)
		}
	})
	t.Run("one more in the stop", func(t *testing.T) {
		t.Parallel()
		s, id := broken(t)
		r := s.start(rolelease.SideListener)
		r.State.Leave = []string{id}
		s.stops(r)
		s.w.Service.Break(isID("m4"), false)
		s.ends(r, rolemove.EndBlocked, `the message "" of the sender ""`)
		s.stays(rolelease.SideService)
	})
}

func TestEachGroupMovesAlone(t *testing.T) {
	t.Parallel()
	small := rolelease.Role{Project: "ACME", Name: "of-the-small-group"}
	for _, group := range []string{bus.RoleGroupRest, bus.RoleGroupSmall} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			s := served(t, rolelease.SideListener, 1)
			for store := range 2 {
				s.w.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 2, Roles: []string{small.Key()}})
			}
			s.put(rolelease.SideListener, small, "small-1")
			moves, stays, id := builder, small, "m2"
			s.w.Group = group
			if group == bus.RoleGroupSmall {
				moves, stays, id = small, builder, "small-1"
			}
			h, revision := s.w.Listener.Holder(stays)
			h.Lease = rolelease.Lease{Role: stays, Holder: &rolelease.Holder{Session: sessionB, ClaimedAt: start}}
			s.w.Listener.SetHolder(h, revision)
			r := s.start(rolelease.SideService)
			for !s.step(r) {
			}
			if r.last.End != rolemove.EndDone {
				t.Fatalf("%q: %s", r.last.End, r.last.Cause)
			}
			if got := s.w.Notes.Group(group); got.Side != roles.GroupService || group == bus.RoleGroupSmall && !slices.Equal(got.Roles, []string{small.Key()}) {
				t.Errorf("the record says %+v", got)
			}
			if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{id}) || s.w.Service.Mail()[0].Role != moves {
				t.Errorf("at the service wait %v", got)
			}
			if got, _ := s.w.Service.Holder(stays); got.Lease.Holder != nil {
				t.Errorf("the other group's holder went along: %+v", got)
			}
		})
	}
}

func (s *stage) status() rolemove.Status {
	ctx, notes := s.t.Context(), s.w.Notes.Read(s.t.Context())
	ask := rolemove.RequestOf(bus.RoleGroupRest, notes)
	return rolemove.StatusOf(bus.RoleGroupRest, notes, [2]rolemove.SideRead{s.w.Listener.Read(ctx, ask), s.w.Service.Read(ctx, ask)})
}

func TestTheStatusOfAMove(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	if got := s.status(); got.Stores[0].Side != roles.GroupListener || got.Stores[1].Number != 1 || got.Goal != "" || got.Messages != 0 || got.Difference != "" {
		t.Errorf("before a move: %+v", got)
	}
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionCopy))
	if got := s.status(); got.Goal != roles.GroupService || !got.StartedAt.Equal(r.State.Own.StartedAt) || got.Messages != 2 || got.Holders != 1 || got.Difference != "" {
		t.Errorf("before the first copy: %+v", got)
	}
	s.act(r)
	if got := s.status(); got.Messages != 1 {
		t.Errorf("after the first copy: %+v", got)
	}
	s.w.Service.Silence(true)
	s.w.Notes.Answer(1, rolemove.ReadUnknown)
	if got := s.status(); got.Stores[1].Said != roles.GroupUnread || len(got.Unread) != 1 || !strings.Contains(got.Unread[0], "service") {
		t.Errorf("without answers: %+v", got)
	}
	s.w.Service.Silence(false)
	s.w.Listener.Break(isID("m3"), true)
	if got := s.status(); !strings.Contains(got.Difference, "lists 2") {
		t.Errorf("with a message that cannot be read: %+v", got)
	}
}

// TestTheStatusCountsNoHolderOnceTheNewSideServes looks while the mover waits for its last look: the leaving side has released
// its holder by then, and the new side has it.
func TestTheStatusCountsNoHolderOnceTheNewSideServes(t *testing.T) {
	t.Parallel()
	for _, from := range []rolelease.Side{rolelease.SideListener, rolelease.SideService} {
		s, goal := served(t, from, 2), roles.GroupSide(other(from))
		r := s.start(other(from))
		s.until(r, writes(rolemove.ActionCopy))
		if got := s.status(); got.Stores[0].Side == goal || got.Holders != 1 {
			t.Errorf("from the %s, before the opening: %+v", from, got)
		}
		s.until(r, func(d rolemove.Decision) bool { return d.State.Step == rolemove.StepLook })
		if got := s.status(); got.Goal != goal || got.StartedAt.IsZero() || got.Holders != 0 || got.Messages != 0 || got.Difference != "" {
			t.Errorf("from the %s, after the opening: %+v", from, got)
		}
	}
}
