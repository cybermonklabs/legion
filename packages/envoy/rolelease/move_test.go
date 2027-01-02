package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const noteNumber = 40

func noteOf(side rolelease.Side, change ...func(*rolelease.GroupNote)) rolelease.GroupNote {
	n := rolelease.GroupNote{Side: side, Number: noteNumber}
	for _, c := range change {
		c(&n)
	}
	return n
}

func atLeader(n *rolelease.GroupNote)   { n.AtLeader = true }
func unfinished(n *rolelease.GroupNote) { n.Unfinished = true }
func stopped(n *rolelease.GroupNote)    { n.Stopped, n.Unfinished = true, true }
func numbered(number uint64) func(*rolelease.GroupNote) {
	return func(n *rolelease.GroupNote) { n.Number = number }
}

var (
	unreadCutoff = rolelease.Cutoff{}
	noCutoff     = rolelease.Cutoff{Known: true}
	cutoffBelow  = rolelease.Cutoff{Known: true, Number: noteNumber - 1}
	cutoffEqual  = rolelease.Cutoff{Known: true, Number: noteNumber}
	cutoffAbove  = rolelease.Cutoff{Known: true, Number: noteNumber + 1}
)

func other(side rolelease.Side) rolelease.Side {
	if side == rolelease.SideListener {
		return rolelease.SideService
	}
	return rolelease.SideListener
}

var bothSides = []rolelease.Side{rolelease.SideListener, rolelease.SideService}

func TestWhetherASideMayGoOn(t *testing.T) {
	t.Parallel()
	const (
		nobody = rolelease.GoOnUnknown
		goes   = rolelease.GoOnNow
		reads  = rolelease.GoOnReadLeader
		waits  = rolelease.GoOnWait
		leaves = rolelease.GoOnElsewhere
	)
	columns := [][]rolelease.Act{
		{rolelease.ActMessage, rolelease.ActClaim, rolelease.ActRenewal, rolelease.ActRelease},
		{rolelease.ActReceipt, rolelease.ActRefusal},
		{rolelease.ActHeartbeat},
		{rolelease.ActGiveOut, rolelease.ActReadHolder, rolelease.ActAnswer},
	}
	for _, own := range bothSides {
		for _, row := range []struct {
			what   string
			note   rolelease.GroupNote
			cutoff rolelease.Cutoff
			want   [4]rolelease.GoOn
		}{
			{"it serves, above the cutoff", noteOf(own), cutoffBelow, [4]rolelease.GoOn{goes, goes, goes, goes}},
			{"it serves, at the number of the cutoff", noteOf(own), cutoffEqual, [4]rolelease.GoOn{reads, reads, reads, reads}},
			{"it serves, at the number of the cutoff, at the leader", noteOf(own, atLeader), cutoffEqual, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"it serves, below the cutoff", noteOf(own), cutoffAbove, [4]rolelease.GoOn{reads, reads, reads, reads}},
			{"it serves, below the cutoff, at the leader", noteOf(own, atLeader), cutoffAbove, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"it serves, without a cutoff", noteOf(own), noCutoff, [4]rolelease.GoOn{goes, goes, reads, reads}},
			{"it serves, without a cutoff, at the leader", noteOf(own, atLeader), noCutoff, [4]rolelease.GoOn{goes, goes, goes, goes}},
			{"it serves by a note without a number", noteOf(own, numbered(0), atLeader), noCutoff, [4]rolelease.GoOn{goes, goes, goes, goes}},
			{"it serves, and the cutoff is unread", noteOf(own, atLeader), unreadCutoff, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"it serves while a mover copies ahead", noteOf(own, unfinished), cutoffBelow, [4]rolelease.GoOn{goes, goes, goes, goes}},

			{"the other side serves", noteOf(other(own)), cutoffBelow, [4]rolelease.GoOn{leaves, leaves, leaves, leaves}},
			{"the other side serves, and this one is cut off", noteOf(other(own), unfinished), cutoffEqual, [4]rolelease.GoOn{leaves, leaves, leaves, leaves}},
			{"the other side serves, and the cutoff here is unread", noteOf(other(own)), unreadCutoff, [4]rolelease.GoOn{leaves, leaves, leaves, leaves}},
			{"the other side serves by a note below the cutoff", noteOf(other(own)), cutoffAbove, [4]rolelease.GoOn{reads, reads, reads, reads}},
			{"the other side serves by a note below the cutoff, at the leader", noteOf(other(own), atLeader), cutoffAbove, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},

			{"a stop on the leaving side", noteOf(own, stopped), cutoffBelow, [4]rolelease.GoOn{waits, goes, reads, waits}},
			{"a stop on the leaving side, at the leader", noteOf(own, stopped, atLeader), cutoffBelow, [4]rolelease.GoOn{waits, goes, goes, waits}},
			{"a stop on the leaving side, which is cut off", noteOf(own, stopped, atLeader), cutoffEqual, [4]rolelease.GoOn{waits, goes, goes, waits}},
			{"a stop on the leaving side, without a cutoff", noteOf(own, stopped), noCutoff, [4]rolelease.GoOn{waits, goes, reads, waits}},
			{"a stop on the leaving side, and its cutoff is unread", noteOf(own, stopped, atLeader), unreadCutoff, [4]rolelease.GoOn{waits, nobody, nobody, waits}},
			{"a stop on the leaving side, below the cutoff", noteOf(own, stopped), cutoffAbove, [4]rolelease.GoOn{reads, reads, reads, reads}},
			{"a stop on the leaving side, below the cutoff, at the leader", noteOf(own, stopped, atLeader), cutoffAbove, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"a stop on the receiving side", noteOf(other(own), stopped), cutoffBelow, [4]rolelease.GoOn{waits, waits, leaves, waits}},
			{"a stop on the receiving side, and its cutoff is unread", noteOf(other(own), stopped), unreadCutoff, [4]rolelease.GoOn{waits, waits, leaves, waits}},

			{"no note counts", noteOf(""), noCutoff, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"no note counts at the leader", noteOf("", atLeader), noCutoff, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"a note names no side that serves", noteOf("moving", atLeader), noCutoff, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
			{"nothing was read", rolelease.GroupNote{}, unreadCutoff, [4]rolelease.GoOn{nobody, nobody, nobody, nobody}},
		} {
			sight := rolelease.GroupSight{Note: row.note, Cutoff: row.cutoff}
			for i, acts := range columns {
				for _, act := range acts {
					if got := rolelease.MayGoOn(act, own, sight); got != row.want[i] {
						t.Errorf("%s, %s: %s: %d, want %d", own, act, row.what, got, row.want[i])
					}
				}
			}
			for _, act := range []rolelease.Act{"", "holders"} {
				if got := rolelease.MayGoOn(act, own, sight); got != nobody {
					t.Errorf("%s: an act of the unknown kind %q goes on as %d", row.what, act, got)
				}
			}
			for _, side := range []rolelease.Side{"", "moving"} {
				if got := rolelease.MayGoOn(rolelease.ActMessage, side, sight); got != nobody {
					t.Errorf("%s: the unknown side %q goes on as %d", row.what, side, got)
				}
			}
		}
	}
}

func TestWhatTheLookSays(t *testing.T) {
	t.Parallel()
	const (
		nobody   = rolelease.LookedUnknown
		done     = rolelease.LookedDone
		replaced = rolelease.LookedReplaced
		again    = rolelease.LookedAgain
	)
	const own = rolelease.SideService
	before := func(cutoff rolelease.Cutoff) rolelease.GroupSight {
		return rolelease.GroupSight{Note: noteOf(own), Cutoff: cutoff}
	}
	after := func(cutoff rolelease.Cutoff, change ...func(*rolelease.GroupNote)) rolelease.GroupSight {
		return rolelease.GroupSight{Note: noteOf(own, change...), Cutoff: cutoff}
	}
	rose := numbered(noteNumber + 1)
	elsewhere := func(n *rolelease.GroupNote) { n.Side = other(own) }
	noNote := func(n *rolelease.GroupNote) { *n = rolelease.GroupNote{AtLeader: true} }
	stands, renewed, changed := rolelease.WrittenStands, rolelease.WrittenRenewed, rolelease.WrittenReplaced
	for _, row := range []struct {
		what          string
		before, after rolelease.GroupSight
		record        rolelease.Written
		confirmed     bool
		want          [3]rolelease.Looked
	}{
		{"the record stands", before(cutoffBelow), after(cutoffBelow, atLeader), stands, true, [3]rolelease.Looked{done, done, done}},
		{"the record stands, and the write got no answer", before(cutoffBelow), after(cutoffBelow, atLeader), stands, false, [3]rolelease.Looked{done, done, done}},
		{"the record stands, without a cutoff", before(noCutoff), after(noCutoff, atLeader), stands, true, [3]rolelease.Looked{done, done, done}},

		{"its own renewal changed the record", before(cutoffBelow), after(cutoffBelow, atLeader), renewed, true, [3]rolelease.Looked{done, done, replaced}},
		{"its own renewal changed the record, and the write got no answer", before(cutoffBelow), after(cutoffBelow, atLeader), renewed, false, [3]rolelease.Looked{done, done, again}},
		{"another one changed the record", before(cutoffBelow), after(cutoffBelow, atLeader), changed, true, [3]rolelease.Looked{replaced, replaced, replaced}},
		{"another one changed the record, and the write got no answer", before(cutoffBelow), after(cutoffBelow, atLeader), changed, false, [3]rolelease.Looked{again, again, again}},
		{"the record is unread", before(cutoffBelow), after(cutoffBelow, atLeader), rolelease.WrittenUnknown, true, [3]rolelease.Looked{nobody, nobody, nobody}},

		{"a new cutoff", before(cutoffBelow), after(cutoffEqual, atLeader), stands, true, [3]rolelease.Looked{again, again, again}},
		{"the first cutoff", before(noCutoff), after(cutoffBelow, atLeader), stands, true, [3]rolelease.Looked{again, again, again}},
		{"the cutoff is gone", before(cutoffBelow), after(noCutoff, atLeader), stands, true, [3]rolelease.Looked{again, again, again}},
		{"a new cutoff, and another one changed the record", before(cutoffBelow), after(cutoffEqual, atLeader), changed, true, [3]rolelease.Looked{again, again, again}},
		{"the cutoff is unread", before(cutoffBelow), after(unreadCutoff, atLeader), stands, true, [3]rolelease.Looked{nobody, nobody, nobody}},
		{"the cutoff was unread before", before(unreadCutoff), after(noCutoff, atLeader), stands, true, [3]rolelease.Looked{nobody, nobody, nobody}},

		{"the note rose", before(cutoffBelow), after(cutoffBelow, atLeader, rose), stands, true, [3]rolelease.Looked{again, done, again}},
		{"the note rose, without a cutoff", before(noCutoff), after(noCutoff, atLeader, rose), stands, true, [3]rolelease.Looked{again, again, again}},
		{"the note names the other side under its number", before(noCutoff), after(noCutoff, atLeader, elsewhere), stands, true, [3]rolelease.Looked{again, again, again}},
		{"a stop under its number", before(noCutoff), after(noCutoff, atLeader, stopped), stands, true, [3]rolelease.Looked{again, again, again}},
		{"the note is not from the leader", before(cutoffBelow), after(cutoffBelow), stands, true, [3]rolelease.Looked{nobody, done, nobody}},
		{"the note is not from the leader, without a cutoff", before(noCutoff), after(noCutoff), stands, true, [3]rolelease.Looked{nobody, nobody, nobody}},
		{"no note counts", before(cutoffBelow), after(cutoffBelow, noNote), stands, true, [3]rolelease.Looked{nobody, done, nobody}},
		{"no note counts, without a cutoff", before(noCutoff), after(noCutoff, noNote), stands, true, [3]rolelease.Looked{nobody, nobody, nobody}},
		{"no note counted before or after", rolelease.GroupSight{Cutoff: noCutoff}, rolelease.GroupSight{Note: noteOf("", numbered(0), atLeader), Cutoff: noCutoff}, stands, true, [3]rolelease.Looked{nobody, nobody, nobody}},
	} {
		in := rolelease.LookInput{Before: row.before, After: row.after, Record: row.record, Confirmed: row.confirmed}
		for i, act := range []rolelease.Act{rolelease.ActClaim, rolelease.ActRenewal, rolelease.ActRelease} {
			in.Act = act
			if got := rolelease.Look(in); got != row.want[i] {
				t.Errorf("%s: the look of a %s says %d, want %d", row.what, act, got, row.want[i])
			}
		}
		for _, act := range []rolelease.Act{"", rolelease.ActMessage, rolelease.ActHeartbeat} {
			in.Act = act
			if got := rolelease.Look(in); got != nobody {
				t.Errorf("%s: the look of %q says %d", row.what, act, got)
			}
		}
	}
	if got := rolelease.Look(rolelease.LookInput{}); got != nobody {
		t.Errorf("a look at nothing says %d", got)
	}
}

func TestWhatASideDoesWithACall(t *testing.T) {
	t.Parallel()
	const (
		listener, service = rolelease.SideListener, rolelease.SideService
		direct, passed    = false, true

		nobody  = rolelease.RouteUnknown
		serves  = rolelease.RouteServe
		reads   = rolelease.RouteReadLeader
		keeps   = rolelease.RouteKeep
		passes  = rolelease.RoutePassOn
		changed = rolelease.RouteSideChanged
		later   = rolelease.RouteTryAgain
	)
	calls := []rolelease.Act{rolelease.ActMessage, rolelease.ActReadHolder, rolelease.ActClaim, rolelease.ActRelease, rolelease.ActGiveOut, rolelease.ActReceipt, rolelease.ActRefusal}
	all := func(route rolelease.Route) (routes [7]rolelease.Route) {
		for i := range routes {
			routes[i] = route
		}
		return routes
	}
	inStop := [7]rolelease.Route{keeps, keeps, keeps, keeps, keeps, serves, serves}
	sideChanged := [7]rolelease.Route{changed, changed, changed, changed, changed, serves, serves}
	readsFirst := [7]rolelease.Route{reads, reads, reads, reads, reads, serves, serves}
	for _, row := range []struct {
		what     string
		own      rolelease.Side
		passedOn bool
		note     rolelease.GroupNote
		cutoff   rolelease.Cutoff
		want     [7]rolelease.Route
	}{
		{"the service serves", service, direct, noteOf(service), cutoffBelow, all(serves)},
		{"the service serves what a listener passed on", service, passed, noteOf(service), cutoffBelow, all(serves)},
		{"the listener serves", listener, direct, noteOf(listener), cutoffBelow, all(serves)},
		{"the listener serves what the service passed on", listener, passed, noteOf(listener), cutoffBelow, all(serves)},
		{"the service serves without a cutoff", service, direct, noteOf(service), noCutoff, [7]rolelease.Route{serves, reads, serves, serves, reads, serves, serves}},

		{"at the listener once the service serves", listener, direct, noteOf(service), cutoffBelow, [7]rolelease.Route{passes, passes, passes, passes, later, serves, serves}},
		{"at the listener once the service serves, and the cutoff there is unread", listener, direct, noteOf(service), unreadCutoff, [7]rolelease.Route{passes, passes, passes, passes, later, serves, serves}},
		{"at the service after a way back, from its own caller", service, direct, noteOf(listener), cutoffBelow, [7]rolelease.Route{passes, passes, later, later, later, serves, serves}},
		{"at the service after a way back, from a listener", service, passed, noteOf(listener, atLeader), cutoffBelow, sideChanged},
		{"at the service after a way back, from a listener, by a note that can be old", service, passed, noteOf(listener), cutoffBelow, readsFirst},
		{"at the listener once the service serves, from the service", listener, passed, noteOf(service, atLeader), cutoffBelow, sideChanged},
		{"at the listener once the service serves, from the service, by a note that can be old", listener, passed, noteOf(service), cutoffBelow, readsFirst},

		{"in a stop at the leaving side", service, direct, noteOf(service, stopped), cutoffEqual, inStop},
		{"in a stop at the leaving side, passed on", service, passed, noteOf(service, stopped, atLeader), cutoffEqual, inStop},
		{"in a stop at the receiving side", listener, direct, noteOf(service, stopped), cutoffBelow, all(keeps)},
		{"in a stop at the receiving side, passed on", listener, passed, noteOf(service, stopped, atLeader), cutoffBelow, all(keeps)},

		{"a cutoff stands above the note", service, direct, noteOf(service), cutoffAbove, all(reads)},
		{"a cutoff stands above the note at the leader", service, direct, noteOf(service, atLeader), cutoffAbove, all(nobody)},
		{"a cutoff stands above the note of the other side at the leader", service, passed, noteOf(listener, atLeader), cutoffAbove, all(nobody)},
		{"no note counts", service, direct, noteOf("", atLeader), noCutoff, all(nobody)},
		{"no note counts, passed on", listener, passed, noteOf("", atLeader), noCutoff, all(nobody)},
	} {
		sight := rolelease.GroupSight{Note: row.note, Cutoff: row.cutoff}
		for i, call := range calls {
			if got := rolelease.RouteCall(call, row.own, row.passedOn, sight); got != row.want[i] {
				t.Errorf("a %s %s: %d, want %d", call, row.what, got, row.want[i])
			}
		}
		if got := rolelease.RouteCall("holders", row.own, row.passedOn, sight); got != nobody {
			t.Errorf("a call of an unknown kind %s: %d", row.what, got)
		}
	}
}

func TestWhichMessageMayEndForItsAge(t *testing.T) {
	t.Parallel()
	for _, own := range bothSides {
		for _, row := range []struct {
			what           string
			note           rolelease.GroupNote
			cutoff         rolelease.Cutoff
			plain, byMover bool
		}{
			{"this side serves", noteOf(own), cutoffBelow, true, true},
			{"this side serves, without a cutoff", noteOf(own), noCutoff, true, true},
			{"the other side serves", noteOf(other(own)), cutoffBelow, true, false},
			{"the other side serves, without a cutoff", noteOf(other(own)), noCutoff, true, false},
			{"this side serves, and a move is not finished", noteOf(own, unfinished), cutoffBelow, false, false},
			{"the other side serves, and a move is not finished", noteOf(other(own), unfinished), cutoffBelow, false, false},
			{"a stop on this side", noteOf(own, stopped), cutoffBelow, false, false},
			{"a stop that names no start", noteOf(own, stopped, func(n *rolelease.GroupNote) { n.Unfinished = false }), cutoffBelow, false, false},
			{"the cutoff has the number of the note", noteOf(own, atLeader), cutoffEqual, false, false},
			{"the cutoff stands above the note", noteOf(other(own), atLeader), cutoffAbove, false, false},
			{"the cutoff is unread", noteOf(own, atLeader), unreadCutoff, false, false},
			{"no note counts", noteOf("", atLeader), noCutoff, false, false},
			{"nothing was read", rolelease.GroupNote{}, unreadCutoff, false, false},
		} {
			sight := rolelease.GroupSight{Note: row.note, Cutoff: row.cutoff}
			if got := rolelease.MayEndForAge(own, false, sight); got != row.plain {
				t.Errorf("%s: %s: a message may end: %t, want %t", own, row.what, got, row.plain)
			}
			if got := rolelease.MayEndForAge(own, true, sight); got != row.byMover {
				t.Errorf("%s: %s: a mover's copy may end: %t, want %t", own, row.what, got, row.byMover)
			}
			if rolelease.MayEndForAge("", false, sight) {
				t.Errorf("%s: a message ends on a side that nobody named", row.what)
			}
		}
	}
}

func TestWhoMayGiveAStopUp(t *testing.T) {
	t.Parallel()
	place := rolelease.Place{Number: 7, At: ago(time.Hour), Void: []string{voidOne}}
	placed := func(n *rolelease.GroupNote) { n.Place = place }
	for _, side := range bothSides {
		for _, row := range []struct {
			what  string
			note  rolelease.GroupNote
			first bool
			known time.Duration
			gives bool
		}{
			{"a stop of one second", noteOf(side, stopped, placed, atLeader), true, time.Second, true},
			{"a stop of a minute", noteOf(side, stopped, placed, atLeader), true, time.Minute, true},
			{"a shorter stop", noteOf(side, stopped, placed, atLeader), true, time.Second - 1, false},
			{"a stop that was seen just now", noteOf(side, stopped, placed, atLeader), true, 0, false},
			{"the first store is not reached", noteOf(side, stopped, placed, atLeader), false, time.Minute, false},
			{"no stop", noteOf(side, unfinished, placed, atLeader), true, time.Minute, false},
			{"two notes with one number that differ", noteOf("", atLeader), true, time.Minute, false},
			{"a stop that leaves no side", noteOf("", stopped, atLeader), true, time.Minute, false},
		} {
			got, gives := rolelease.GiveUpStop(row.note, row.first, row.known)
			want := rolelease.GroupNote{}
			if row.gives {
				want = rolelease.GroupNote{Side: side, Number: noteNumber + 1, Place: place}
			}
			if gives != row.gives || !got.Place.Equal(want.Place) || got.Side != want.Side || got.Number != want.Number || got.Stopped || got.Unfinished || got.AtLeader {
				t.Errorf("%s: %s: %+v (%t), want %+v (%t)", side, row.what, got, gives, want, row.gives)
			}
		}
	}
}
