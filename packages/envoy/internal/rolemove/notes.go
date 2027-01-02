package rolemove

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

const laterRelease = "a later release wrote the record of a group"

// start ends an older move first, and then writes step 1.
func (m *mover) start() Decision {
	both := []rolelease.Side{rolelease.SideListener, rolelease.SideService}
	if m.in.Notes == nil {
		return m.again(true)
	}
	if m.Number > 0 && m.Own.Number > 0 {
		if d, waits := m.settle(); waits {
			return d
		}
		if m.End != "" {
			return m.ends(m.End, m.Cause)
		}
	}
	notes := m.group()
	if !m.isNewer() && !answers(notes[m.decides()]) {
		return m.again(true)
	}
	switch end, why := m.noStart(); end {
	case "":
	case EndBlocked, EndUnanswered:
		return m.holdsBack(end, why)
	default:
		return m.ends(end, why)
	}
	m.Revisions = [2]uint64{notes[0].Revision, notes[1].Revision}
	if small := m.in.Notes.Small; !m.FirstGone && contradict(small) && !slices.Equal(small[0].Answer.Group.Roles, small[1].Answer.Group.Roles) {
		kept, _ := listOf(small)
		m.Unkept = fmt.Sprintf("the two stores name different roles for the small group: %q and %q. The list of the move counts, %q, and the other one is not kept: change-group has to run again after the move",
			small[0].Answer.Group.Roles, small[1].Answer.Group.Roles, kept)
	}
	asks := RequestOf(m.Group, *m.in.Notes)
	wasRead := m.side(both[0]) != nil && m.side(both[1]) != nil && slices.Equal(asks.Small, m.Small)
	m.Small = asks.Small
	if !m.FirstGone && contradict(notes) {
		m.Own = roles.Group{Place: asks.Place}
		if !wasRead {
			return m.again(true, both...)
		}
		// Both sides are cut off, so the side that the goal is not counts as the one that serves: what is unread on either
		// side is unread on the goal then.
		m.Step, m.Leaving = StepRepair, other(m.Goal)
		m.forget()
		m.Number = m.nextNumber(max(notes[0].Answer.Group.Number, m.Number, m.highestCutoff()))
		return m.repair()
	}
	g, _ := m.counts(notes)
	if !m.Own.Equal(g) {
		wasRead = false
		m.Own, m.StopAt = g, m.in.Now
	}
	if g.Side == roles.GroupMoving {
		m.Leaving = rolelease.Side(g.From)
		if !m.isOverdue() {
			return m.reads(m.StopAt.Add(stopLasts), true)
		}
		return m.giveUp("the mover of this stop has ended")
	}
	if d, waits := m.catchUp(notes); waits {
		return d
	}
	started := !g.StartedAt.IsZero()
	if started && g.Goal == g.Side {
		m.forget()
		m.Step, m.Leaving, m.Number = StepClean, other(rolelease.Side(g.Side)), g.Number-2
		return m.clean()
	}
	m.Leaving = other(m.Goal)
	switch {
	case !wasRead:
		return m.again(true, both...)
	case g.Side != roles.GroupSide(m.Goal) && !m.FirstGone:
		return m.begin(g)
	}
	m.Leaving = other(rolelease.Side(g.Side))
	if d, waits := m.partly(m.Leaving, both...); waits {
		return d
	}
	if started {
		return m.abandon(EndDone, m.leftBehind())
	}
	return m.ends(EndDone, m.leftBehind())
}

// leftBehind says what senders stored on the side that the group has left, and that waits there unread. That happens after
// two records that contradicted each other, or if the store went that alone said who serves, and no move has opened a
// side since. A message that came late and that no server can read stays there too. One that this mover has carried over does
// not count, also where the place does not cover it.
func (m *mover) leftBehind() string {
	side, count := m.Leaving, 0
	for _, e := range m.side(side).Messages {
		isDone := side == rolelease.SideListener && m.Own.Place.Done(e.Sequence, e.At, e.StoredID) || slices.Contains(m.Late, nameOf(e))
		if e.Record.Move == 0 && e.End == nil && !outcomeEnds(e) && !isDone {
			count++
		}
	}
	var all []string
	if count > 0 {
		all = append(all, fmt.Sprintf("%d messages wait unread on the side %s, which does not serve: a move there brings the group to them", count, side))
	}
	for _, u := range m.side(side).Unreadable {
		if !u.Ended {
			all = append(all, cannotBeRead(u))
		}
	}
	if why := m.missing(side); why != "" {
		all = append(all, why)
	}
	return sentences(all)
}

// RequestOf asks a side for what belongs to the group by the records that count. What is done by the lower place of two
// different ones is done by both.
func RequestOf(group string, notes NotesRead) ReadRequest {
	m := &mover{State: State{Group: group}, in: Input{Notes: &notes}}
	g, _ := m.counts(m.group())
	small, _ := m.smallRoles()
	if contradict(m.group()) {
		g.Place = m.group()[0].Answer.Group.Place.Lower(m.group()[1].Answer.Group.Place)
	}
	return ReadRequest{Small: small, Place: g.Place}
}

// noStart says what in the groups' records keeps a mover from starting, if the store that decides has answered.
func (m *mover) noStart() (EndReason, string) {
	notes := m.group()
	first := notes[m.decides()]
	_, counts := m.counts(notes)
	_, known := m.smallRoles()
	switch a, b := notes[0].Answer.Group, notes[1].Answer.Group; {
	case len(m.Key) == 0:
		return EndBlocked, "the mover has no key for the ids of the copies"
	case m.isNewer():
		return EndLaterRelease, laterRelease
	case m.FirstGone && answers(notes[0]):
		return EndBlocked, "the first store of the groups' records answers, so it is not gone"
	case !m.FirstGone && !answers(notes[1]):
		return EndUnanswered, "the second store of the groups' records gives no answer"
	case first.At.Before(m.in.NotesAt.Add(-clockLimit)) || first.At.After(m.in.NotesAt.Add(clockLimit)):
		return EndBlocked, fmt.Sprintf("the clock here says %s, and that of the store %s", m.in.NotesAt.UTC(), first.At.UTC())
	case !known && contradict(m.in.Notes.Small):
		small := m.in.Notes.Small
		return EndBlocked, fmt.Sprintf("the two stores name different roles for the small group: %q and %q", small[0].Answer.Group.Roles, small[1].Answer.Group.Roles)
	case !known:
		return EndBlocked, "nobody can say which roles the small group has"
	case !m.FirstGone && contradict(notes) && a.StartedAt.IsZero() && b.StartedAt.IsZero():
		return EndOperator, "the two stores hold different records under one number, and neither shows a move: an operator names the side that served last, with change-group"
	case !counts:
		return EndOperator, "no record of the group counts: an operator writes it again, with change-group"
	}
	return "", ""
}

// Hindrances has all that keeps a start from beginning a move now, by the rules that the steps go by. It needs the
// records and both sides. Where the start would begin no move, only the records count.
func Hindrances(state State, in Input) []string {
	m := &mover{State: state, in: in}
	m.Leaving = other(m.Goal)
	notes := m.group()
	if !m.isNewer() && !answers(notes[m.decides()]) {
		return []string{"the store of the groups' records that decides gives no answer"}
	}
	var all []string
	if _, why := m.noStart(); why != "" {
		all = append(all, why)
	}
	if g, ok := m.counts(notes); m.FirstGone || ok && g.Side == roles.GroupSide(m.Goal) && !contradict(notes) {
		return all
	}
	if silent := m.silent(); len(silent) > 0 {
		return append(all, silent...)
	}
	return append(all, m.unfit()...)
}

func (m *mover) silent() []string {
	var all []string
	for _, side := range []rolelease.Side{m.Leaving, m.receiving()} {
		if read := m.side(side); read.State != ReadFound {
			all = append(all, noAnswer(side, *read))
		}
	}
	return all
}

func noAnswer(side rolelease.Side, read SideRead) string {
	return fmt.Sprintf("a store of the side %s gives no answer: %s", side, read.Cause)
}

func sentences(all []string) string { return strings.Join(all, "; ") }

// holdsBack ends before a move has begun, and takes the start time out of a record that still has one.
func (m *mover) holdsBack(end EndReason, why string) Decision {
	if g := m.Own; g.Number > 0 && !g.StartedAt.IsZero() && g.Side != roles.GroupMoving {
		return m.abandon(end, why)
	}
	return m.ends(end, why)
}

// begin writes step 1 over the record g.
func (m *mover) begin(g roles.Group) Decision {
	if why := m.silent(); len(why) > 0 {
		return m.holdsBack(EndUnanswered, sentences(why))
	}
	if why := m.unfit(); len(why) > 0 {
		return m.holdsBack(EndBlocked, sentences(why))
	}
	if d, waits := m.checks(m.Leaving, m.receiving()); waits {
		return d
	}
	m.forget()
	m.Number = m.nextNumber(max(g.Number, m.Number))
	for _, side := range []rolelease.Side{m.Leaving, m.receiving()} {
		if _, higher := m.cut(side, m.Number, storesOf(side)...); higher != "" {
			return m.ends(EndSuperseded, higher)
		}
	}
	g.Side, g.From, g.Number = roles.GroupSide(m.Leaving), "", m.Number
	g.StartedAt, g.Goal, g.Read = m.now(), roles.GroupSide(m.Goal), nil
	return m.write(g)
}

// forget drops what belongs to an earlier try alone.
func (m *mover) forget() {
	m.Cuts, m.Empty, m.Unsure, m.Told, m.Late, m.LateAt = nil, nil, nil, nil, nil, Position{}
	m.Refused, m.Partial, m.CheckedAt = "", false, time.Time{}
	m.Asked, m.Former, m.Open = nil, nil, nil
}

func (m *mover) now() time.Time { return m.in.Now.UTC().Truncate(time.Millisecond) }

func (m *mover) nextNumber(highest uint64) uint64 {
	return max(uint64(m.in.Now.Unix()), highest+1)
}

func (m *mover) group() [2]NoteRead {
	if m.Group == bus.RoleGroupSmall {
		return m.in.Notes.Small
	}
	return m.in.Notes.Rest
}

// decides is the store whose write alone decides.
func (m *mover) decides() int {
	if m.FirstGone {
		return 1
	}
	return 0
}

func (m *mover) isNewer() bool {
	isNewer := func(n NoteRead) bool { return n.Answer.Said == roles.GroupNewer }
	return slices.ContainsFunc(m.in.Notes.Small[m.decides():], isNewer) || slices.ContainsFunc(m.in.Notes.Rest[m.decides():], isNewer)
}

func answers(n NoteRead) bool { return n.State == ReadFound && n.Answer.Said != roles.GroupUnread }

func isGood(n NoteRead) bool { return answers(n) && n.Answer.Said == roles.GroupGood }

func contradict(notes [2]NoteRead) bool {
	a, b := notes[0].Answer.Group, notes[1].Answer.Group
	return isGood(notes[0]) && isGood(notes[1]) && a.Number == b.Number && !a.Equal(b)
}

// counts is the record with the higher number.
func (m *mover) counts(notes [2]NoteRead) (roles.Group, bool) {
	newest, found := roles.Group{}, false
	for _, n := range notes[m.decides():] {
		if isGood(n) && (!found || n.Answer.Group.Number > newest.Number) {
			newest, found = n.Answer.Group, true
		}
	}
	return newest, found
}

// smallRoles is the list of the small group, if it is known.
func (m *mover) smallRoles() ([]string, bool) {
	if small := m.in.Notes.Small; !m.FirstGone && contradict(small) {
		return listOf(small)
	}
	g, ok := m.counts(m.in.Notes.Small)
	return g.Roles, ok
}

// listOf is the list of roles after two records that contradict each other. Where they name different roles, the list of
// the one that a move wrote counts, since the move has begun with it. change-group wrote the other one, and can run again.
func listOf(notes [2]NoteRead) ([]string, bool) {
	a, b := notes[0].Answer.Group, notes[1].Answer.Group
	switch {
	case slices.Equal(a.Roles, b.Roles):
		return a.Roles, true
	case a.StartedAt.IsZero() == b.StartedAt.IsZero():
		return nil, false
	case a.StartedAt.IsZero():
		return b.Roles, true
	}
	return a.Roles, true
}

// mended is the record over which step 1 goes after two that contradict each other.
func mended(notes [2]NoteRead) roles.Group {
	g, second := notes[0].Answer.Group, notes[1].Answer.Group
	g.Roles, _ = listOf(notes)
	g.Place = g.Place.Lower(second.Place)
	g.LeasesLostAt = rolelease.Latest(g.LeasesLostAt, second.LeasesLostAt)
	g.RestoredAt = rolelease.Latest(g.RestoredAt, second.RestoredAt)
	return g
}

// withoutMove is the group's record once no move is under way. A replica of the role service that gives the stop up writes
// the same one, so both take the next number.
//
// Once the first store is given up, the second one alone gets the record. The first one can have taken another record
// under the next number before, and it can come back. It has the older one then, since this number is at least the time.
func (m *mover) withoutMove() roles.Group {
	g := m.Own
	g.From, g.StartedAt, g.Goal, g.Read = "", time.Time{}, "", nil
	g.Number++
	if m.FirstGone {
		g.Number = m.nextNumber(m.Own.Number)
	}
	return g
}

// write puts a record with the next number into both stores. A record keeps whole milliseconds, and the stores of the
// messages give finer times. What the mover compares with the record that it reads back has to be what the record keeps.
func (m *mover) write(record roles.Group) Decision {
	record.Place.At = record.Place.At.UTC().Truncate(time.Millisecond)
	if _, err := roles.EncodeGroup(m.Group, record); err != nil {
		return m.cannotWrite(err)
	}
	m.Wants = &record
	return m.plans(m.noteWrites(record, func(int) bool { return true }))
}

// cannotWrite ends a move whose next record no store could ever hold. The leaving side goes on, and the record shows no move.
func (m *mover) cannotWrite(err error) Decision {
	cause := "the group's next record cannot be written: " + err.Error()
	switch {
	case m.End != "":
		return m.ends(m.End, m.Cause)
	case m.Own.Side == roles.GroupMoving:
		m.End = EndBlocked
		return m.giveUp(cause)
	}
	return m.holdsBack(EndBlocked, cause)
}

func (m *mover) noteWrites(record roles.Group, into func(store int) bool) []Action {
	var plan []Action
	for store := m.decides(); store < len(m.Revisions); store++ {
		if into(store) {
			plan = append(plan, Action{Kind: ActionNote, Note: NoteWrite{Group: m.Group, Store: store, Revision: m.Revisions[store], Record: record}})
		}
	}
	return plan
}

func (m *mover) noteAnswered(w NoteWrite, r WriteResult) (verdict, Decision) {
	isFirst := w.Store == m.decides() && !w.Record.StartedAt.IsZero() && w.Record.Side != roles.GroupMoving && w.Record.Goal != w.Record.Side
	switch {
	case r.State == WriteDone:
		m.Revisions[w.Store] = r.Revision
		if w.Store == m.decides() && m.Wants != nil {
			m.stands(w.Record)
		}
		return planGoesOn, Decision{}
	case isFirst && m.Wants != nil && r.Failure == FailureNoRight:
		bucket := [2]string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}[w.Store]
		return tryEnds, m.ends(EndBlocked, fmt.Sprintf("this login may not write the group's record into the store %s. The auth service has no entry of the kind role-move for it, or is an older release (%s)", bucket, r.Cause))
	case isFirst && m.Wants != nil && r.State == WriteRefused:
		return tryEnds, m.ends(EndSuperseded, "another writer was first: "+r.Cause)
	case isFirst && m.Wants != nil:
		m.Step, m.Own, m.Wants = StepStart, roles.Group{}, nil
	default:
		m.Unsettled = true
	}
	return readAnew, Decision{}
}

// stands takes a record that counts from now on. It says by itself how far the move is.
func (m *mover) stands(g roles.Group) {
	was := m.Own
	m.Own, m.Wants = g, nil
	switch {
	case g.Side == roles.GroupMoving:
		m.Step = StepCutLeaving
	case g.StartedAt.IsZero():
		m.Step = StepStart
		if was.Side != roles.GroupMoving {
			return
		}
		m.GaveUpAt = m.in.Now
		if was.Number != m.Number+1 {
			return
		}
		if m.Stops++; m.Stops == stopsAtMost && m.End == "" {
			m.End = EndStops
		}
	case g.Goal == g.Side:
		m.Step, m.Former, m.Asked = StepClean, &was.Place, nil
	default:
		m.Step, m.BeganAt = StepCutReceiving, time.Time{}
	}
}

// settle compares the record that stands with the mover's own. It decides where that one is no longer the mover's, where
// a write of it has to be sent again, and where a store lacks it.
func (m *mover) settle() (Decision, bool) {
	if m.in.Notes == nil {
		return m.again(true), true
	}
	notes := m.group()
	if m.isNewer() {
		return m.ends(EndLaterRelease, laterRelease), true
	}
	if !answers(notes[m.decides()]) {
		m.Unsettled = true
		return m.again(true), true
	}
	m.Revisions = [2]uint64{notes[0].Revision, notes[1].Revision}
	g, _ := m.counts(notes)
	step := m.Step
	isNext := m.Own.Side == roles.GroupMoving && g.Number == m.Own.Number+1
	switch {
	case !m.FirstGone && contradict(notes):
		return m.ends(EndSuperseded, "the two stores hold different records under one number"), true
	case g.Equal(m.Own) && m.Wants == nil:
	case g.Equal(m.Own):
		if m.Own.Side == roles.GroupMoving && !m.Wants.StartedAt.IsZero() && m.isOverdue() {
			return m.giveUp("the stop has lasted too long"), true
		}
		if m.Own.Side != roles.GroupMoving {
			m.StopAt = m.in.Now
		}
		return m.write(*m.Wants), true
	case m.Wants != nil && g.Equal(*m.Wants):
		m.stands(g)
	case isNext && g.StartedAt.IsZero() && g.Side == m.Own.From:
		if m.Cause == "" {
			m.Cause = "a replica of the role service gave the stop up"
		}
		m.stands(g)
	case isNext && g.Goal == g.Side && g.Goal == m.Own.Goal:
		m.stands(g)
	default:
		return m.ends(EndSuperseded, fmt.Sprintf("the group's record has the number %d, and the mover's own %d", g.Number, m.Own.Number)), true
	}
	m.Unsettled = false
	if d, waits := m.catchUp(notes); waits {
		return d, true
	}
	if m.BeganAt.IsZero() {
		m.BeganAt = m.in.Now
	}
	if m.Step != step {
		return m.again(true, rolelease.SideListener, rolelease.SideService), true
	}
	if m.End == "" && (m.Step == StepCutReceiving || m.Step == StepAhead) {
		if small, known := m.smallRoles(); known && !slices.Equal(small, m.Small) {
			return m.abandon(EndBlocked, "the list of the small group's roles has changed"), true
		}
	}
	return Decision{}, false
}

// catchUp brings a store that lacks the mover's record up to it, under the same number. No step counts before.
func (m *mover) catchUp(notes [2]NoteRead) (Decision, bool) {
	if !answers(notes[1]) {
		m.Unsettled = true
		return m.again(true), true
	}
	plan := m.noteWrites(m.Own, func(store int) bool {
		return !isGood(notes[store]) || !notes[store].Answer.Group.Equal(m.Own)
	})
	if len(plan) == 0 {
		return Decision{}, false
	}
	return m.plans(plan), true
}
