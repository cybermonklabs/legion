package rolemove_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// stopwatch are the groups' records, which say how long each stop lasted. cutOff lets the first write of a stop wait until
// its caller gives up: "before" the store has it, or "after". The first reading takes the time takes, and no reading gets
// an answer before silentUntil. asked counts those.
type stopwatch struct {
	rolemove.Notes
	cutOff      string
	stopped     time.Time
	stops       []time.Duration
	takes       time.Duration
	silentUntil time.Time
	asked       int
}

func (n *stopwatch) Read(ctx context.Context) rolemove.NotesRead {
	time.Sleep(n.takes)
	n.takes = 0
	if time.Now().Before(n.silentUntil) && n.asked < 1000 {
		n.asked++
		return rolemove.NotesRead{}
	}
	if ctx.Err() != nil {
		return rolemove.NotesRead{}
	}
	return n.Notes.Read(ctx)
}

func (n *stopwatch) Write(ctx context.Context, write rolemove.NoteWrite) rolemove.WriteResult {
	cut := ""
	if write.Record.Side == roles.GroupMoving {
		cut, n.cutOff = n.cutOff, ""
	}
	var result rolemove.WriteResult
	if cut != "before" {
		result = n.Notes.Write(ctx, write)
	}
	switch {
	case write.Store != 0 || result.State != rolemove.WriteDone:
	case write.Record.Side == roles.GroupMoving:
		n.stopped = time.Now()
	case !n.stopped.IsZero():
		n.stops, n.stopped = append(n.stops, time.Since(n.stopped)), time.Time{}
	}
	if cut != "" {
		<-ctx.Done()
		return rolemove.WriteResult{Cause: ctx.Err().Error()}
	}
	return result
}

// hung is a side that gives no answer to a reading, or to the write of a cutoff, while the group stands still. It ends each
// call by itself after ten seconds. fails is the time after which the first cutoff in a stop gets no answer, and no
// reading gets one from then on.
type hung struct {
	rolemove.Side
	notes         *rolemovetest.Notes
	reads, writes bool
	fails         time.Duration
}

func (h *hung) stands() bool { return h.notes.Group(bus.RoleGroupRest).Side == roles.GroupMoving }

func (h *hung) waits(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
	}
}

func (h *hung) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	if h.reads && h.stands() {
		h.waits(ctx)
		return rolemove.SideRead{Cause: "no answer"}
	}
	return h.Side.Read(ctx, request)
}

func (h *hung) WriteCutoff(ctx context.Context, write rolemove.CutoffWrite) rolemove.WriteResult {
	switch {
	case h.writes && h.stands():
		h.waits(ctx)
		return rolemove.WriteResult{Cause: "no answer"}
	case h.fails > 0 && h.stands():
		time.Sleep(h.fails)
		h.fails, h.reads = 0, true
		return rolemove.WriteResult{Cause: "no answer"}
	}
	return h.Side.WriteCutoff(ctx, write)
}

// slow is a side whose first reading takes long.
type slow struct {
	rolemove.Side
	takes time.Duration
}

func (s *slow) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	time.Sleep(s.takes)
	s.takes = 0
	return s.Side.Read(ctx, request)
}

// away is a side that gives no answer for a second once the move has begun.
type away struct {
	rolemove.Side
	notes *rolemovetest.Notes
	until time.Time
	asked int
}

func (a *away) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	if a.notes.Group(bus.RoleGroupRest).StartedAt.IsZero() {
		return a.Side.Read(ctx, request)
	}
	if a.until.IsZero() {
		a.until = time.Now().Add(time.Second)
	}
	if a.asked < 100 && time.Now().Before(a.until) {
		a.asked++
		return rolemove.SideRead{Cause: "no server answers"}
	}
	return a.Side.Read(ctx, request)
}

// runsAlone has a mover run by itself from the side from, by the clock of a bubble. change gets it before it starts.
func runsAlone(t *testing.T, from rolelease.Side, change func(*rolemovetest.World, *rolemove.Mover, *stopwatch), check func(*testing.T, *rolemovetest.World, *rolemove.Mover, *stopwatch, rolemove.Decision)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		// A bubble begins in the year 2000, and no record takes a time of then.
		time.Sleep(start.Sub(time.Now()))
		w := rolemovetest.New(time.Now)
		for store := range 2 {
			w.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupSide(from), Number: 2})
		}
		if r := w.Side(from).Send(rolemovetest.NewMessage(builder, sender, "m1", time.Now()), 0); r.State != rolemove.WriteDone {
			t.Fatalf("%+v", r)
		}
		m, notes := w.Mover(other(from)), &stopwatch{Notes: w.Notes}
		m.Notes = notes
		change(w, m, notes)
		ctx, done := context.WithTimeout(t.Context(), time.Hour)
		defer done()
		d, err := m.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		check(t, w, m, notes, d)
	})
}

func TestAReadingThatTakesLongIsNoWrongClock(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		runsAlone(t, from, func(_ *rolemovetest.World, m *rolemove.Mover, notes *stopwatch) {
			notes.takes = 12 * time.Second
			m.Listener, m.Service = &slow{m.Listener, 12 * time.Second}, &slow{m.Service, 15 * time.Second}
		}, func(t *testing.T, _ *rolemovetest.World, _ *rolemove.Mover, _ *stopwatch, d rolemove.Decision) {
			if d.End != rolemove.EndDone {
				t.Errorf("from the %s: %q, %s", from, d.End, d.Cause)
			}
		})
	}
}

func TestAMoverAsksASilentSideTenTimesASecond(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		var silent *away
		runsAlone(t, from, func(w *rolemovetest.World, m *rolemove.Mover, _ *stopwatch) {
			silent = &away{Side: w.Side(from), notes: w.Notes}
			put(m, from, silent)
		}, func(t *testing.T, _ *rolemovetest.World, _ *rolemove.Mover, _ *stopwatch, d rolemove.Decision) {
			if d.End != rolemove.EndDone || silent.asked < 2 || silent.asked > 12 {
				t.Errorf("from the %s: %q after %d questions, %s", from, d.End, silent.asked, d.Cause)
			}
		})
	}
}

func TestAMoverAsksSilentRecordsTenTimesASecond(t *testing.T) {
	t.Parallel()
	runsAlone(t, rolelease.SideListener, func(_ *rolemovetest.World, _ *rolemove.Mover, notes *stopwatch) {
		notes.silentUntil = time.Now().Add(10 * time.Second)
	}, func(t *testing.T, _ *rolemovetest.World, _ *rolemove.Mover, notes *stopwatch, d rolemove.Decision) {
		if d.End != rolemove.EndDone || notes.asked < 50 || notes.asked > 101 {
			t.Errorf("%q after %d questions, %s", d.End, notes.asked, d.Cause)
		}
	})
}

// TestAMoverWaitsNoLongerThanTheStopLasts has a store that refuses a write again and again at the end of a stop.
func TestAMoverWaitsNoLongerThanTheStopLasts(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	s.stops(r)
	s.until(r, writes(rolemove.ActionCutoff))
	ends := r.State.StopAt.Add(time.Second)
	s.now = ends.Add(-40 * time.Millisecond)
	s.fate(rolemovetest.Refused)
	for s.step(r); r.State.Wants == nil; s.step(r) {
		if r.last.Until.After(ends) {
			s.fail("the mover waits until %s after the end of the stop", r.last.Until.Sub(ends))
			return
		}
	}
}

// TestAStopEndsInTimeWhereASideGivesNoAnswer has a side that says nothing while the group stands still. On a way back from
// a role service that is down no replica gives the stop up, and the mover alone does.
func TestAStopEndsInTimeWhereASideGivesNoAnswer(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, hangs := range map[string]func(*rolemovetest.World, *rolemove.Mover, *stopwatch){
			"a reading of the side that it leaves": func(w *rolemovetest.World, m *rolemove.Mover, _ *stopwatch) {
				put(m, from, &hung{Side: w.Side(from), notes: w.Notes, reads: true})
			},
			"a write on the side that it leaves": func(w *rolemovetest.World, m *rolemove.Mover, _ *stopwatch) {
				put(m, from, &hung{Side: w.Side(from), notes: w.Notes, writes: true})
			},
			"a reading of the other side": func(w *rolemovetest.World, m *rolemove.Mover, _ *stopwatch) {
				put(m, other(from), &hung{Side: w.Side(other(from)), notes: w.Notes, reads: true})
			},
			"a reading after a write that fails at the end of the stop": func(w *rolemovetest.World, m *rolemove.Mover, _ *stopwatch) {
				put(m, from, &hung{Side: w.Side(from), notes: w.Notes, fails: 950 * time.Millisecond})
			},
		} {
			runsAlone(t, from, hangs, func(t *testing.T, w *rolemovetest.World, _ *rolemove.Mover, notes *stopwatch, d rolemove.Decision) {
				if d.End != rolemove.EndStops || len(notes.stops) != 3 || slices.Max(notes.stops) > 1100*time.Millisecond {
					t.Errorf("from the %s, %s: %q after the stops %v, %s", from, name, d.End, notes.stops, d.Cause)
				}
				if got := w.Notes.Group(bus.RoleGroupRest); got.Side != roles.GroupSide(from) {
					t.Errorf("from the %s, %s: the record says %+v", from, name, got)
				}
			})
		}
	}
}

func put(m *rolemove.Mover, is rolelease.Side, side rolemove.Side) {
	if is == rolelease.SideListener {
		m.Listener = side
		return
	}
	m.Service = side
}

// TestAStartEndsTheStopOfAnotherMoverInTime has a mover that ended in its stop. The start that waits for the end of that
// stop has to read the record then, and waits for no side.
func TestAStartEndsTheStopOfAnotherMoverInTime(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, silent := range []rolelease.Side{"", from, other(from)} {
			runsAlone(t, from, func(w *rolemovetest.World, m *rolemove.Mover, notes *stopwatch) {
				for store := range 2 {
					w.Notes.Put(store, bus.RoleGroupRest, roles.Group{
						Side: roles.GroupMoving, From: roles.GroupSide(from), Number: 5, StartedAt: time.Now(), Goal: roles.GroupSide(other(from)),
					})
				}
				notes.stopped = time.Now()
				if silent != "" {
					put(m, silent, &hung{Side: w.Side(silent), notes: w.Notes, reads: true})
				}
			}, func(t *testing.T, _ *rolemovetest.World, _ *rolemove.Mover, notes *stopwatch, d rolemove.Decision) {
				want := rolemove.EndDone
				if silent != "" {
					want = rolemove.EndStops
				}
				if d.End != want || slices.Max(notes.stops) > 1100*time.Millisecond {
					t.Errorf("from the %s, and %q is silent: %q after the stops %v, %s", from, silent, d.End, notes.stops, d.Cause)
				}
			})
		}
	}
}

// TestTheWriteOfAStopEndsWithTheStop cuts the write that stops the group off after a second. What the record says then
// decides: a stop that stands is over, and one that the store never took begins anew with a whole second.
func TestTheWriteOfAStopEndsWithTheStop(t *testing.T) {
	t.Parallel()
	for cutOff, gaveUp := range map[string]int{"before": 0, "after": 1} {
		runsAlone(t, rolelease.SideListener, func(_ *rolemovetest.World, _ *rolemove.Mover, notes *stopwatch) {
			notes.cutOff = cutOff
		}, func(t *testing.T, _ *rolemovetest.World, m *rolemove.Mover, notes *stopwatch, d rolemove.Decision) {
			if d.End != rolemove.EndDone || m.State.Stops != gaveUp || slices.Max(notes.stops) > 1100*time.Millisecond {
				t.Errorf("cut off %s the store has it: %q after %d stops that were given up, and all lasted %v: %s", cutOff, d.End, m.State.Stops, notes.stops, d.Cause)
			}
		})
	}
}

func kindAt(kind rolemove.ActionKind, side rolelease.Side) func(*stage, rolemove.Action) bool {
	return func(_ *stage, a rolemove.Action) bool {
		return a.Kind == kind && a.Side == side && !strings.HasPrefix(a.Delete.Subject, "cutoff.")
	}
}

// troubled takes a mover to its end while the writes that fate picks out fail, and says when those went out. After each of
// them the mover has to say so.
func (s *stage) troubled(r *runner, hasReplicas bool, says string, fate func(rolemove.Action) rolemovetest.Fate) []time.Time {
	s.t.Helper()
	var failed []time.Time
	for {
		before := len(failed)
		s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
			f := fate(a)
			if f != rolemovetest.Arrives {
				failed = append(failed, s.now)
			}
			return f
		}
		ended := s.step(r)
		s.w.Fate = nil
		if len(failed) > before {
			if ended = s.step(r); !strings.Contains(r.last.Cause, says) {
				s.fail("after a write that fails the mover says %q", r.last.Cause)
			}
		}
		if ended {
			return failed
		}
		s.check()
		if hasReplicas {
			s.giveUp()
		}
	}
}

// TestAStoreThatRefusesAWriteEachTimeEndsTheMover has a mover without the right to one kind of write. It tries five times,
// waits longer each time, and says why. Once it has the right, a new start finishes.
func TestAStoreThatRefusesAWriteEachTimeEndsTheMover(t *testing.T) {
	t.Parallel()
	recordIn := func(store int) func(*stage, rolemove.Action) bool {
		return func(s *stage, a rolemove.Action) bool {
			return a.Kind == rolemove.ActionNote && a.Note.Store == store && (store == 1 || s.note.Side == roles.GroupMoving)
		}
	}
	for name, c := range map[string]struct {
		from   rolelease.Side
		is     func(*stage, rolemove.Action) bool
		end    rolemove.EndReason
		writes int
	}{
		"a cutoff before the stop":       {rolelease.SideListener, kindAt(rolemove.ActionCutoff, rolelease.SideService), rolemove.EndBlocked, 5},
		"a cutoff in the stop":           {rolelease.SideListener, kindAt(rolemove.ActionCutoff, rolelease.SideListener), rolemove.EndStops, 15},
		"the copies of an earlier try":   {rolelease.SideListener, kindAt(rolemove.ActionDelete, rolelease.SideService), rolemove.EndBlocked, 5},
		"the messages after the switch":  {rolelease.SideService, kindAt(rolemove.ActionDelete, rolelease.SideService), rolemove.EndBlocked, 5},
		"a lane":                         {rolelease.SideListener, kindAt(rolemove.ActionLane, rolelease.SideListener), rolemove.EndBlocked, 5},
		"the record in the second store": {rolelease.SideListener, recordIn(1), rolemove.EndBlocked, 10},
		"each record in the stop":        {rolelease.SideListener, recordIn(0), rolemove.EndBlocked, 10},
		"the record that opens a side": {rolelease.SideListener, func(s *stage, a rolemove.Action) bool {
			return recordIn(0)(s, a) && !a.Note.Record.StartedAt.IsZero()
		}, rolemove.EndStops, 15},
	} {
		s := served(t, c.from, 2)
		s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "the lane"})
		if c.from == rolelease.SideListener {
			killed := s.start(rolelease.SideService)
			s.until(killed, writes(rolemove.ActionCopy))
			s.act(killed)
		}
		r := s.start(other(c.from))
		refused := s.troubled(r, c.end == rolemove.EndStops, "no right", func(a rolemove.Action) rolemovetest.Fate {
			if c.is(s, a) {
				return rolemovetest.Refused
			}
			return rolemovetest.Arrives
		})
		if r.last.End != c.end || !strings.Contains(r.last.Cause, "no right") || len(refused) != c.writes {
			s.fail("%s: %q after %d writes, %s", name, r.last.End, len(refused), r.last.Cause)
			continue
		}
		if took := refused[4].Sub(refused[0]); took < 600*time.Millisecond {
			s.fail("%s: five writes go out within %s", name, took)
		}
		s.settle(other(c.from), nil)
	}
}

// TestALoginWithoutTheRightToTheRecordIsNoOtherMover has the first write of a start refused by the servers' rules.
func TestALoginWithoutTheRightToTheRecordIsNoOtherMover(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
		if a.Kind == rolemove.ActionNote {
			return rolemovetest.Refused
		}
		return rolemovetest.Arrives
	}
	s.ends(s.start(rolelease.SideService), rolemove.EndBlocked, bus.RoleGroupsBucket, "role-move", "no right")
	s.w.Fate = nil
	s.stays(rolelease.SideListener)
}

// TestAWriteWithoutAnAnswerGoesOutAgainAfterAPause has one kind of write lost eight times. That ends no move.
func TestAWriteWithoutAnAnswerGoesOutAgainAfterAPause(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		from rolelease.Side
		is   func(*stage, rolemove.Action) bool
	}{
		"a cutoff": {rolelease.SideListener, kindAt(rolemove.ActionCutoff, rolelease.SideService)},
		"a copy":   {rolelease.SideListener, kindAt(rolemove.ActionCopy, rolelease.SideService)},
		"a holder": {rolelease.SideListener, kindAt(rolemove.ActionHolder, rolelease.SideService)},
		"a delete": {rolelease.SideService, kindAt(rolemove.ActionDelete, rolelease.SideService)},
		"a lane":   {rolelease.SideListener, kindAt(rolemove.ActionLane, rolelease.SideListener)},
		"a record": {rolelease.SideListener, func(_ *stage, a rolemove.Action) bool { return a.Kind == rolemove.ActionNote && a.Note.Store == 1 }},
	} {
		s := served(t, c.from, 2)
		s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "the lane"})
		r, tries := s.start(other(c.from)), 0
		lost := s.troubled(r, true, "no answer", func(a rolemove.Action) rolemovetest.Fate {
			if !c.is(s, a) || tries == 8 {
				return rolemovetest.Arrives
			}
			tries++
			return rolemovetest.Lost
		})
		if r.last.End != rolemove.EndDone || len(lost) != 8 {
			s.fail("%s: %q after %d lost writes, %s", name, r.last.End, len(lost), r.last.Cause)
		}
		for i := range len(lost) - 1 {
			if apart := lost[i+1].Sub(lost[i]); apart < 100*time.Millisecond {
				s.fail("%s: one goes out %s after the one before", name, apart)
			}
		}
	}
}

// TestACopyIsSentOnceMoreAfterARefusalThatADoubtExplains has a mailbox that refuses a copy whose first write had no answer.
// The mover looks whether that one stands. Where none does, the next refusal is one of the copy itself, unless another
// write was lost in between.
func TestACopyIsSentOnceMoreAfterARefusalThatADoubtExplains(t *testing.T) {
	t.Parallel()
	const lost, refused, arrives = rolemovetest.Lost, rolemovetest.Refused, rolemovetest.Arrives
	for _, c := range []struct {
		fates []rolemovetest.Fate
		end   rolemove.EndReason
		words string
		at    rolelease.Side
	}{
		{[]rolemovetest.Fate{lost, refused, refused}, rolemove.EndBlocked, "no right", rolelease.SideListener},
		{[]rolemovetest.Fate{lost, refused, lost, refused, arrives}, rolemove.EndDone, "", rolelease.SideService},
	} {
		s := served(t, rolelease.SideListener, 1)
		r, tries := s.start(rolelease.SideService), 0
		s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind != rolemove.ActionCopy {
				return arrives
			}
			tries++
			return c.fates[min(tries, len(c.fates))-1]
		}
		s.ends(r, c.end, c.words)
		if tries != len(c.fates) {
			s.fail("the copy goes out %d times, and its fates are %v", tries, c.fates)
		}
		s.stays(c.at)
	}
}
