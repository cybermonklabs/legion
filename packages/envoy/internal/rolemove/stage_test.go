package rolemove_test

import (
	"fmt"
	"math/rand/v2"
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

var builder = rolelease.Role{Project: "ACME", Name: "builder"}

const (
	sender   = "019b7a2e-0000-7000-8000-0000000000ff"
	sessionA = "019b7a2e-0000-7000-8000-00000000000a"
	sessionB = "019b7a2e-0000-7000-8000-00000000000b"
)

// stage is a world with the processes around a mover. They act by the rules of rolelease, go by any note that once named
// their side, and write at any later moment. check holds the world to the properties of the model role-move.
type stage struct {
	t       *testing.T
	w       *rolemovetest.World
	now     time.Time
	note    roles.Group
	quiet   roles.Group
	served  map[rolelease.Side]roles.Group
	moving  time.Time
	opens   int
	stopped int
	lost    bool
	told    string
	heard   map[rolelease.Side]bool
	mail    []*letter
	acts    []*act
	trail   []string
	failed  bool
	steps   int
}

// letter is one message as its sender and its holder know it.
type letter struct {
	id              string
	older           []string
	begun, accepted bool
	seen, read      bool
	from            rolelease.Side
	storedID        string
	noticeID        string
}

type act struct {
	kind     rolelease.Act
	who      string
	side     rolelease.Side
	letter   *letter
	message  rolemove.Message
	sight    rolelease.GroupSight
	revision uint64
	epoch    uint64
	phase    string
}

func newStage(t *testing.T) *stage {
	s := &stage{t: t, now: start, served: map[rolelease.Side]roles.Group{}, heard: map[rolelease.Side]bool{}}
	s.w = rolemovetest.New(func() time.Time { return s.now })
	s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "the lane"})
	s.observe()
	return s
}

func (s *stage) tell(format string, args ...any) {
	s.trail = append(s.trail, s.now.Sub(start).String()+" "+fmt.Sprintf(format, args...))
}

func (s *stage) fail(format string, args ...any) {
	s.t.Helper()
	if !s.failed {
		s.failed = true
		s.t.Errorf("%s\n%s", fmt.Sprintf(format, args...), strings.Join(s.trail[max(0, len(s.trail)-90):], "\n"))
	}
}

// observe takes up what the groups' record says now. A side that opens knows of its holder what the other one knew.
func (s *stage) observe() {
	g := s.w.Notes.Group(bus.RoleGroupRest)
	if g.Equal(s.note) {
		return
	}
	was := s.note
	s.note = g
	s.tell("the record: %d %s", g.Number, g.Side)
	if g.Side == roles.GroupMoving {
		s.moving = s.now
		s.stopped++
		return
	}
	side := rolelease.Side(g.Side)
	s.served[side] = g
	if g.StartedAt.IsZero() {
		s.quiet = g
	}
	if was.Side == roles.GroupMoving && was.From != g.Side {
		s.opens++
		here, _ := s.w.Side(rolelease.Side(was.From)).Holder(builder)
		there, _ := s.w.Side(side).Holder(builder)
		s.heard[side] = s.heard[rolelease.Side(was.From)] && holderOf(here) == holderOf(there)
	}
}

func holderOf(h rolemove.Holder) string {
	if h.Lease.Holder == nil {
		return ""
	}
	return h.Lease.Holder.Session
}

func (s *stage) servedBy() rolelease.Side { return s.note.Note(true).Side }

// goesOn says by which note an act may go on: the one at the leader, or an old one that named the side. Before a cutoff
// was lost a read at the leader can be old too.
func (s *stage) goesOn(kind rolelease.Act, side rolelease.Side, cutoff uint64) (rolelease.GroupSight, roles.Group, bool) {
	for _, g := range []roles.Group{s.note, s.served[side]} {
		sight := rolelease.GroupSight{Note: g.Note(g.Equal(s.note) || !s.lost), Cutoff: rolelease.Cutoff{Known: true, Number: cutoff}}
		if g.Number > 0 && rolelease.MayGoOn(kind, side, sight) == rolelease.GoOnNow {
			return sight, g, true
		}
	}
	return rolelease.GroupSight{}, roles.Group{}, false
}

func (s *stage) letterOf(id string) *letter {
	for _, l := range s.mail {
		if l.id == id {
			return l
		}
	}
	return nil
}

func (s *stage) ended(l *letter) bool {
	return slices.ContainsFunc(s.w.Listener.Told(), func(n rolelease.Notice) bool { return n.ID == l.noticeID })
}

func (s *stage) newLetter() *letter {
	id := fmt.Sprintf("m%d", len(s.mail)+1)
	e := rolemovetest.NewMessage(builder, sender, id, s.now)
	notice, _ := rolelease.NoticeOf(e.Record, rolelease.EndExpired)
	l := &letter{id: id, noticeID: notice.ID}
	s.mail = append(s.mail, l)
	return l
}

func (s *stage) beginSend(l *letter, side rolelease.Side) {
	to := s.w.Side(side)
	cutoff := to.Cutoff(to.MailStore(builder))
	if _, _, ok := s.goesOn(rolelease.ActMessage, side, cutoff.Number); !ok || l.accepted || l.read || s.ended(l) {
		return
	}
	if !l.begun {
		l.begun = true
		for _, x := range s.mail {
			if x.accepted {
				l.older = append(l.older, x.id)
			}
		}
	}
	s.tell("%s begins for %s behind the cutoff %d", l.id, side, cutoff.Number)
	s.acts = append(s.acts, &act{kind: rolelease.ActMessage, side: side, letter: l, revision: cutoff.Revision})
}

func (s *stage) writeSend(a *act, hears bool) {
	r := s.w.Side(a.side).Send(rolemovetest.NewMessage(builder, sender, a.letter.id, s.now), a.revision)
	s.drop(a)
	s.tell("%s at %s: %d, heard %v", a.letter.id, a.side, r.State, hears)
	if r.State == rolemove.WriteDone && hears {
		a.letter.accepted = true
	}
}

func (s *stage) drop(a *act) { s.acts = slices.DeleteFunc(s.acts, func(x *act) bool { return x == a }) }

func (s *stage) give(side rolelease.Side) {
	at := s.w.Side(side)
	h, _ := at.Holder(builder)
	who := holderOf(h)
	_, by, ok := s.goesOn(rolelease.ActGiveOut, side, at.Cutoff(at.HolderStore()).Number)
	if who == "" || !ok {
		return
	}
	for _, e := range at.Mail() {
		if side == rolelease.SideListener && by.Place.Done(e.Sequence, e.At, e.StoredID) || e.End != nil || e.Outcome != nil {
			continue
		}
		if s.heard[side] && who != s.told {
			s.fail("%s lies open at %s for the former holder %s", e.ID, side, who)
		}
		l := s.letterOf(e.ID)
		if l.seen {
			continue
		}
		l.seen, l.from, l.storedID = true, side, e.StoredID
		s.tell("%s comes to %s from %s", l.id, who[len(who)-1:], side)
		for _, x := range s.mail {
			if x.seen && slices.Contains(x.older, l.id) {
				s.fail("%s comes after the newer %s", l.id, x.id)
			}
		}
		return
	}
}

// outcome is what the role service notes of the end of a copy before it tells anybody and deletes it.
func outcome(e rolemove.Message, ended string, at time.Time) *rolelease.Outcome {
	return &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: e.Mailbox, Ended: ended, Sequence: e.Sequence, EndedAt: at}
}

// confirm takes the receipt. The role service notes it, and deletes the copy later.
func (s *stage) confirm(l *letter) {
	if !l.seen || l.read {
		return
	}
	l.read = true
	if l.from == rolelease.SideService {
		s.tell("the service notes the receipt of %s", l.id)
		s.w.Service.Change(func(e rolemove.Message) bool { return e.StoredID == l.storedID && e.Outcome == nil }, func(e *rolemove.Message, _ uint64) {
			e.Outcome = outcome(*e, rolelease.EndConfirmed, s.now)
		})
		return
	}
	gone := s.w.Side(l.from).Take(func(e rolemove.Message) bool { return e.StoredID == l.storedID })
	s.tell("%s is read, its copy at %s stood: %v", l.id, l.from, gone)
}

func (s *stage) mayEnd(side rolelease.Side, e rolemove.Message) bool {
	at := s.w.Side(side)
	cutoff := rolelease.Cutoff{Known: true, Number: at.Cutoff(at.MailStore(builder)).Number}
	return slices.ContainsFunc([]roles.Group{s.note, s.quiet}, func(g roles.Group) bool {
		return rolelease.MayEndForAge(side, e.Record.Move > 0, rolelease.GroupSight{Note: g.Note(false), Cutoff: cutoff})
	})
}

func (s *stage) beginEnd(side rolelease.Side, e rolemove.Message) {
	is := func(x rolemove.Message) bool { return x.StoredID == e.StoredID }
	switch {
	case e.End != nil || e.Outcome != nil || !s.mayEnd(side, e):
	case side == rolelease.SideService:
		s.tell("%s ends at the service", e.ID)
		s.w.Service.Change(is, func(x *rolemove.Message, _ uint64) {
			x.Outcome = outcome(*x, rolelease.EndExpired, s.now)
		})
	case !s.note.Place.Done(e.Sequence, e.At, e.StoredID):
		s.acts = append(s.acts, &act{
			kind: "end", side: side, message: e, phase: "marks", revision: s.w.Listener.Cutoff(s.w.Listener.MailStore(builder)).Revision,
		})
	}
}

// moveOnEnd writes the mark of an end at the listener, and later its notice, on the cutoff that was read before the mark.
func (s *stage) moveOnEnd(a *act) {
	is := func(x rolemove.Message) bool { return x.StoredID == a.message.StoredID && x.End == nil }
	store := s.w.Listener.MailStore(builder)
	if a.phase == "marks" {
		s.tell("%s gets the mark of its end", a.message.ID)
		s.w.Listener.Change(is, func(x *rolemove.Message, sequence uint64) {
			x.End = &rolemove.End{Reason: rolelease.EndExpired, Store: store, Sequence: sequence}
		})
		a.phase = "tells"
		return
	}
	s.drop(a)
	if s.w.Listener.Cutoff(store).Revision == a.revision {
		s.tellEnd(rolelease.SideListener, func(e rolemove.Message) bool { return e.StoredID == a.message.StoredID })
	}
}

// tellEnd tells the sender of an end, and takes each copy of the message away on that side.
func (s *stage) tellEnd(side rolelease.Side, which func(rolemove.Message) bool) {
	for _, e := range s.w.Side(side).Mail() {
		if which(e) && (e.End != nil || e.Outcome != nil) {
			if e.Outcome == nil || e.Outcome.Ended != rolelease.EndConfirmed {
				notice, _ := rolelease.NoticeOf(e.Record, rolelease.EndExpired)
				s.w.Listener.Tell(notice)
				s.tell("the sender hears that %s has ended", e.ID)
			}
			s.w.Side(side).Take(func(x rolemove.Message) bool { return x.ID == e.ID })
		}
	}
}

// finishEnds is what each side does on its own about ends that have begun: the listener only while it serves.
func (s *stage) finishEnds(side rolelease.Side) {
	if side == rolelease.SideListener {
		_, by, ok := s.goesOn(rolelease.ActMessage, side, s.w.Listener.Cutoff(s.w.Listener.MailStore(builder)).Number)
		if !ok {
			return
		}
		s.tellEnd(side, func(e rolemove.Message) bool { return !by.Place.Done(e.Sequence, e.At, e.StoredID) })
		return
	}
	s.tellEnd(side, func(rolemove.Message) bool { return true })
}

func (s *stage) beginRole(kind rolelease.Act, who string, side rolelease.Side) {
	at := s.w.Side(side)
	h, revision := at.Holder(builder)
	sight, _, ok := s.goesOn(kind, side, at.Cutoff(at.HolderStore()).Number)
	if !ok || kind == rolelease.ActClaim && who == s.told || kind != rolelease.ActClaim && (who != s.told || holderOf(h) != who) {
		return
	}
	s.acts = slices.DeleteFunc(s.acts, func(a *act) bool { return a.who == who && a.phase != "reads" })
	phase := "reads"
	if side == rolelease.SideService && kind == rolelease.ActClaim && holderOf(h) == who {
		phase = "found"
	}
	s.tell("%s by %s at %s behind the cutoff %d", kind, who[len(who)-1:], side, sight.Cutoff.Number)
	s.acts = append(s.acts, &act{kind: kind, who: who, side: side, sight: sight, revision: revision, epoch: h.Lease.Epoch, phase: phase})
}

func (s *stage) writeRole(a *act) {
	at := s.w.Side(a.side)
	before, _ := at.Holder(builder)
	lease := rolelease.Lease{Role: builder, Epoch: a.epoch, ReleasedAt: s.now}
	if a.kind != rolelease.ActRelease {
		lease = rolelease.Lease{Role: builder, Epoch: a.epoch, Holder: &rolelease.Holder{Session: a.who, ClaimedAt: s.now}}
		if before.Lease.Holder != nil && holderOf(before) == a.who {
			lease.Holder.ClaimedAt = before.Lease.Holder.ClaimedAt
		} else {
			lease.Epoch = rolelease.NextEpoch(a.epoch, s.now)
		}
	}
	if !at.SetHolder(rolemove.Holder{Lease: lease, RenewedAt: s.now}, a.revision) {
		s.drop(a)
		return
	}
	s.heard[a.side] = a.kind != rolelease.ActRelease && s.heard[a.side] && holderOf(before) == a.who
	_, a.revision = at.Holder(builder)
	a.phase = "looks"
	s.tell("%s by %s stands at %s", a.kind, a.who[len(a.who)-1:], a.side)
}

func (s *stage) look(a *act) {
	at := s.w.Side(a.side)
	h, revision := at.Holder(builder)
	record := rolelease.WrittenReplaced
	switch {
	case revision == a.revision:
		record = rolelease.WrittenStands
	case holderOf(h) == a.who && a.kind != rolelease.ActRelease:
		record = rolelease.WrittenRenewed
	}
	after := rolelease.GroupSight{Note: s.note.Note(true), Cutoff: rolelease.Cutoff{Known: true, Number: at.Cutoff(at.HolderStore()).Number}}
	if !s.lost {
		after.Note = a.sight.Note
		after.Note.AtLeader = true
	}
	says := rolelease.Look(rolelease.LookInput{Act: a.kind, Before: a.sight, After: after, Record: record, Confirmed: a.phase != "found"})
	s.drop(a)
	s.tell("the look of %s by %s at %s says %d", a.kind, a.who[len(a.who)-1:], a.side, says)
	switch {
	case says == rolelease.LookedDone && a.kind == rolelease.ActRelease:
		s.told, s.heard[a.side] = "", true
	case says == rolelease.LookedDone:
		s.told, s.heard[a.side] = a.who, true
	case says == rolelease.LookedReplaced && a.kind == rolelease.ActRelease && s.told == a.who:
		s.told = ""
	}
}

// giveUp is what each replica of the role service does about a stop that has lasted too long.
func (s *stage) giveUp() {
	next, ok := rolelease.GiveUpStop(s.note.Note(true), true, s.now.Sub(s.moving))
	if s.note.Side != roles.GroupMoving || !ok {
		return
	}
	g := s.note
	g.Side, g.From, g.Number, g.Place = roles.GroupSide(next.Side), "", next.Number, next.Place
	g.StartedAt, g.Goal, g.Read = time.Time{}, "", nil
	s.tell("a replica gives the stop up")
	s.writeNote(g)
}

func (s *stage) writeNote(g roles.Group) {
	read := s.w.Notes.Read(s.t.Context()).Rest
	for store, n := range read {
		s.w.Notes.Write(s.t.Context(), rolemove.NoteWrite{Group: bus.RoleGroupRest, Store: store, Revision: n.Revision, Record: g})
	}
}

// check looks for each rule. Of a message that lies twice on the side that serves, one copy can have ended and the other
// not. That side takes both once it tells the sender, and the sender can hear it from a mover before.
func (s *stage) check() {
	s.t.Helper()
	s.observe()
	s.acts = slices.DeleteFunc(s.acts, func(a *act) bool { return a.kind == rolelease.ActMessage && s.ended(a.letter) })
	side := s.servedBy()
	mail := s.w.Side(side).Mail()
	for _, l := range s.mail {
		ended, stands, open, ends := s.ended(l), false, false, false
		for _, e := range mail {
			if e.ID != l.id || side == rolelease.SideListener && s.note.Place.Done(e.Sequence, e.At, e.StoredID) {
				continue
			}
			stands = true
			if e.End == nil && e.Outcome == nil {
				open = true
			} else {
				ends = true
			}
		}
		if l.accepted && !l.read && !ended && !stands {
			s.fail("%s is lost: nobody has read it, and it does not stand at %s", l.id, side)
		}
		if ended && !l.read && open && !ends && s.note.Side != roles.GroupMoving {
			s.fail("%s lies open at %s, and its sender heard that it ended", l.id, side)
		}
	}
	if s.note.Side == roles.GroupMoving {
		return
	}
	h, _ := s.w.Side(side).Holder(builder)
	if s.heard[side] && holderOf(h) != s.told {
		s.fail("%s holds the role at %s, and %q heard it last", holderOf(h), side, s.told)
	}
}

// runner is a mover that a test takes forward by one reading or one write.
type runner struct {
	*rolemove.Mover
	waits bool
	last  rolemove.Decision
	sent  int
}

func (s *stage) start(goal rolelease.Side) *runner {
	s.tell("a mover starts for %s", goal)
	return &runner{Mover: s.w.Mover(goal)}
}

// step carries out the write that the mover has decided on, or lets it read and decide. It says whether the mover has
// ended.
func (s *stage) step(r *runner) bool {
	s.t.Helper()
	if s.steps++; s.steps > 30_000 {
		s.fail("the movers go on for ever")
		s.t.FailNow()
	}
	if r.last.Until.After(s.now) {
		s.now = r.last.Until
	}
	if r.waits {
		r.waits = false
		r.sent++
		r.Act(s.t.Context())
		s.now = s.now.Add(2 * time.Millisecond)
		return false
	}
	r.last = r.Decide(s.t.Context(), func() time.Time { return s.now })
	s.now = s.now.Add(3 * time.Millisecond)
	r.waits = len(r.last.Actions) > 0
	var acts []string
	for _, a := range r.last.Actions {
		acts = append(acts, short(a))
		if o := a.Notice.Message.Outcome; a.Kind == rolemove.ActionNotice && o != nil && o.Ended == rolelease.EndConfirmed {
			s.fail("the sender of %s hears of an unread end, and the service took its receipt", a.Notice.Message.ID)
		}
	}
	s.tell("the mover %d: step %d, %s %s %s", r.State.Number, r.State.Step, strings.Join(acts, " and "), r.last.End, r.last.Cause)
	if r.last.End != "" && !slices.Contains(rolemove.Ends(), r.last.End) {
		s.fail("the list of all ends lacks %q", r.last.End)
	}
	return r.last.End != ""
}

func short(a rolemove.Action) string {
	switch a.Kind {
	case rolemove.ActionNote:
		return fmt.Sprintf("record %d %s into store %d", a.Note.Record.Number, a.Note.Record.Side, a.Note.Store)
	case rolemove.ActionCutoff:
		return fmt.Sprintf("cutoff %d at %s %v over %d", a.Cutoff.Number, a.Side, a.Cutoff.Store, a.Cutoff.Over)
	case rolemove.ActionCopy:
		return fmt.Sprintf("copy of %s to %s", a.Copy.Message.ID, a.Side)
	case rolemove.ActionNotice:
		return "notice for " + a.Notice.Message.ID
	case rolemove.ActionHolder:
		return fmt.Sprintf("holder %q to %s", holderOf(a.Holder.Holder), a.Side)
	case rolemove.ActionDelete:
		return "delete " + a.Delete.Subject
	case rolemove.ActionLane:
		return fmt.Sprintf("lane %s done up to %d", a.Lane.Subject, a.Lane.Through)
	case rolemove.ActionEnd:
		return "end of " + a.End.StoredID
	}
	return "none"
}

// finish takes a mover to its end, with the replicas beside it.
func (s *stage) finish(r *runner) rolemove.Decision {
	s.t.Helper()
	for range 4000 {
		if s.step(r) {
			s.check()
			return r.last
		}
		s.check()
		s.giveUp()
	}
	s.fail("the mover does not end")
	return r.last
}

// settle lets everything that is under way happen, moves the group to goal, and has each message read.
func (s *stage) settle(goal rolelease.Side, random *rand.Rand) {
	s.t.Helper()
	for s.w.Late() > 0 {
		s.w.Land(random.IntN(s.w.Late()))
		s.check()
	}
	s.now = s.now.Add(2 * time.Second)
	if d := s.finish(s.start(goal)); d.End != rolemove.EndDone || s.note.Side != roles.GroupSide(goal) || !s.note.StartedAt.IsZero() {
		s.fail("the last start ended with %q (%s), and the record says %+v", d.End, d.Cause, s.note)
	}
	s.finishEnds(rolelease.SideService)
	s.finishEnds(rolelease.SideListener)
	s.acts = nil
	if s.told == "" || !s.heard[goal] {
		s.told = ""
		s.beginRole(rolelease.ActClaim, sessionA, goal)
		for _, a := range slices.Clone(s.acts) {
			if a.phase == "reads" {
				s.writeRole(a)
			}
			s.look(a)
		}
	}
	for range s.mail {
		s.give(goal)
	}
	for _, l := range s.mail {
		s.confirm(l)
		if l.accepted && !l.read && !s.ended(l) {
			s.fail("%s was never read, and its sender heard of no end", l.id)
		}
	}
	s.check()
}
