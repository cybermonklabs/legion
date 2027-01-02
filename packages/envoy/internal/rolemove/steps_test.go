package rolemove_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

var start = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)

func note(record roles.Group, revision uint64) rolemove.NoteRead {
	return rolemove.NoteRead{
		State: rolemove.ReadFound, Revision: revision, At: start,
		Answer: roles.GroupAnswer{Said: roles.GroupGood, Group: record},
	}
}

type reading struct {
	now   time.Time
	took  time.Duration
	notes rolemove.NotesRead
	sides [2]rolemove.SideRead
}

func (r reading) input() rolemove.Input {
	return rolemove.Input{Now: r.now, NotesAsked: r.now.Add(-r.took), NotesAt: r.now, Notes: &r.notes, Checked: new([]string), Sides: [2]*rolemove.SideRead{&r.sides[0], &r.sides[1]}}
}

func first(d rolemove.Decision) rolemove.Action {
	if len(d.Actions) == 0 {
		return rolemove.Action{}
	}
	return d.Actions[0]
}

// decides is the first decision of a start that has read the records, and then the sides.
func (r reading) decides(s rolemove.State) rolemove.Decision {
	in := r.input()
	in.Sides = [2]*rolemove.SideRead{}
	d := rolemove.Next(s, in)
	if d.Sides[0] == nil || d.End != "" {
		return d
	}
	return rolemove.Next(d.State, r.input())
}

func toService() (rolemove.State, reading) {
	rest := roles.Group{Side: roles.GroupListener, Number: 20}
	small := roles.Group{Side: roles.GroupListener, Number: 19, Roles: []string{"ACME.builder"}}
	return rolemove.State{Group: bus.RoleGroupRest, Goal: rolelease.SideService, Key: []byte("a key")}, reading{
		now: start,
		notes: rolemove.NotesRead{
			Small: [2]rolemove.NoteRead{note(small, 2), note(small, 7)},
			Rest:  [2]rolemove.NoteRead{note(rest, 3), note(rest, 9)},
		},
		sides: [2]rolemove.SideRead{{State: rolemove.ReadFound}, {State: rolemove.ReadFound}},
	}
}

func TestTheFirstStoreMustAnswerBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]rolemove.NoteRead{
		"no answer":                    {State: rolemove.ReadUnknown},
		"no such store":                {State: rolemove.ReadMissing},
		"a value that cannot be read":  {State: rolemove.ReadFound, Answer: roles.GroupAnswer{Said: roles.GroupUnread}},
		"no answer after a good value": {State: rolemove.ReadUnknown, Answer: roles.GroupAnswer{Said: roles.GroupGood, Group: roles.Group{Side: roles.GroupListener, Number: 20}}},
	} {
		s, r := toService()
		r.notes.Rest[0] = first
		if d := r.decides(s); len(d.Actions) > 0 || d.End != "" || !d.Notes {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestTheSecondStoreCatchesUpWithoutAnotherNumber(t *testing.T) {
	t.Parallel()
	older := roles.Group{Side: roles.GroupListener, Number: 12}
	for name, second := range map[string]rolemove.NoteRead{
		"none":     {State: rolemove.ReadFound, Revision: 11, At: start, Answer: roles.GroupAnswer{Said: roles.GroupAbsent}},
		"an older": note(older, 11),
		"spoiled":  {State: rolemove.ReadFound, Revision: 11, At: start, Answer: roles.GroupAnswer{Said: roles.GroupSpoiled}},
	} {
		s, r := toService()
		r.notes.Rest[1] = second
		d := r.decides(s)
		if w := first(d).Note; first(d).Kind != rolemove.ActionNote || w.Store != 1 || w.Revision != 11 || w.Record.Number != 20 {
			t.Errorf("%s: %+v", name, d.Actions)
		}
	}
}

func TestTwoSettledNotesNeedAnOperatorEvenWithPlaces(t *testing.T) {
	t.Parallel()
	for _, side := range []roles.GroupSide{roles.GroupListener, roles.GroupService} {
		s, r := toService()
		r.notes.Rest[1].Answer.Group.Side = side
		r.notes.Rest[1].Answer.Group.Place = rolelease.Place{Number: 3, At: start}
		d := r.decides(s)
		if d.End != rolemove.EndOperator || len(d.Actions) > 0 || !strings.Contains(d.Cause, "change-group") {
			t.Errorf("%s: %+v", side, d)
		}
	}
}

func TestALaterReleaseIsNeverWrittenOver(t *testing.T) {
	t.Parallel()
	for store := range 2 {
		for _, newer := range []func(*rolemove.NotesRead) *rolemove.NoteRead{
			func(n *rolemove.NotesRead) *rolemove.NoteRead { return &n.Rest[store] },
			func(n *rolemove.NotesRead) *rolemove.NoteRead { return &n.Small[store] },
		} {
			s, r := toService()
			newer(&r.notes).Answer = roles.GroupAnswer{Said: roles.GroupNewer}
			if d := r.decides(s); d.End != rolemove.EndLaterRelease || len(d.Actions) > 0 {
				t.Errorf("store %d: %+v", store, d)
			}
		}
	}
}

func TestTheFirstNumberStartsAtTheClockOrAboveBothStores(t *testing.T) {
	t.Parallel()
	for _, number := range []uint64{20, uint64(start.Unix()) + 10} {
		s, r := toService()
		r.notes.Rest[0].Answer.Group.Number = number
		r.notes.Rest[1].Answer.Group.Number = number
		d := r.decides(s)
		want := roles.Group{Side: roles.GroupListener, Number: max(uint64(start.Unix()), number+1), StartedAt: start, Goal: roles.GroupService}
		if w := first(d).Note; first(d).Kind != rolemove.ActionNote || !w.Record.Equal(want) || w.Revision != 3 || w.Store != 0 {
			t.Errorf("after number %d: %+v, want %+v", number, first(d).Note, want)
		}
	}
}

func TestTheClockCannotWriteANoteMoreThanTenSecondsAway(t *testing.T) {
	t.Parallel()
	for _, away := range []time.Duration{-11 * time.Second, 11 * time.Second} {
		s, r := toService()
		r.notes.Rest[0].At = start.Add(away)
		if d := r.decides(s); len(d.Actions) > 0 || d.End != rolemove.EndBlocked {
			t.Errorf("%s away: %+v", away, d)
		}
	}
}

func TestALongReadingOfTheRecordsIsNoWrongClock(t *testing.T) {
	t.Parallel()
	for said, blocks := range map[time.Duration]bool{-31 * time.Second: true, -20 * time.Second: false, 0: false, 11 * time.Second: true} {
		s, r := toService()
		r.took = 20 * time.Second
		r.notes.Rest[0].At = r.now.Add(said)
		if d := r.decides(s); (d.End == rolemove.EndBlocked) != blocks {
			t.Errorf("the store's time is %s from the end of a reading of %s: %+v, want it to end the move: %t", said, r.took, d, blocks)
		}
	}
}

func TestWhatCannotMoveStopsTheStart(t *testing.T) {
	t.Parallel()
	role := rolelease.Role{Project: "ACME", Name: "builder"}
	holder := func(epoch uint64, claimed time.Time, context string) []rolemove.Holder {
		return []rolemove.Holder{{Lease: rolelease.Lease{Role: role, Epoch: epoch, Holder: &rolelease.Holder{Session: "s", ClaimedAt: claimed, Context: context}}}}
	}
	for name, c := range map[string]struct {
		goal   rolelease.Side
		change func(*reading)
		end    rolemove.EndReason
		says   []string
	}{
		"a store of the leaving side without a leader":      {rolelease.SideService, func(r *reading) { r.sides[0].State = rolemove.ReadUnknown }, rolemove.EndUnanswered, []string{"listener"}},
		"a store of the receiving side without a leader":    {rolelease.SideService, func(r *reading) { r.sides[1].State = rolemove.ReadUnknown }, rolemove.EndUnanswered, []string{"service"}},
		"the second store of the records without an answer": {rolelease.SideService, func(r *reading) { r.notes.Rest[1].State = rolemove.ReadUnknown }, rolemove.EndUnanswered, []string{"second store"}},
		"a holder without an epoch":                         {rolelease.SideService, func(r *reading) { r.sides[0].Holders = holder(0, start, "") }, rolemove.EndBlocked, []string{"ACME.builder"}},
		"a holder without the time of its claim":            {rolelease.SideService, func(r *reading) { r.sides[0].Holders = holder(8, time.Time{}, "") }, rolemove.EndBlocked, []string{"ACME.builder"}},
		"a gap that cannot be read": {rolelease.SideService, func(r *reading) {
			r.sides[0].Gaps = []rolemove.Gap{{Role: role, Stream: "the-log", First: 4, Last: 8, State: rolemove.ReadUnknown}}
		}, rolemove.EndBlocked, []string{"ACME.builder", "the-log", "4", "8"}},
		"a native holder on the way back": {rolelease.SideListener, func(r *reading) {
			for i := range r.notes.Rest {
				r.notes.Rest[i].Answer.Group.Side = roles.GroupService
			}
			r.sides[1].Holders = holder(8, start, "ctx")
		}, rolemove.EndBlocked, []string{"ACME.builder"}},
	} {
		s, r := toService()
		s.Goal = c.goal
		c.change(&r)
		d := r.decides(s)
		if d.End != c.end || len(d.Actions) > 0 {
			t.Errorf("%s: %+v", name, d)
		}
		for _, word := range c.says {
			if !strings.Contains(d.Cause, word) {
				t.Errorf("%s: the cause %q does not name %s", name, d.Cause, word)
			}
		}
	}
}

func TestAStartTowardsTheSideThatServesEnds(t *testing.T) {
	t.Parallel()
	s, r := toService()
	s.Goal = rolelease.SideListener
	if d := r.decides(s); d.End != rolemove.EndDone || len(d.Actions) > 0 {
		t.Fatalf("%+v", d)
	}
}
