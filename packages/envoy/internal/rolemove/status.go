package rolemove

import (
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// StoreStatus is what one store says of the group. Said is roles.GroupUnread for a store that gave no answer.
type StoreStatus struct {
	Said   roles.GroupSaid
	Side   roles.GroupSide
	Number uint64
}

// Status is what a person sees of a move. Messages and Holders are not on the receiving side yet, as far as both sides
// were read: a side without an answer is named in Unread. Once the receiving side serves, it has each holder, and what the
// holders still differ in is the release on the side that the group left. Difference says in words why the sides cannot be
// taken for equal, and is empty if nothing but those messages and holders is missing. Where no move is under way, it says what
// waits unread on the side that does not serve, so that a move has to be started again.
type Status struct {
	Stores     [2]StoreStatus
	StartedAt  time.Time
	Goal       roles.GroupSide
	Messages   int
	Holders    int
	Difference string
	Unread     []string
}

// StatusOf says how far the move of a group is. No step of a move goes by it.
func StatusOf(group string, notes NotesRead, sides [2]SideRead) Status {
	m := &mover{State: State{Group: group}, in: Input{Notes: &notes, Sides: [2]*SideRead{&sides[0], &sides[1]}}}
	var s Status
	for i, n := range m.group() {
		said := n.Answer.Said
		if !answers(n) {
			said = roles.GroupUnread
		}
		s.Stores[i] = StoreStatus{Said: said, Side: n.Answer.Group.Side, Number: n.Answer.Group.Number}
	}
	g, ok := m.counts(m.group())
	s.StartedAt, s.Goal = g.StartedAt, g.Goal
	for i, side := range []rolelease.Side{rolelease.SideListener, rolelease.SideService} {
		if sides[i].State != ReadFound {
			s.Unread = append(s.Unread, string(side)+": "+sides[i].Cause)
		}
	}
	if !ok || len(s.Unread) > 0 {
		return s
	}
	m.Own, m.Leaving = g, other(rolelease.Side(g.Side))
	if g.Goal == "" {
		s.Difference = m.leftBehind()
		return s
	}
	m.Leaving, m.Number = other(rolelease.Side(g.Goal)), g.Number
	switch {
	case g.Side == roles.GroupMoving:
		m.Number--
	case g.Side == g.Goal:
		m.Number -= 2
	}
	diff := m.compare()
	s.Messages = len(diff.copies)
	if g.Side != g.Goal {
		s.Holders = len(diff.holders)
	}
	for _, why := range []string{sentences(m.unfit()), m.missing(m.Leaving), diff.order} {
		if why != "" {
			s.Difference = why
			break
		}
	}
	return s
}
