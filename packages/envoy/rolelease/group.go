package rolelease

import (
	"slices"
	"time"
)

// Side is one of the two that can serve a group of roles.
type Side string

const (
	SideListener Side = "listener"
	SideService  Side = "service"
	// SideMoving stands in the record of a group that moves, and in no note.
	SideMoving Side = "moving"
)

func (s Side) known() bool { return s == SideListener || s == SideService }

// GroupNote is what both stores together say of the note of a group, as far as the rules of a move need it.
//
// Side serves the group. While the group is Stopped nobody serves it, and Side is the one that it leaves. Without a
// Side no note counts, and nobody can tell who serves. Unfinished says that the note has the start time of a move.
// AtLeader says that the note was read at the leaders of its stores for this decision, after everything else that the
// decision rests on. A note without it can be ten seconds old.
type GroupNote struct {
	Side       Side
	Stopped    bool
	Unfinished bool
	Number     uint64
	Place      Place
	AtLeader   bool
}

// NoteOf is the note of a record that names side, without a place. from is the side that a group in SideMoving leaves.
// Whoever reads a record asks it, since with two rules both sides could serve a role.
func NoteOf(side, from Side, startedAt time.Time, number uint64) GroupNote {
	note := GroupNote{Side: side, Unfinished: !startedAt.IsZero(), Number: number}
	if side == SideMoving {
		note.Side, note.Stopped = from, true
	}
	return note
}

func (n GroupNote) servedAs(other GroupNote) bool {
	return n.Number == other.Number && n.Side == other.Side && n.Stopped == other.Stopped
}

// Cutoff is the number of the last cutoff that one store has for a role, as the leader of that store names it: a record
// by which the store refuses late writes. A Known one with the number 0 says that none stands, that the value under its
// name is none that a mover wrote, or that it is the empty cutoff {"v":1}, which names no number. The empty one counts
// as none while a record of the group is there. Where that record is missing, the empty one still stands, and the group
// does not count as one that never moved: the 0 alone does not say so, and the caller has to look at the value.
//
// For ActMessage a cutoff that was read earlier will do, if the process has made no new connection since: the store
// compares it once more.
type Cutoff struct {
	Known  bool
	Number uint64
}

// GroupSight is what a process read of a group at one moment. Cutoff is that of the store which the process writes
// or reads for its own side.
type GroupSight struct {
	Note   GroupNote
	Cutoff Cutoff
}

// Place says up to where the role messages of a group in the listeners' log are done: a move has carried them over.
// Number is a sequence of the log and At its time, in whole milliseconds. Void are the ids of single copies behind
// it that are done too, since their message was read or had ended before the group moved.
type Place struct {
	Number uint64
	At     time.Time
	Void   []string
}

const placeClocks = time.Minute

// Done says whether a role message in the listeners' log is done by the place. A message that is not, or of which
// nobody knows the time, stays. The minute after At is for the clocks of two servers: the numbers of a log that was
// made again start anew, and by the time its messages stay. id is the one under which the message was stored.
//
// Nobody asks this about a message that the listener stored for the role service (Envoy-Role-Copy): its copy in the
// mailbox decides.
func (p Place) Done(number uint64, at time.Time, id string) bool {
	carried := number > 0 && number <= p.Number && !at.IsZero() && !at.After(p.At.Add(placeClocks))
	return carried || slices.Contains(p.Void, id)
}

// Lower is what counts of the places of two notes with one number: the lower place, since a message that comes twice
// is better than one that is lost, and the void copies of both.
func (p Place) Lower(other Place) Place {
	lower := p
	if other.Number < p.Number || other.Number == p.Number && other.At.Before(p.At) {
		lower = other
	}
	lower.Void = distinct(slices.Concat(p.Void, other.Void))
	return lower
}

// Equal says whether both places say the same.
func (p Place) Equal(other Place) bool {
	return p.Number == other.Number && p.At.Equal(other.At) && slices.Equal(p.Void, other.Void)
}
